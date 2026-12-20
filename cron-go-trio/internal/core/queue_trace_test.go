package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

func TestSchedulerP99OverflowBucket(t *testing.T) {
	h := &metrics.Float64Histogram{Buckets: []float64{0, .001, 4, math.Inf(1)}, Counts: []uint64{1000, 3, 7}}
	for _, tc := range []struct {
		prev []uint64
		want float64
	}{
		{[]uint64{902, 3, 5}, 4000},
		{[]uint64{901, 3, 6}, 1},
		{h.Counts, 0},
		{nil, 0},
	} {
		if got := schedulerP99(h, tc.prev); got != tc.want {
			t.Errorf("p99=%v want %v", got, tc.want)
		}
	}
}

func TestQueueTraceRestoresParentAndChannel(t *testing.T) {
	env, m := offlineMetrics()
	clock := newLoopClock()
	env.Clock = clock
	const consumer = "stream-analytics-v1"
	saved := Fields{"traceId": strings.Repeat("a", 32), "spanId": strings.Repeat("b", 16), "sampled": true, "channel": "spoofed"}
	start := clock.Now()
	ctx, finish := BeginQueue(t.Context(), env, consumer, "real_42", start.Add(-time.Second), saved)
	child := childTrace(ctx)
	recordSpan(env, "database", "mongo.find", "ok", start, time.Millisecond, child)
	clock.Advance(10 * time.Second)
	finish(nil)
	if len(m.spans) != 2 || len(m.rows) != 4 {
		t.Fatal(m.spans, m.rows)
	}
	run := m.spans[1]
	if run["traceId"] != saved["traceId"] || run["parentId"] != saved["spanId"] || run["spanId"] == saved["spanId"] ||
		run["kind"] != "queue_run" || run["partial"] != false || run["channel"] != "real_42" ||
		child.parent != run["spanId"] || child.id != run["traceId"] || child.channel != "real_42" {
		t.Fatal(m.spans)
	}
	for kind, want := range map[string]float64{"queue_wait": 1000, "queue_run": 10000, "queue_total": 11000} {
		at := start
		if kind == "queue_total" {
			at = clock.Now()
		}
		r := m.rows[metricKey{Kind: kind, Name: consumer, Channel: "real_42", At: at.UnixMilli() / 10000 * 10000, Outcome: "ok"}]
		if r == nil || r.Sum != want {
			t.Errorf("%s got %+v", kind, r)
		}
	}
}

func TestQueueTraceSamplingBoundsAndMalformedInput(t *testing.T) {
	env, m := offlineMetrics()
	env.Clock = newLoopClock()
	start := env.Clock.Now()
	ctx, finish := BeginQueue(t.Context(), env, "worker", "bad/tenant", start, Fields{"traceId": "private", "spanId": strings.Repeat("1", 16), "sampled": true})
	tr := childTrace(ctx)
	if !tracePattern.MatchString(tr.id) || tr.channel != "" {
		t.Fatal("untrusted context used")
	}
	finish(errors.New("private"))
	if len(m.spans) != 1 || m.spans[0]["outcome"] != "error" || len(m.rows) != 2 {
		t.Fatal(m.spans, m.rows)
	}
	for key := range m.rows {
		if key.Channel != "" || key.Kind == "queue_total" {
			t.Fatal(key)
		}
	}
	saved := Fields{"traceId": strings.Repeat("a", 32), "spanId": strings.Repeat("b", 16), "sampled": "true"}
	_, finish = BeginQueue(t.Context(), env, "worker", "42", start, saved)
	finish(nil)
	_, finish = BeginQueue(t.Context(), env, "worker", "42", start, saved)
	finish(ErrQueueDeferred)
	if len(m.spans) != 1 {
		t.Fatal("normal or deferred work forced sampling")
	}
	for range 300 {
		_, finish = BeginQueue(t.Context(), env, "worker", "42", start, saved)
		finish(errors.New("private"))
	}
	if len(m.spans) != 300 || m.dropped.Load() != 1 || m.spans[1]["partial"] != true {
		t.Fatal("unbounded or unmarked partial spans")
	}
}

func TestDeliveryConsoleFieldsStayOutOfTelemetry(t *testing.T) {
	_, m := offlineMetrics()
	var out bytes.Buffer
	log := newLogger(&out, m)
	fields := Fields{"eventType": "channel.follow.received", "eventKey": "twitch-eventsub:%F0%9F%A6%89%2F1:channel.follow.received",
		"prerequisiteKind": "metric", "function": "processDomainEventDelivery"}
	log.Warn("retry", fields)
	var row struct{ Data Fields }
	if err := json.Unmarshal(out.Bytes(), &row); err != nil {
		t.Fatal(err)
	}
	for key, v := range fields {
		if row.Data[key] != v {
			t.Error(key, row.Data)
		}
	}
	out.Reset()
	log.Warn("retry", Fields{"eventKey": "https://private?token=private", "eventType": "private\nvalue", "prerequisiteKind": "owner:private", "leaseToken": "private"})
	if strings.Contains(out.String(), "private") {
		t.Fatal("unsafe console metadata")
	}
	m.drain(func(payload []byte) error {
		for _, blocked := range []string{"private", "eventType", "eventKey", "prerequisiteKind", "leaseToken"} {
			if bytes.Contains(payload, []byte(blocked)) {
				t.Error("telemetry leaked", blocked)
			}
		}
		return nil
	})
}
