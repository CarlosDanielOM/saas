package goals

import (
	"context"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
)

// stepClock fires waits under a second at once and never fires the poll
// timer, so a test sees exactly which waits a hint caused.
type stepClock struct {
	core.Clock
	now   time.Time
	waits []time.Duration
}

func (c *stepClock) Now() time.Time { return c.now }
func (c *stepClock) After(d time.Duration) <-chan time.Time {
	c.waits = append(c.waits, d)
	if d >= time.Second {
		return nil
	}
	c.now = c.now.Add(d)
	fired := make(chan time.Time, 1)
	fired <- c.now
	return fired
}

func TestHintsCoalesceAndBudgetOnlyTheLastPass(t *testing.T) {
	clock := &stepClock{now: time.UnixMilli(1800000000000)}
	w := &waker{signal: make(chan struct{}, 1), done: make(chan struct{}), cancel: func() {}}
	for range 3 {
		w.post("42") // a burst leaves one pending hint
	}
	if len(w.signal) != 1 {
		t.Fatal(len(w.signal))
	}
	if d := w.wait(t.Context(), clock, 5*time.Second); d != 0 || w.begin(clock) != "42" {
		t.Fatal(d)
	}
	w.post("42")
	w.wait(t.Context(), clock, 5*time.Second)
	w.begin(clock)
	clock.now = clock.now.Add(2 * time.Second) // slow catch-up, immediately followed by another pass
	w.begin(clock)
	clock.now = clock.now.Add(100 * time.Millisecond) // a pass of 100 ms
	w.post("42")
	w.wait(t.Context(), clock, 4*time.Second)
	if !slices.Equal(clock.waits, []time.Duration{5 * time.Second, 5 * time.Second, 4 * time.Second, 400 * time.Millisecond}) {
		t.Fatal(clock.waits)
	}
	w.post("43")
	if w.begin(clock) != "" || len(w.signal) != 0 {
		t.Fatal("mixed hints require a full poll")
	}
	at := clock.now
	for _, c := range []struct {
		began, now time.Time
		ran, want  time.Duration
	}{
		{time.Time{}, at, time.Hour, 0},                                      // the first hint never waits
		{at, at.Add(time.Second), time.Millisecond, -995 * time.Millisecond}, // idle: at once
		{at, at.Add(10 * time.Millisecond), 2 * time.Millisecond, 0},
		{at, at.Add(300 * time.Millisecond), 300 * time.Millisecond, 1200 * time.Millisecond},
	} {
		if got := hold(c.began, c.now, c.ran); got != c.want {
			t.Fatal(c, got)
		}
	}
	stop, cancel := context.WithCancel(t.Context())
	cancel()
	if d := w.wait(stop, clock, time.Hour); d != 0 {
		t.Fatal(d)
	}
	var none *waker // no cache: the loop sleeps the full delay itself
	if none.wait(t.Context(), clock, 3*time.Second) != 3*time.Second || none.close(t.Context()) != nil {
		t.Fatal("nil waker")
	}
	close(w.done)
	if err := w.close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyWatchedRefreshesWake(t *testing.T) {
	watched := func(channel string) bool { return channel == "42" }
	for payload, want := range map[string]bool{
		`{"channel":"42","type":"session.refresh","data":{},"timestamp":1}`: true,
		`{"channel":"7","type":"session.refresh","data":{}}`:                false,
		`{"channel":"42","type":"alert","data":{"note":"session.refresh"}}`: false,
		`{"channel":42,"type":"session.refresh"}`:                           false,
		`"session.refresh"`: false,
		`{"channel":"42","type":"chat.message","data":{}}`: false,
	} {
		if watched(refreshID(payload)) != want {
			t.Fatal(payload)
		}
	}
	env := &core.Env{Vars: core.MapVars{}}
	if listen(t.Context(), env, watched) != nil || listen(t.Context(), &core.Env{}, watched) != nil {
		t.Fatal("listening without a cache")
	}
}
