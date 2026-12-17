package platform

import (
	"context"
	"time"
)

// Metrics is the bounded observability contract. Observe records one metric,
// Batch records one worker pass (worker/<prefix>.<metric> and
// queue_run/<prefix>.project_batch), Health records one health probe, and
// Close drains buffered telemetry within a bounded deadline.
type Metrics interface {
	Observe(kind, name string, value float64, outcome, channel string)
	Batch(prefix, metric string, events int, d time.Duration, ok bool, phases map[string]float64)
	Health(prefix string, values map[string]any, lastSuccessAge *time.Duration)
	Close(ctx context.Context) error
}
