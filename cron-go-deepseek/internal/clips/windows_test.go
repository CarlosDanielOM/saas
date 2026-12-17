package clips

import (
	"math"
	"reflect"
	"testing"
)

func testMoment(start, confidence float64) AudioCandidate {
	return AudioCandidate{
		StartSeconds:  start,
		PayoffSeconds: start + 10,
		EndSeconds:    start + 20,
		Reason:        "setup and reaction",
		Confidence:    confidence,
	}
}

func TestAudioWindowsUseRealDurationAndHalfOpenCores(t *testing.T) {
	if _, err := AudioWindows(math.Inf(1)); err == nil {
		t.Fatal("expected invalid duration error")
	}
	windows, err := AudioWindows(603.25)
	if err != nil {
		t.Fatal(err)
	}
	want := []AudioWindow{
		{Start: 0, DurationSeconds: 315, CoreStartSeconds: 0, CoreEndSeconds: 300},
		{Start: 285, DurationSeconds: 318.25, CoreStartSeconds: 15, CoreEndSeconds: 315},
		{Start: 585, DurationSeconds: 18.25, CoreStartSeconds: 15, CoreEndSeconds: 18.25},
	}
	if !reflect.DeepEqual(windows, want) {
		t.Fatalf("windows = %#v, want %#v", windows, want)
	}
	long, err := AudioWindows(14400)
	if err != nil {
		t.Fatal(err)
	}
	if len(long) != 48 {
		t.Fatalf("long windows = %d", len(long))
	}
	total := 0.0
	for _, window := range long {
		total += window.CoreEndSeconds - window.CoreStartSeconds
	}
	if total != 14400 {
		t.Fatalf("core coverage = %v", total)
	}
	shifted := ShiftCandidate(testMoment(5, 0.8), 285)
	if !reflect.DeepEqual(shifted, testMoment(290, 0.8)) {
		t.Fatalf("shifted = %#v", shifted)
	}
}

func TestShortlistRanksSuppressesAndCaps(t *testing.T) {
	best := testMoment(40, 0.99)
	nearby := testMoment(55, 0.8)
	nearby.PayoffSeconds = 57
	pool := []AudioCandidate{testMoment(31, 0.8), nearby, testMoment(90, 0.8), testMoment(140, 0.8), testMoment(190, 0.8), testMoment(240, 0.8), best}
	got := Shortlist(pool, 3508)
	want := []AudioCandidate{best, testMoment(90, 0.8), testMoment(140, 0.8), testMoment(190, 0.8)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shortlist = %#v, want %#v", got, want)
	}
	if got := Shortlist(pool, 300); len(got) != 1 || got[0] != best {
		t.Fatalf("300s shortlist = %#v", got)
	}
	if got := Shortlist(nil, 14400); len(got) != 0 {
		t.Fatalf("empty shortlist = %#v", got)
	}
	a := testMoment(30, 0.8)
	b := testMoment(38, 0.8)
	if !DuplicateCut(a.StartSeconds, a.EndSeconds, b.StartSeconds, b.EndSeconds) {
		t.Fatal("expected overlapping cuts to duplicate")
	}
	c := testMoment(50, 0.8)
	if DuplicateCut(a.StartSeconds, a.EndSeconds, c.StartSeconds, c.EndSeconds) {
		t.Fatal("expected separate cuts not to duplicate")
	}
}

func TestReviewWindowClampsEdgesAndKeepsFractionalTimes(t *testing.T) {
	if got := ReviewWindow(testMoment(2, 0.8), 80).Start; got != 0 {
		t.Fatalf("edge start = %v", got)
	}
	window := ReviewWindow(testMoment(160.25, 0.8), 181.5)
	if window.Start != 152 || window.DurationSeconds != 29.5 {
		t.Fatalf("window = %#v", window)
	}
	restored := ShiftCandidate(window.Candidate, window.Start)
	want := testMoment(160.25, 0.8)
	if !reflect.DeepEqual(restored, want) {
		t.Fatalf("restored = %#v, want %#v", restored, want)
	}
}
