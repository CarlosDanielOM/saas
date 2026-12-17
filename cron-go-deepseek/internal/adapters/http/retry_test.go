package httpx

import (
	"math"
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfter(t *testing.T) {
	now := time.Unix(1, 0).UTC() // 1970-01-01T00:00:01Z
	tests := []struct {
		name  string
		value string
		now   time.Time
		want  time.Duration
		ok    bool
	}{
		{name: "seconds", value: "5", now: now, want: 5 * time.Second, ok: true},
		{name: "zero", value: "0", now: now, want: 0, ok: true},
		{name: "fractional seconds", value: "1.5", now: now, want: 1500 * time.Millisecond, ok: true},
		{name: "trimmed", value: " 2 ", now: now, want: 2 * time.Second, ok: true},
		{name: "http date future", value: "Thu, 01 Jan 1970 00:01:00 GMT", now: now, want: 59 * time.Second, ok: true},
		{name: "http date past", value: "Thu, 01 Jan 1970 00:00:00 GMT", now: now, want: 0, ok: true},
		{name: "rfc850 date", value: "Thursday, 01-Jan-70 00:01:00 GMT", now: now, want: 59 * time.Second, ok: true},
		{name: "rfc3339 date", value: "1970-01-01T00:01:00Z", now: now, want: 59 * time.Second, ok: true},
		{name: "empty", value: "", now: now, ok: false},
		{name: "whitespace", value: "   ", now: now, ok: false},
		{name: "negative", value: "-1", now: now, ok: false},
		{name: "nan", value: "NaN", now: now, ok: false},
		{name: "inf", value: "Inf", now: now, ok: false},
		{name: "garbage", value: "soon", now: now, ok: false},
		{name: "huge saturates", value: "999999999999999999999", now: now, want: time.Duration(math.MaxInt64), ok: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseRetryAfter(tc.value, tc.now)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("ParseRetryAfter(%q) = %v, %v; want %v, %v", tc.value, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestRetryAfterHelpers(t *testing.T) {
	now := time.Unix(1, 0).UTC()
	if _, ok := RetryAfter(nil, now); ok {
		t.Fatal("nil response should not be ok")
	}
	if _, ok := RetryAfterFromHeader(nil, now); ok {
		t.Fatal("nil header should not be ok")
	}

	resp := &http.Response{Header: make(http.Header)}
	if _, ok := RetryAfter(resp, now); ok {
		t.Fatal("missing header should not be ok")
	}
	resp.Header.Set("Retry-After", "30")
	got, ok := RetryAfter(resp, now)
	if !ok || got != 30*time.Second {
		t.Fatalf("RetryAfter = %v, %v; want 30s, true", got, ok)
	}

	header := http.Header{"Retry-After": []string{"Thu, 01 Jan 1970 00:01:00 GMT"}}
	got, ok = RetryAfterFromHeader(header, now)
	if !ok || got != 59*time.Second {
		t.Fatalf("RetryAfterFromHeader date = %v, %v; want 59s, true", got, ok)
	}
}
