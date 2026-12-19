package core

import (
	"errors"
	"strings"
	"sync"
	"time"
)

// A process represents exactly one registry entry. Never use job, channel,
// provider, or consumer identifiers as metric labels.
type workerStats struct {
	t                 *telemetry
	prefix            string
	consumer          bool
	queue             WorkerQueue
	mu                sync.Mutex
	passes            map[*time.Time]struct{}
	items             map[*time.Time]struct{}
	progress, success time.Time
	hasItems          bool
}

func (e *Env) BindWorker(name string, q WorkerQueue) {
	t, ok := e.Metrics.(*telemetry)
	if !ok || !t.active.Load() {
		return
	}
	s := &workerStats{t: t, prefix: name + ".", queue: q, passes: make(map[*time.Time]struct{}), items: make(map[*time.Time]struct{})}
	for _, a := range e.Args {
		if strings.HasPrefix(a, "--consumer=") {
			s.consumer = true
		}
	}
	t.worker.CompareAndSwap(nil, s)
}

func stats(e *Env) *workerStats {
	if e != nil {
		if t, ok := e.Metrics.(*telemetry); ok && t.active.Load() {
			return t.worker.Load()
		}
	}
	return nil
}

func (s *workerStats) record(label string, value float64, err error) {
	outcome := "ok"
	if err != nil {
		outcome = "error"
	}
	s.t.Observe("cron_worker", s.prefix+label, value, outcome)
}

// BeginWorkerPass excludes all pacing and blocking waits. Unknown work counts
// (-1) contribute a duration but never a fabricated unit count.
func BeginWorkerPass(e *Env) func(int, error) {
	s := stats(e)
	if s == nil || s.consumer {
		return func(int, error) {}
	}
	start := e.Clock.Now()
	s.mu.Lock()
	s.passes[&start] = struct{}{}
	s.mu.Unlock()
	return func(n int, err error) {
		now := e.Clock.Now()
		s.mu.Lock()
		delete(s.passes, &start)
		if n > 0 && err == nil {
			s.success = now
		}
		s.mu.Unlock()
		label := "pass_ms"
		if n == 0 && err == nil {
			label = "idle_ms"
		}
		s.record(label, milliseconds(now.Sub(start)), err)
		if n > 0 && err == nil {
			s.record("items", float64(n), nil)
		}
	}
}

// BeginWorkerItem starts only after a real claim. Never divide a batch
// duration by its size or include empty polls in the item histogram.
func BeginWorkerItem(e *Env, due time.Time) func(error) {
	s := stats(e)
	if s == nil {
		return func(error) {}
	}
	start := e.Clock.Now()
	s.mu.Lock()
	s.items[&start] = struct{}{}
	s.hasItems = true
	s.mu.Unlock()
	if !due.IsZero() {
		s.record("wait_ms", max(0, milliseconds(start.Sub(due))), nil)
	}
	return func(err error) {
		now := e.Clock.Now()
		s.mu.Lock()
		delete(s.items, &start)
		s.progress = now
		if err == nil {
			s.success = now
		}
		s.mu.Unlock()
		s.record("item_ms", milliseconds(now.Sub(start)), err)
	}
}

// WorkerWait records actual row delays for a bulk operation with no
// individually timed handler. Its processing duration is a pass metric.
func WorkerWait(e *Env, at, due time.Time) {
	if s := stats(e); s != nil && !due.IsZero() {
		s.record("wait_ms", max(0, milliseconds(at.Sub(due))), nil)
	}
}

// WorkerDeadAdded counts confirmed transitions, independent of the retained
// queue depth. Domain consumers contribute events but never sample gauges.
func WorkerDeadAdded(e *Env, count int64) {
	if s := stats(e); s != nil && count > 0 {
		s.record("dead_added", float64(count), nil)
	}
}

func WorkerRetry(e *Env) {
	if s := stats(e); s != nil {
		s.record("retries", 1, nil)
	}
}

// WorkerWatchdog records a real timeout, independently of slow-work sampling.
func WorkerWatchdog(e *Env) {
	if s := stats(e); s != nil {
		s.record("stalled", 1, nil)
		s.record("watchdogs", 1, ErrWatchdog)
	}
}

func (s *workerStats) sample(now time.Time) {
	if s == nil || s.consumer {
		return
	}
	s.mu.Lock()
	var oldest time.Time
	for start := range s.passes {
		if oldest.IsZero() || start.Before(oldest) {
			oldest = *start
		}
	}
	for start := range s.items {
		if oldest.IsZero() || start.Before(oldest) {
			oldest = *start
		}
	}
	progress, success, n, known := s.progress, s.success, len(s.items), s.hasItems
	s.mu.Unlock()
	s.record("heartbeat", 1, nil)
	// Send zero on quiet intervals so Admin can distinguish coverage from
	// an older binary which only reports retained depth.
	if s.queue.Dead != "" || s.prefix == "domain-events." || s.prefix == "growth-delivery." {
		s.record("dead_added", 0, nil)
	}
	var active, age, stalled float64
	if !oldest.IsZero() {
		active = 1
		age = milliseconds(now.Sub(oldest))
		// A diagnostic only. This never changes leases, cancellation or pacing.
		if progress.After(oldest) {
			oldest = progress
		}
		if now.Sub(oldest) >= 5*time.Minute {
			stalled = 1
		}
	}
	s.record("active", active, nil)
	s.record("active_ms", age, nil)
	s.record("stalled", stalled, nil)
	if !success.IsZero() {
		s.record("last_success_age_ms", milliseconds(now.Sub(success)), nil)
	}
	if known && s.queue.Processing == "" && s.prefix != "domain-events." {
		s.record("processing", float64(n), nil)
	}
}

// Reuse the existing bounded probes. Missing, capped and boolean readings
// are deliberately distinct from exact queue depths.
func workerHealth(e *Env, h Health, ok bool) {
	s := stats(e)
	if s == nil {
		return
	}
	if !ok {
		s.record("probe_errors", 1, errors.New("probe failed"))
		return
	}
	for k, v := range h {
		var name string
		switch k {
		case "backlog_channels", "pending_channels", "backlog", "pending":
			name = "pending"
		case "backlog_lines":
			name = "backlog"
		case "oldest_due_age_ms", "oldest_pending_age_ms", "oldest_due_ms", "oldest_age_ms":
			name = "oldest_ms"
		case "dead", "dead_auth", "processing", "pending_work", "pending_min":
			name = k
		default:
			continue
		}
		if n, ok := healthValue(v); ok {
			s.record(name, n, nil)
		}
	}
	if a, ok := healthValue(h["polar_backlog"]); ok {
		if b, ok := healthValue(h["usage_backlog"]); ok {
			name := "pending"
			if a >= 10000 || b >= 10000 {
				name = "pending_min"
			}
			s.record(name, a+b, nil)
		}
	}
}
