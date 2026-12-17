package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var (
	_ Vars  = OSVars{}
	_ Vars  = MapVars(nil)
	_ Clock = RealClock{}
)

func TestOSVars(t *testing.T) {
	const key = "DIMACRON_PLATFORM_TEST_VALUE"
	t.Setenv(key, "café 漢字 😀")

	var vars Vars = OSVars{}
	if got := vars.Get(key); got != "café 漢字 😀" || !utf8.ValidString(got) {
		t.Fatalf("OSVars.Get() = %q, want exact UTF-8 value", got)
	}
	value, ok := vars.Lookup(key)
	if !ok || value != "café 漢字 😀" {
		t.Fatalf("OSVars.Lookup() = %q, %v", value, ok)
	}
	if value, ok := vars.Lookup("DIMACRON_PLATFORM_TEST_DEFINITELY_UNSET"); ok || value != "" {
		t.Fatalf("OSVars.Lookup(unset) = %q, %v; want empty, false", value, ok)
	}
	if got := vars.Get("DIMACRON_PLATFORM_TEST_DEFINITELY_UNSET"); got != "" {
		t.Fatalf("OSVars.Get(unset) = %q; want empty", got)
	}
}

func TestMapVars(t *testing.T) {
	vars := MapVars{"PRESENT": "ñandú", "EMPTY": ""}
	if got := vars.Get("PRESENT"); got != "ñandú" {
		t.Fatalf("Get(PRESENT) = %q", got)
	}
	if value, ok := vars.Lookup("EMPTY"); !ok || value != "" {
		t.Fatalf("Lookup(EMPTY) = %q, %v; want present empty", value, ok)
	}
	if value, ok := vars.Lookup("MISSING"); ok || value != "" {
		t.Fatalf("Lookup(MISSING) = %q, %v; want absent", value, ok)
	}
	var nilVars MapVars
	if got := nilVars.Get("ANY"); got != "" {
		t.Fatalf("nil MapVars.Get() = %q", got)
	}
	if _, ok := nilVars.Lookup("ANY"); ok {
		t.Fatal("nil MapVars.Lookup() reported present")
	}
}

func TestEnvInt(t *testing.T) {
	tests := []struct {
		name    string
		vars    Vars
		key     string
		def     int64
		min     int64
		max     int64
		want    int64
		wantErr bool
	}{
		{name: "default when missing", vars: MapVars{}, key: "N", def: 25, min: 1, max: 100, want: 25},
		{name: "default when blank", vars: MapVars{"N": "   "}, key: "N", def: 25, min: 1, max: 100, want: 25},
		{name: "valid", vars: MapVars{"N": "42"}, key: "N", def: 25, min: 1, max: 100, want: 42},
		{name: "trimmed", vars: MapVars{"N": " 7\t"}, key: "N", def: 25, min: 1, max: 100, want: 7},
		{name: "clamp low", vars: MapVars{"N": "-5"}, key: "N", def: 25, min: 1, max: 100, want: 1},
		{name: "clamp high", vars: MapVars{"N": "1000"}, key: "N", def: 25, min: 1, max: 100, want: 100},
		{name: "default clamp low", vars: MapVars{}, key: "N", def: 0, min: 1, max: 100, want: 1},
		{name: "default clamp high", vars: MapVars{}, key: "N", def: 500, min: 1, max: 100, want: 100},
		{name: "invalid syntax", vars: MapVars{"N": "12.5"}, key: "N", def: 25, min: 1, max: 100, wantErr: true},
		{name: "invalid word", vars: MapVars{"N": "many"}, key: "N", def: 25, min: 1, max: 100, wantErr: true},
		{name: "invalid bounds", vars: MapVars{"N": "5"}, key: "N", def: 25, min: 10, max: 1, wantErr: true},
		{name: "nil vars falls back to OS environment", vars: nil, key: "DIMACRON_PLATFORM_TEST_UNSET_INT", def: 11, min: 1, max: 100, want: 11},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := &Env{Vars: tt.vars}
			if tt.vars == nil {
				env = &Env{}
			}
			got, err := env.Int(tt.key, tt.def, tt.min, tt.max)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Int() = %d, nil; want error", got)
				}
				if !strings.Contains(err.Error(), tt.key) {
					t.Fatalf("error %q does not name key %q", err, tt.key)
				}
				return
			}
			if err != nil {
				t.Fatalf("Int() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("Int() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestEnvDuration(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		def     time.Duration
		min     time.Duration
		max     time.Duration
		want    time.Duration
		wantErr bool
	}{
		{name: "default when missing", raw: "", def: 5 * time.Second, min: time.Second, max: time.Minute, want: 5 * time.Second},
		{name: "blank default", raw: "  ", def: 5 * time.Second, min: time.Second, max: time.Minute, want: 5 * time.Second},
		{name: "milliseconds", raw: "2500", def: 5 * time.Second, min: time.Second, max: time.Minute, want: 2500 * time.Millisecond},
		{name: "trimmed", raw: " 750\t", def: 5 * time.Second, min: 100 * time.Millisecond, max: time.Minute, want: 750 * time.Millisecond},
		{name: "clamp low", raw: "10", def: 5 * time.Second, min: time.Second, max: time.Minute, want: time.Second},
		{name: "clamp high", raw: "999999", def: 5 * time.Second, min: time.Second, max: time.Minute, want: time.Minute},
		{name: "negative clamps low", raw: "-1000", def: 5 * time.Second, min: time.Second, max: time.Minute, want: time.Second},
		{name: "unit string is not milliseconds", raw: "5s", def: time.Second, min: time.Second, max: time.Minute, wantErr: true},
		{name: "fraction is not milliseconds", raw: "12.5", def: time.Second, min: time.Second, max: time.Minute, wantErr: true},
		{name: "overflow", raw: "9223372036854775807", def: time.Second, min: time.Second, max: time.Hour, wantErr: true},
		{name: "invalid bounds", raw: "1000", def: time.Second, min: time.Minute, max: time.Second, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := MapVars{}
			if tt.raw != "" {
				vars["INTERVAL_MS"] = tt.raw
			}
			env := &Env{Vars: vars}
			got, err := env.Duration("INTERVAL_MS", tt.def, tt.min, tt.max)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Duration() = %s, nil; want error", got)
				}
				if !strings.Contains(err.Error(), "INTERVAL_MS") {
					t.Fatalf("error %q does not name key", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Duration() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("Duration() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestRealClock(t *testing.T) {
	clock := RealClock{}
	before := time.Now()
	now := clock.Now()
	after := time.Now()
	if now.Before(before) || now.After(after) {
		t.Fatalf("Now() = %s outside [%s, %s]", now, before, after)
	}

	<-clock.After(0)

	if err := clock.Sleep(context.Background(), 0); err != nil {
		t.Fatalf("Sleep(0) = %v", err)
	}
	if err := clock.Sleep(context.Background(), -time.Second); err != nil {
		t.Fatalf("Sleep(negative) = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := clock.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("Sleep(canceled) = %v, want context.Canceled", err)
	}
}
