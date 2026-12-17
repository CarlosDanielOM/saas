package core

import (
	"math"
	"slices"
	"time"
)

// workerMetrics ports dimabot's workerMetrics(prefix, batchMetric). Map keys
// are reported in sorted order so a pass always emits the same sequence.
type workerMetrics struct {
	sink         Metrics
	prefix, name string
}

// batch reports one pass: a failed pass reports no events; an empty
// successful pass is "idle", not an error.
func (m workerMetrics) batch(events int, duration time.Duration, success bool, phases Phases) {
	outcome, value := "error", 0.0
	if success {
		outcome, value = "idle", float64(events)
		if events > 0 {
			outcome = "ok"
		}
	}
	m.sink.Observe("worker", m.prefix+"."+m.name, value, outcome)
	m.sink.Observe("queue_run", m.prefix+".project_batch", milliseconds(duration), outcome)
	for _, phase := range sortedKeys(phases) {
		if v := phases[phase]; isFinite(v) {
			m.sink.Observe("queue_run", m.prefix+".phase."+phase, v, outcome)
		}
	}
}

// health reports a probe. ok is false when the probe failed or timed out: no
// values are reported then, never a made-up empty backlog; only the age of
// the last pass that did work is still known. lastSuccessAge < 0 means none yet.
func (m workerMetrics) health(values Health, ok bool, lastSuccessAge time.Duration) {
	query := 0.0
	if ok {
		query = 1
	}
	m.sink.Observe("worker", m.prefix+".health_query", query, "")
	if !ok {
		m.sink.Observe("worker", m.prefix+".health_errors", 1, "error")
		values = nil
	}
	for _, name := range sortedKeys(values) {
		if v, numeric := healthValue(values[name]); numeric {
			m.sink.Observe("worker", m.prefix+"."+name, v, "")
		}
	}
	if lastSuccessAge >= 0 {
		m.sink.Observe("worker", m.prefix+".last_success_age_ms", milliseconds(lastSuccessAge), "")
	}
}

// healthValue accepts booleans (as 0/1) and finite numbers; nil and any other
// type are skipped, like undefined and null in the TS probe.
func healthValue(v any) (float64, bool) {
	var f float64
	switch n := v.(type) {
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	case int:
		f = float64(n)
	case int8:
		f = float64(n)
	case int16:
		f = float64(n)
	case int32:
		f = float64(n)
	case int64:
		f = float64(n)
	case uint:
		f = float64(n)
	case uint8:
		f = float64(n)
	case uint16:
		f = float64(n)
	case uint32:
		f = float64(n)
	case uint64:
		f = float64(n)
	case float32:
		f = float64(n)
	case float64:
		f = n
	default:
		return 0, false
	}
	return f, isFinite(f)
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
