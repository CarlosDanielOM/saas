package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	jitter "math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var latencyBounds = [...]float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000, 60000, 300000, 1e12}

type metricKey struct {
	At      int64  `json:"at"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Channel string `json:"channel"`
	Outcome string `json:"outcome"`
}

type metric struct {
	metricKey
	Count     int                     `json:"count"`
	Sum       float64                 `json:"sum"`
	Max       float64                 `json:"max"`
	Histogram [len(latencyBounds)]int `json:"histogram"`
}

type telemetry struct {
	worker      atomic.Pointer[workerStats]
	env         *Env
	instance    string
	active      atomic.Bool
	dropped     atomic.Uint64
	mu          sync.Mutex
	rows        map[metricKey]*metric
	spans, logs []Fields
	stop, done  chan struct{}
	closed      bool
	sender      telemetrySender
}

func newTelemetry(env *Env) *telemetry {
	return &telemetry{env: env, instance: uuid(), rows: make(map[metricKey]*metric)}
}

func uuid() string {
	var id [16]byte
	rand.Read(id[:])
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func cleanLabel(s string, limit int) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= limit {
			break
		}
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.:/ -", r)) {
			r = '_'
		}
		b.WriteByte(byte(r))
	}
	return b.String()
}

// StartTelemetry starts process sampling after argument validation, even for
// jobs without a database connection. It is idempotent and skips dry runs.
func (e *Env) StartTelemetry() {
	if t, ok := e.Metrics.(*telemetry); ok {
		t.start()
	}
}

// Providers can also be used outside the CLI and the worker loop.
func startTelemetry(e *Env) { e.StartTelemetry() }

func (t *telemetry) start() {
	if t.active.Load() || t.env.HasArg("--dry-run") || t.env.Vars.Get("OBSERVABILITY_DISABLED") == "true" ||
		strings.TrimSpace(t.env.Vars.Get("DRAGONFLY_HOST")) == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.stop != nil {
		return
	}
	t.stop, t.done = make(chan struct{}), make(chan struct{})
	t.active.Store(true)
	go t.run()
}

func (t *telemetry) run() {
	defer close(t.done)
	// Spread the process tree across the inbox drain window after a restart.
	delay := t.env.TelemetryPhase
	if delay <= 0 || delay > 10*time.Second {
		delay = time.Second + jitter.N(9*time.Second)
	}
	ticker := time.NewTimer(delay)
	var nextProbe time.Time
	defer ticker.Stop()
	usage := newUsage(t.env)
	for {
		select {
		case <-t.stop:
			return
		case <-ticker.C:
			ticker.Reset(10 * time.Second)
			usage.record(t)
			if s := t.worker.Load(); s != nil {
				now := t.env.Clock.Now()
				if !now.Before(nextProbe) {
					s.sample(now)
					s.probeQueue()
					s.probeDocuments(now)
					nextProbe = now.Add(HealthInterval)
				}
			}
			_ = t.Flush(context.Background())
		}
	}
}

func (t *telemetry) close(ctx context.Context) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	if t.stop != nil {
		close(t.stop)
	}
	done := t.done
	t.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	_ = t.Flush(ctx)
	t.active.Store(false)
	t.sender.close()
}

func (t *telemetry) Observe(kind, name string, value float64, outcome string) {
	if !t.active.Load() {
		return
	}
	t.observeAt(kind, name, value, outcome, t.env.Clock.Now().UnixMilli())
}

func (t *telemetry) observeAt(kind, name string, value float64, outcome string, at int64) {
	t.observeChannelAt(kind, name, value, outcome, "", at)
}

func (t *telemetry) observeChannelAt(kind, name string, value float64, outcome, channel string, at int64) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	if outcome == "" {
		outcome = "ok"
	}
	key := metricKey{Channel: channel, At: at / 10000 * 10000, Kind: cleanLabel(kind, 30), Name: cleanLabel(name, 100), Outcome: cleanLabel(outcome, 30)}
	t.mu.Lock()
	defer t.mu.Unlock()
	row := t.rows[key]
	if row == nil {
		if len(t.rows) >= 2000 {
			t.dropped.Add(1)
			return
		}
		row = &metric{metricKey: key}
		t.rows[key] = row
	}
	row.Count++
	row.Sum += max(0, value)
	row.Max = max(row.Max, value)
	bucket, _ := slices.BinarySearch(latencyBounds[:], value)
	row.Histogram[min(bucket, len(latencyBounds)-1)]++
}

func (t *telemetry) recordLog(level string, fields Fields) {
	if !t.active.Load() {
		return
	}
	safe := Fields{}
	for _, k := range []string{"function", "step", "status", "code", "errorCode", "operation", "provider", "attempt", "durationMs"} {
		switch v := fields[k].(type) {
		case string:
			safe[k] = cleanLabel(v, 80)
		case bool, int, int32, int64, float64:
			safe[k] = v
		}
	}
	name, _ := safe["function"].(string)
	if name == "" {
		name, _ = safe["operation"].(string)
	}
	if name == "" {
		name = "application"
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.logs) >= 100 {
		t.dropped.Add(1)
		return
	}
	t.logs = append(t.logs, Fields{"at": t.env.Clock.Now().UnixMilli(), "level": level, "name": name, "fields": safe, "channel": "", "traceId": nil})
}
