package streammemory

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/queue"
)

type scheduler struct {
	env      *core.Env
	channels func(context.Context) ([]string, error)
	enqueue  func(context.Context, queue.MaintenanceInput) (queue.ProducerResult, error)
	mu       sync.Mutex
	last     map[queue.Cadence]string
}

// Reserve before I/O, so overlapping ticks cannot enqueue the same period twice.
// Durable producer deduplication covers process restarts.
func (s *scheduler) tick(ctx context.Context, cadence queue.Cadence, when schedule, now time.Time) error {
	now = now.UTC()
	day, period := int(now.Weekday()), queue.WeeklyPeriodToken(now)
	if cadence == queue.Monthly {
		day, period = now.Day(), queue.MonthlyPeriodToken(now)
	}
	if when.Day != day || when.Hour != now.Hour() || when.Minute > now.Minute() {
		return nil
	}
	s.mu.Lock()
	if s.last == nil {
		s.last = make(map[queue.Cadence]string)
	}
	if s.last[cadence] == period {
		s.mu.Unlock()
		return nil
	}
	s.last[cadence] = period
	s.mu.Unlock()
	endPass := core.BeginWorkerPass(s.env)
	ids, err := s.channels(ctx)
	if err != nil {
		endPass(0, err)
		return err
	}
	enqueued := 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			endPass(0, err)
			return err
		}
		res, err := s.enqueue(ctx, queue.MaintenanceInput{
			ChannelID:   id,
			Cadence:     cadence,
			PeriodToken: period,
			Reason:      string(cadence) + "_scheduled",
			RequestedBy: "stream_memory_worker_scheduler",
		})
		if err != nil {
			endPass(0, err)
			return err
		}
		if res.Enqueued {
			enqueued++
		}
	}
	endPass(enqueued, nil)
	if len(ids) > 0 {
		s.env.Log.Info("Scheduled maintenance jobs for cadence", core.Fields{"cadence": cadence, "periodToken": period, "channels": len(ids), "enqueued": enqueued})
	}
	return nil
}

// One timer per cadence. A slow monthly sweep or AI call cannot prevent
// weekly scheduling during its UTC hour.
func (s *scheduler) run(ctx context.Context, cadence queue.Cadence, when schedule) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-s.env.Clock.After(time.Minute):
			if err := s.tick(ctx, cadence, when, s.env.Clock.Now()); err != nil && ctx.Err() == nil {
				s.env.Log.Error("Stream memory scheduler tick failed", core.Fields{"cadence": cadence})
			}
		}
	}
}
