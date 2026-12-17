package commands

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	backlog   = 2000
	batchSize = 200
)

// recorder never waits for a database on the caller's goroutine. It starts
// one drain loop on demand, and only retains bounded, sanitized rows.
type recorder struct {
	env         *core.Env
	sink        func(context.Context, *core.Env, []bson.M) error
	mu          sync.Mutex
	closed      bool
	queue       []bson.M
	idle        chan struct{}
	stop        chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
	lastWarning time.Time
}

func newRecorder(env *core.Env) *recorder {
	ctx, cancel := context.WithCancel(context.Background())
	return &recorder{env: env, sink: activitySink, stop: make(chan struct{}), ctx: ctx, cancel: cancel}
}

func (r *recorder) RecordActivity(input ast.ActivityInput) {
	defer func() { recover() }()
	if r.env.HasArg("--dry-run") || (r.env.Vars != nil && r.env.Vars.Get("ACTIVITY_LOG_ENABLED") == "false") {
		return
	}
	row := activityRow(input, r.env.Clock.Now())
	if row == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	if len(r.queue) >= backlog {
		r.mu.Unlock()
		r.observe(1, false)
		return
	}
	r.queue = append(r.queue, row)
	if r.idle == nil {
		r.idle = make(chan struct{})
		go r.run()
	}
	r.mu.Unlock()
}

func (r *recorder) observe(n int, ok bool) {
	defer func() { recover() }()
	if ok {
		if r.env.Metrics != nil {
			r.env.Metrics.Observe("activity_log", "written", float64(n), "")
		}
		return
	}
	if r.env.Metrics != nil {
		r.env.Metrics.Observe("activity_log", "dropped", float64(n), "error")
	}
	now := r.env.Clock.Now()
	r.mu.Lock()
	warn := r.lastWarning.IsZero() || now.Sub(r.lastWarning) >= time.Minute
	if warn {
		r.lastWarning = now
	}
	r.mu.Unlock()
	if warn && r.env.Log != nil {
		r.env.Log.Warn("[activity-log] dropped rows", nil)
	}
}

func (r *recorder) write(batch []bson.M) (ok bool) {
	defer func() { recover() }()
	ctx, cancel := context.WithTimeout(r.ctx, 6*time.Second)
	defer cancel()
	return r.sink(ctx, r.env, batch) == nil
}

func (r *recorder) run() {
	wait := true
	for {
		if wait {
			select {
			case <-r.env.Clock.After(time.Second):
			case <-r.stop:
			}
		}
		r.mu.Lock()
		if len(r.queue) == 0 || r.ctx.Err() != nil {
			r.queue = nil
			close(r.idle)
			r.idle = nil
			r.mu.Unlock()
			return
		}
		n := min(batchSize, len(r.queue))
		batch := r.queue[:n:n]
		r.queue = r.queue[n:]
		r.mu.Unlock()
		ok := r.write(batch)
		clear(batch)
		r.observe(n, ok)
		wait = !ok
	}
}

func (r *recorder) close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		close(r.stop)
	}
	idle := r.idle
	r.mu.Unlock()
	defer r.cancel()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
