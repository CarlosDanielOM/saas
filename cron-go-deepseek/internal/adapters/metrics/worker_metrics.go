package metrics

import (
	"math"
	"sort"
	"time"
)

type observation struct {
	kind    string
	name    string
	value   float64
	outcome string
	channel string
}

func durationMilliseconds(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// batchObservations is the pure mapping from worker_metrics.ts batch().
func batchObservations(prefix, metric string, events int, d time.Duration, ok bool, phases map[string]float64) []observation {
	outcome := "idle"
	if !ok {
		outcome = "error"
	} else if events > 0 {
		outcome = "ok"
	}
	value := 0.0
	if ok {
		value = float64(events)
	}
	observations := []observation{
		{kind: "worker", name: joinMetric(prefix, metric), value: value, outcome: outcome},
		{kind: "queue_run", name: joinMetric(prefix, "project_batch"), value: durationMilliseconds(d), outcome: outcome},
	}
	if len(phases) > 0 {
		names := make([]string, 0, len(phases))
		for phase := range phases {
			names = append(names, phase)
		}
		sort.Strings(names)
		for _, phase := range names {
			observations = append(observations, observation{
				kind: "queue_run", name: prefix + ".phase." + phase, value: phases[phase], outcome: outcome,
			})
		}
	}
	return observations
}

// healthObservations is the pure mapping from worker_metrics.ts health().
func healthObservations(prefix string, values map[string]any, lastSuccessAge *time.Duration) []observation {
	query := 0.0
	if values != nil {
		query = 1
	}
	observations := []observation{
		{kind: "worker", name: joinMetric(prefix, "health_query"), value: query, outcome: "ok"},
	}
	if values == nil {
		observations = append(observations, observation{
			kind: "worker", name: joinMetric(prefix, "health_errors"), value: 1, outcome: "error",
		})
	} else {
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			value, ok := healthValue(values[name])
			if !ok {
				continue
			}
			observations = append(observations, observation{
				kind: "worker", name: joinMetric(prefix, name), value: value, outcome: "ok",
			})
		}
	}
	if lastSuccessAge != nil {
		observations = append(observations, observation{
			kind: "worker", name: joinMetric(prefix, "last_success_age_ms"), value: durationMilliseconds(*lastSuccessAge), outcome: "ok",
		})
	}
	return observations
}

func healthValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	default:
		return 0, false
	}
}

// Batch emits worker/<prefix>.<metric> and queue_run/<prefix>.project_batch
// with outcome error|ok|idle, plus numeric phase durations.
func (t *telemetry) Batch(prefix, metric string, events int, d time.Duration, ok bool, phases map[string]float64) {
	if t == nil || !t.enabled || t.closing.Load() {
		return
	}
	t.startLoop()
	now := t.nowMillis()
	for _, item := range batchObservations(prefix, metric, events, d, ok, phases) {
		if math.IsNaN(item.value) || math.IsInf(item.value, 0) {
			continue
		}
		t.observeAt(item.kind, item.name, item.value, item.outcome, item.channel, now)
	}
}

// Health emits health_query, health_errors on a failed probe, numeric/boolean
// fields (nil values means the probe itself failed) and last_success_age_ms.
func (t *telemetry) Health(prefix string, values map[string]any, lastSuccessAge *time.Duration) {
	if t == nil || !t.enabled || t.closing.Load() {
		return
	}
	t.startLoop()
	now := t.nowMillis()
	for _, item := range healthObservations(prefix, values, lastSuccessAge) {
		if math.IsNaN(item.value) || math.IsInf(item.value, 0) {
			continue
		}
		t.observeAt(item.kind, item.name, item.value, item.outcome, item.channel, now)
	}
}
