package state

import (
	"context"
	"errors"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeLease struct {
	lost     bool
	released atomic.Int32
}

func (l *fakeLease) owned(context.Context) (bool, error) { return !l.lost, nil }
func (l *fakeLease) release(context.Context) error       { l.released.Add(1); return nil }

func TestJoinUntilDecisionReleaseAfterLastWriter(t *testing.T) {
	q := New(&core.Env{})
	l := &fakeLease{}
	var acquired atomic.Int32
	q.acquire = func(_ context.Context, key string) (lease, error) {
		if key != "ast:quota:42:viewer" {
			t.Errorf("key %q", key)
		}
		acquired.Add(1)
		return l, nil
	}
	s := slot{"42", true, "星"}
	started := make(chan struct{}, 2)
	decision := make(chan struct{})
	finish := make(chan struct{})
	result := make(chan bool, 2)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for i := range 2 {
		go func() {
			ok, err := q.save(ctx, s, func() (bool, error) {
				started <- struct{}{}
				select {
				case <-decision:
					return true, nil
				case <-ctx.Done():
					return false, ctx.Err()
				}
			}, func() (bool, error) {
				if i == 1 {
					select {
					case <-finish:
					case <-ctx.Done():
						return false, ctx.Err()
					}
				}
				return true, nil
			})
			result <- ok && err == nil
		}()
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no decision")
	}
	for {
		q.mu.Lock()
		joined := q.pending[s] != nil && q.pending[s].writers == 2
		q.mu.Unlock()
		if joined {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("no join")
		}
		runtime.Gosched()
	}
	close(decision)
	if !<-result || l.released.Load() != 0 {
		t.Fatal("released before second writer completed")
	}
	close(finish)
	if !<-result || l.released.Load() != 1 || acquired.Load() != 1 {
		t.Fatal("lease count")
	}
}

type busyClock struct {
	core.Clock
	now time.Time
}

func (c *busyClock) Now() time.Time                                 { return c.now }
func (c *busyClock) Sleep(_ context.Context, d time.Duration) error { c.now = c.now.Add(d); return nil }

func TestQuotaTimeoutLossAndProviderFailure(t *testing.T) {
	clock := &busyClock{}
	if err := waitLock(t.Context(), clock, func() (bool, error) { return false, nil }); !errors.Is(err, ast.ErrQuotaBusy) || clock.now.Sub(time.Time{}) < 2*time.Second {
		t.Fatal(err)
	}
	q := New(&core.Env{})
	for _, lost := range []bool{false, true} {
		l := &fakeLease{lost: lost}
		q.acquire = func(context.Context, string) (lease, error) { return l, nil }
		ok, err := q.save(t.Context(), slot{}, func() (bool, error) {
			if !lost {
				return false, errors.New("mongo unavailable")
			}
			return true, nil
		}, func() (bool, error) { t.Fatal("unexpected write"); return true, nil })
		if err == nil || ok || l.released.Load() != 1 {
			t.Fatal(ok, err)
		}
	}
}

func TestQuotaNames(t *testing.T) {
	vars := bson.M{"🎤": "yes", "gone": "", "x": "1", "y": "0"}
	if !channelSlot(vars, "🎤") || channelSlot(vars, "gone") || !validName("星") {
		t.Fatal("name counting")
	}
	for _, name := range []string{"", "x.y", "a\x00", "$a", "__proto__", "constructor", "prototype"} {
		if validName(name) {
			t.Fatal(name)
		}
	}
}
