package platform

import (
	"reflect"
	"testing"
	"time"
)

func TestLoopBackoffIdleSequence(t *testing.T) {
	idle := IdleBackoff()
	got := make([]time.Duration, 0, 5)
	for i := 0; i < 5; i++ {
		got = append(got, idle(false))
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("idle(false) sequence = %v, want %v", got, want)
	}
	reset := IdleBackoff()
	got = got[:0]
	for _, worked := range []bool{true, true, false, false} {
		got = append(got, reset(worked))
	}
	want = []time.Duration{0, 0, time.Second, 2 * time.Second}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("worked sequence = %v, want %v", got, want)
	}
}

func TestLoopBackoffBurstSequence(t *testing.T) {
	next := BurstBackoff(8)
	work := &Outcome{Events: 1}
	idle := &Outcome{Events: 0}

	got := make([]time.Duration, 0, 17)
	for i := 0; i < 17; i++ {
		got = append(got, next(work))
	}
	want := []time.Duration{
		0, 0, 0, 0, 0, 0, 0, time.Second,
		0, 0, 0, 0, 0, 0, 0, time.Second,
		0,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("burst work sequence = %v, want %v", got, want)
	}

	got = got[:0]
	for i := 0; i < 5; i++ {
		got = append(got, next(idle))
	}
	want = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("burst idle sequence = %v, want %v", got, want)
	}

	mixed := []*Outcome{work, idle, nil, &Outcome{Events: 1, Failed: true}, idle, idle}
	got = got[:0]
	for _, outcome := range mixed {
		got = append(got, next(outcome))
	}
	want = []time.Duration{0, time.Second, time.Second, time.Second, time.Second, 2 * time.Second}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("burst mixed sequence = %v, want %v", got, want)
	}

	got = got[:0]
	for i := 0; i < 8; i++ {
		got = append(got, next(work))
	}
	want = []time.Duration{0, 0, 0, 0, 0, 0, 0, time.Second}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("burst sequence after reset = %v, want %v", got, want)
	}
}
