package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

func offlineMetrics() (*Env, *telemetry) {
	e := NewEnv(nil)
	e.Vars = MapVars{"OBSERVABILITY_DISABLED": "true"}
	m := e.Metrics.(*telemetry)
	m.active.Store(true) // direct observations, no sender or timer
	return e, m
}

func TestTelemetryBuckets(t *testing.T) {
	_, m := offlineMetrics()
	for _, n := range []float64{-10, 1, 1.1, 5, 300000, 1e15, math.NaN(), math.Inf(1)} {
		m.observeAt("worker", "raid_analytics.batch", n, "", 19999)
	}
	key := metricKey{Kind: "worker", Name: "raid_analytics.batch", At: 10000, Outcome: "ok"}
	r := m.rows[key]
	if r == nil || r.Count != 6 || r.Histogram[0] != 2 || r.Histogram[1] != 2 || r.Histogram[14] != 1 ||
		r.Histogram[15] != 1 || r.Max != 1e15 || r.Sum != 1e15+300007.1 {
		t.Fatalf("unexpected histogram: %+v", r)
	}
	m.observeAt("worker", "raid_analytics.batch", 2, "error", 20000)
	if len(m.rows) != 2 {
		t.Fatal("merged distinct series")
	}
}

func TestTelemetryMetadataAndWireFormat(t *testing.T) {
	e, m := offlineMetrics()
	var console bytes.Buffer
	log := newLogger(&console, m)
	log.Error("delivery failed", Fields{"code": "E_TEST", "function": "sample", "error": errors.New("private"), "token": "private", "message": "private"})
	if strings.Contains(console.String(), "private") || !strings.Contains(console.String(), "E_TEST") {
		t.Fatal(console.String())
	}
	recordSpan(e, "http_client", "twitch GET", "error", time.UnixMilli(12123), 30*time.Millisecond, trace{})
	sends := 0
	m.drain(func(payload []byte) error {
		sends++
		if bytes.Contains(payload, []byte("private")) {
			t.Fatal("private fields escaped")
		}
		var batch struct {
			Version               int
			ID, Instance, Service string
			Metrics               []struct {
				At                  int64
				Kind, Name, Outcome string
				Count               int
				Histogram           []int
			}
			Spans, Logs []Fields
		}
		if err := json.Unmarshal(payload, &batch); err != nil {
			t.Fatal(err)
		}
		if batch.Service != "cron" || batch.Version != 1 || len(batch.ID) != 36 || batch.Instance != m.instance ||
			len(batch.Metrics) != 1 || len(batch.Spans) != 1 || len(batch.Logs) != 1 {
			t.Fatalf("unexpected payload: %s", payload)
		}
		r := batch.Metrics[0]
		if r.At != 10000 || r.Kind != "http_client" || r.Name != "twitch GET" || r.Outcome != "error" ||
			r.Count != 1 || len(r.Histogram) != 16 || r.Histogram[4] != 1 {
			t.Errorf("unexpected row: %+v", r)
		}
		return nil
	})
	if sends != 1 || len(m.rows)+len(m.logs)+len(m.spans) != 0 {
		t.Fatal("batch not drained")
	}
}

func TestTelemetryBoundsAndLoss(t *testing.T) {
	_, m := offlineMetrics()
	for i := range 2500 {
		m.observeAt("command", fmt.Sprintf("n%d", i), 0, "", 1000)
	}
	if len(m.rows) != 2000 || m.dropped.Load() != 500 {
		t.Fatal("series limit")
	}
	n := 0
	m.drain(func(payload []byte) error {
		n++
		var data struct{ Metrics, Logs, Spans []json.RawMessage }
		if err := json.Unmarshal(payload, &data); err != nil {
			t.Fatal(err)
		}
		if len(data.Metrics) != 100 || data.Logs == nil || data.Spans == nil {
			t.Fatal("wrong chunk shape")
		}
		if n == 2 {
			return errors.New("unavailable")
		}
		return nil
	})
	if n != 2 || m.dropped.Load() != 2400 {
		t.Fatalf("sends=%d dropped=%d", n, m.dropped.Load())
	}
	m.drain(func([]byte) error { t.Fatal("unexpected retry"); return nil })
}

func TestTelemetryRuntimeNames(t *testing.T) {
	e, m := offlineMetrics()
	for name, want := range map[string]string{
		"": "cron.index", "activation-reminder": "activation-reminder.worker", "roulette-actions": "roulette-actions.worker",
		"domain-events": "domain_events.worker", "raid-analytics": "raid_analytics.worker",
	} {
		e.Args = []string{"--worker=" + name}
		if got := processName(e); got != want {
			t.Errorf("%q => %q", name, got)
		}
	}
	u := newUsage(e)
	u.record(m)
	if len(m.rows) < 3 {
		t.Fatal("runtime observations missing")
	}
}
