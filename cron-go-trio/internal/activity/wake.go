package activity

import (
	"context"
	"strings"
	"sync"
	"time"

	"dimacron/internal/core"
)

// StreamWakeChannel carries the stream projector's wake hint. The payload is
// always "1": a hint carries no data, and the projector's poll stays
// authoritative when one is lost.
const StreamWakeChannel = "stream-activity:ready"

const (
	wakeTimeout  = 500 * time.Millisecond
	wakeCooldown = time.Second
)

// streamWake is one process environment's publisher: at most one publish in
// flight, one coalesced follow-up, and a pause after a failed publish.
type streamWake struct {
	busy    bool
	pending bool
	retry   time.Time
	idle    chan struct{} // closed when the publishing goroutine ends
}

var wakes = struct {
	sync.Mutex
	byEnv map[*core.Env]*streamWake
}{byEnv: map[*core.Env]*streamWake{}}

// notifyStreamWake asks the projector to look now. It never blocks the
// caller and never fails it. The shared DOMAIN_EVENTS_WAKEUPS_ENABLED=false
// switch turns hints off, as for the other producers.
func notifyStreamWake(env *core.Env) {
	if env.Redis == nil || env.Vars == nil || strings.TrimSpace(env.Vars.Get("DRAGONFLY_HOST")) == "" ||
		strings.EqualFold(env.Vars.Get("DOMAIN_EVENTS_WAKEUPS_ENABLED"), "false") {
		return
	}
	wakes.Lock()
	defer wakes.Unlock()
	w := wakes.byEnv[env]
	if w == nil {
		w = &streamWake{}
		wakes.byEnv[env] = w
	}
	if w.busy {
		w.pending = true
		return
	}
	if env.Clock.Now().Before(w.retry) {
		return
	}
	w.busy, w.idle = true, make(chan struct{})
	go publishStreamWakes(env, w)
}

func publishStreamWakes(env *core.Env, w *streamWake) {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), wakeTimeout)
		client, err := env.Redis.Client(ctx, "stream-activity")
		if err == nil {
			err = client.Publish(ctx, StreamWakeChannel, "1").Err()
		}
		cancel()
		wakes.Lock()
		if err != nil {
			w.retry, w.pending = env.Clock.Now().Add(wakeCooldown), false
		} else {
			w.retry = time.Time{}
		}
		if !w.pending {
			w.busy = false
			close(w.idle)
			// A paused publisher stays registered until its cooldown is used.
			if wakes.byEnv[env] == w && w.retry.IsZero() {
				delete(wakes.byEnv, env)
			}
			wakes.Unlock()
			return
		}
		w.pending = false
		wakes.Unlock()
	}
}

// CloseStreamWakes waits for a publish in flight so the shared cache client
// can close after it. A capture after this starts a new publisher.
func CloseStreamWakes(ctx context.Context, env *core.Env) error {
	wakes.Lock()
	w := wakes.byEnv[env]
	delete(wakes.byEnv, env)
	var idle chan struct{}
	if w != nil && w.busy {
		w.pending = false
		idle = w.idle
	}
	wakes.Unlock()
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
