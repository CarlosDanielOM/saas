package core

import (
	"slices"
	"testing"
	"time"
)

func backoffSeconds(values ...float64) []time.Duration {
	out := make([]time.Duration, len(values))
	for i, v := range values {
		out[i] = time.Duration(v * float64(time.Second))
	}
	return out
}

func TestIdleBackoffDoublesToFiveSecondsAndWorkResets(t *testing.T) {
	idle := IdleBackoff()
	var got []time.Duration
	for _, worked := range []bool{false, false, false, false, false, true, true, false, false} {
		got = append(got, idle(worked))
	}
	if want := backoffSeconds(1, 2, 4, 5, 5, 0, 0, 1, 2); !slices.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
}

func TestBurstBackoffPausesEveryBurstAndAfterFailures(t *testing.T) {
	next := BurstBackoff(8)
	work, idle := &Outcome{Events: 1}, &Outcome{}
	collect := func(outcomes ...*Outcome) []time.Duration {
		var got []time.Duration
		for _, o := range outcomes {
			got = append(got, next(o))
		}
		return got
	}
	repeat := func(o *Outcome, n int) []*Outcome {
		out := make([]*Outcome, n)
		for i := range out {
			out[i] = o
		}
		return out
	}
	if got := collect(repeat(work, 17)...); !slices.Equal(got, backoffSeconds(0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1, 0)) {
		t.Fatalf("burst: %v", got)
	}
	if got := collect(repeat(idle, 5)...); !slices.Equal(got, backoffSeconds(1, 2, 4, 5, 5)) {
		t.Fatalf("idle: %v", got)
	}
	// Work resets idle polling; an idle, aborted or failed pass resets the burst.
	if got := collect(work, idle, nil, &Outcome{Events: 1, Failed: true}, idle, idle); !slices.Equal(got, backoffSeconds(0, 1, 1, 1, 1, 2)) {
		t.Fatalf("mixed: %v", got)
	}
	if got := collect(repeat(work, 8)...); !slices.Equal(got, backoffSeconds(0, 0, 0, 0, 0, 0, 0, 1)) {
		t.Fatalf("after reset: %v", got)
	}
	// Ready is a hint for job pacing only; the shared backoffs follow Events like TS.
	if got := BurstBackoff(2)(&Outcome{Ready: true}); got != time.Second {
		t.Fatalf("ready without events: %v", got)
	}
}
