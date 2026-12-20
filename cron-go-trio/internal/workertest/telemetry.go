package workertest

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/redis/go-redis/v9"
)

// TelemetryRow is the subset of one exported observation used in job tests.
type TelemetryRow struct {
	Kind    string  `json:"kind"`
	Name    string  `json:"name"`
	Outcome string  `json:"outcome"`
	Count   int     `json:"count"`
	Sum     float64 `json:"sum"`
}

// TelemetrySink captures aggregated batches without a real cache connection.
type TelemetrySink struct {
	mu   sync.Mutex
	rows []TelemetryRow
}

func (s *TelemetrySink) Eval(_ context.Context, _ string, _ []string, args ...any) *redis.Cmd {
	if len(args) > 0 {
		if raw, ok := args[0].([]byte); ok {
			var batch struct {
				Metrics []TelemetryRow `json:"metrics"`
			}
			if json.Unmarshal(raw, &batch) == nil {
				s.mu.Lock()
				s.rows = append(s.rows, batch.Metrics...)
				s.mu.Unlock()
			}
		}
	}
	return redis.NewCmdResult(int64(0), nil)
}

func (s *TelemetrySink) Close() error { return nil }

func (s *TelemetrySink) Find(name, outcome string) (TelemetryRow, bool) {
	return s.FindKind("cron_worker", name, outcome)
}

func (s *TelemetrySink) FindKind(kind, name, outcome string) (TelemetryRow, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var merged TelemetryRow
	found := false
	for _, r := range s.rows {
		if r.Kind == kind && r.Name == name && r.Outcome == outcome {
			if !found {
				merged = r
				found = true
			} else {
				merged.Count += r.Count
				merged.Sum += r.Sum
			}
		}
	}
	return merged, found
}
