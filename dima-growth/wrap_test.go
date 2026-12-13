package main

import (
	"testing"
	"time"
)

func TestWrapWindow(t *testing.T) {
	for _, tc := range []struct {
		now        string
		year       int
		start, end string
	}{
		{"2028-01-03T08:30:00Z", 2027, "2027-01-01", "2027-12-31"},
		{"2027-12-31T23:30:00-03:00", 2028, "2028-01-01", "2028-01-01"},
		{"2027-12-31T23:30:00Z", 2028, "", ""},
		{"2027-12-31T23:30:00Z", 2022, "", ""},
		{"2032-02-29T04:30:00Z", 2027, "2027-03-01", "2027-12-31"},
	} {
		now, err := time.Parse(time.RFC3339, tc.now)
		if err != nil {
			t.Fatal(err)
		}
		start, end, ok := wrapWindow(now, tc.year)
		if ok != (tc.start != "") || ok && (start.Format(time.DateOnly) != tc.start || end.Format(time.DateOnly) != tc.end) {
			t.Errorf("%+v got %v..%v ok=%v", tc, start, end, ok)
		}
	}
}
