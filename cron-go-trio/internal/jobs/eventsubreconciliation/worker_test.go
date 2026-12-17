package eventsubreconciliation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/eventsub"
)

func TestDryRunWithoutProviders(t *testing.T) {
	var buf bytes.Buffer
	vars := core.MapVars{prefix + "INTERVAL_MS": "1", prefix + "REQUEST_DELAY_MS": "0", prefix + "MISSING_GRACE_MS": "2", prefix + "UNHEALTHY_RATIO": "2", prefix + "LOCK_KEY": "串🌙", prefix + "RUN_ON_START": "false"}
	env := &core.Env{Args: []string{"--once", "--dry-run"}, Vars: vars, Stdout: &buf}
	if err := Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Worker string
		Config config
	}
	if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	cfg := out.Config
	if out.Worker != worker || cfg.Interval != 3600000 || cfg.Delay != 0 || cfg.Grace != 60000 || cfg.Key != "串🌙" || cfg.TTL != 10800 || cfg.Ratio != 1 || cfg.Start || !cfg.Once {
		t.Fatal(out)
	}
	vars[prefix+"ENABLED"] = "false"
	buf.Reset()
	if err := Run(t.Context(), env); err != nil || !bytes.Contains(buf.Bytes(), []byte(`"enabled": false`)) {
		t.Fatal(err, buf.String())
	}
}

type clock struct {
	core.RealClock
	ticks chan time.Time
	every chan time.Duration
}

func (c clock) After(d time.Duration) <-chan time.Time { c.every <- d; return c.ticks }

type lease struct {
	acquired bool
	extended chan struct{}
	released int
}

func (l *lease) acquire(context.Context) (bool, error) { return l.acquired, nil }
func (l *lease) owned(context.Context) (bool, error)   { return true, nil }
func (l *lease) extend(context.Context) (bool, error) {
	close(l.extended)
	return false, errors.New("lease lost")
}
func (l *lease) release(ctx context.Context) error { l.released++; return ctx.Err() }

func TestContendedAndLostLease(t *testing.T) {
	c := clock{core.RealClock{}, make(chan time.Time, 1), make(chan time.Duration, 1)}
	env := &core.Env{Clock: c, Vars: core.MapVars{}}
	cfg := resolve(env)
	l := &lease{extended: make(chan struct{})}
	calls := 0
	run := func(ctx context.Context, _ *core.Env, opts eventsub.Options) (eventsub.Result, error) {
		calls++
		if ok, err := opts.ShouldContinue(ctx); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if d := <-c.every; d != time.Hour {
			t.Fatal(d)
		}
		c.ticks <- time.Time{}
		<-l.extended
		deadline := time.After(time.Second)
		for {
			if ok, _ := opts.ShouldContinue(ctx); !ok {
				break
			}
			select {
			case <-deadline:
				t.Fatal("lost lock still allowed effects")
			default:
			}
		}
		return eventsub.Result{}, errors.New("ownership lost")
	}
	if err := runLocked(t.Context(), env, cfg, l, run); err != nil || calls != 0 || l.released != 0 {
		t.Fatal(err, calls, l.released)
	}
	l.acquired = true
	if err := runLocked(t.Context(), env, cfg, l, run); err != nil || calls != 1 || l.released != 1 {
		t.Fatal(err, calls, l.released)
	}
}
