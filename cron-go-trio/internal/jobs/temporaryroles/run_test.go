package temporaryroles

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/queue"
)

type fakeLease struct {
	queue.Redis
	owner                string
	attempts, extensions int
	loseAt               int
}

func (l *fakeLease) SetNX(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	l.attempts++
	if l.attempts == 1 {
		return false, nil
	}
	l.owner = owner
	return true, nil
}

func (l *fakeLease) Eval(_ context.Context, s *queue.Script, keys []string, args ...string) (any, error) {
	if s == queue.ExtendLock {
		l.extensions++
		if l.extensions == l.loseAt {
			l.owner = "successor"
		}
	}
	if args[0] != l.owner {
		return int64(0), nil
	}
	if s == queue.ReleaseLock {
		l.owner = ""
	}
	return int64(1), nil
}

type fakeClock struct {
	core.RealClock
	waits []time.Duration
}

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	return nil
}

func (c *fakeClock) After(time.Duration) <-chan time.Time { return nil }

func TestLockContentionTickFailureAndLoss(t *testing.T) {
	for _, once := range []bool{false, true} {
		env := core.NewEnv(nil)
		env.Vars = core.MapVars{"TEMPORARY_ROLES_WORKER_LOCK_RETRY_MS": "1", "TEMPORARY_ROLES_INTERVAL_MS": "50", "TEMPORARY_ROLES_RUN_ON_START": "false"}
		clock := &fakeClock{}
		env.Clock = clock
		lease := &fakeLease{loseAt: 3}
		cfg := configure(env)
		cfg.once = once
		q := queue.New(queue.Deps{Redis: func(context.Context) (queue.Redis, error) { return lease, nil }})
		var reasons []string
		err := cfg.run(t.Context(), env, q.Lock(cfg.key, "worker", cfg.ttl), func(_ context.Context, n int, reason string) error {
			if n != 100 {
				t.Fatal(n)
			}
			reasons = append(reasons, reason)
			if len(reasons) > 1 {
				t.Fatal("processed after loss")
			}
			if !once {
				return errors.New("db unavailable")
			}
			return nil
		})
		if lease.attempts != 2 {
			t.Fatal(lease)
		}
		if once {
			if err != nil || lease.owner != "" || !slices.Equal(reasons, []string{"run_once"}) || !slices.Equal(clock.waits, []time.Duration{2 * time.Second}) {
				t.Fatal(err, lease, reasons, clock.waits)
			}
		} else if !errors.Is(err, queue.ErrLeaseLost) || lease.owner != "successor" || !slices.Equal(reasons, []string{"interval"}) || !slices.Equal(clock.waits, []time.Duration{2 * time.Second, 30 * time.Second, 30 * time.Second}) {
			t.Fatal(err, lease, reasons, clock.waits)
		}
	}
}

type held struct{ origin string }

func (s *held) Send(_ context.Context, id, text string, d ast.ChatDelivery) (ast.SendResult, error) {
	s.origin = d.Origin
	return ast.SendResult{Error: true, Message: "held"}, nil
}

func TestSystemDeliveryAndDryRun(t *testing.T) {
	s := &held{}
	if err := announcements(s)(t.Context(), "1", "@猫 has been removed from VIP"); err == nil || err.Error() != "held" || s.origin != "system" {
		t.Fatal(s, err)
	}
	var out bytes.Buffer
	env := &core.Env{Args: []string{"--dry-run", "--once"}, Vars: core.MapVars{"DRAGONFLY_HOST": "hidden-host"}, Stdout: &out}
	if err := Run(t.Context(), env); err != nil || strings.Contains(out.String(), "hidden-host") || !strings.Contains(out.String(), "worker:temporary-roles:lock") {
		t.Fatal(err, out.String())
	}
}
