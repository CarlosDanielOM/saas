package platform

import (
	"context"
	"testing"
	"time"
)

type settingsTestClock struct {
	now time.Time
}

func (c settingsTestClock) Now() time.Time                           { return c.now }
func (settingsTestClock) After(time.Duration) <-chan time.Time       { return nil }
func (settingsTestClock) Sleep(context.Context, time.Duration) error { return nil }

type settingsTestLogger struct {
	calls   int
	ctx     context.Context
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     LogOptions
}

func (l *settingsTestLogger) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt LogOptions) error {
	l.calls++
	l.ctx = ctx
	l.level = level
	l.worker = worker
	l.message = message
	l.fields = fields
	l.opt = opt
	return nil
}

func TestVarsOf(t *testing.T) {
	if _, ok := VarsOf(nil).(OSVars); !ok {
		t.Fatal("VarsOf(nil) should return OSVars")
	}
	if _, ok := VarsOf(&Env{}).(OSVars); !ok {
		t.Fatal("VarsOf(empty env) should return OSVars")
	}
	const key = "DIMACRON_SETTINGS_VARS_TEST"
	t.Setenv(key, "from-os-😀")
	if got := VarsOf(&Env{}).Get(key); got != "from-os-😀" {
		t.Fatalf("VarsOf(empty env).Get() = %q", got)
	}

	mapped := MapVars{"VALUE": "ñandú"}
	vars := VarsOf(&Env{Vars: mapped})
	if got := vars.Get("VALUE"); got != "ñandú" {
		t.Fatalf("VarsOf(env).Get() = %q", got)
	}
	if got := vars.Get(key); got != "" {
		t.Fatalf("VarsOf(env) leaked OS variable: %q", got)
	}
}

func TestHasArg(t *testing.T) {
	if HasArg(nil, "--once") || HasArg([]string{}, "--once") {
		t.Fatal("empty args should not match")
	}
	args := []string{"--dry-run", "--once", "--once=true", "once"}
	if !HasArg(args, "--once") {
		t.Fatal("exact flag not found")
	}
	if HasArg(args, "--once=true") != true || HasArg(args, "--") || HasArg(args, "once") != true {
		t.Fatal("exact match semantics changed")
	}
	if HasArg(args, "--once ") || HasArg(args, " --once") {
		t.Fatal("padded flag must not match")
	}
}

func TestClockOfAndNow(t *testing.T) {
	if _, ok := ClockOf(nil).(RealClock); !ok {
		t.Fatal("ClockOf(nil) should return RealClock")
	}
	if _, ok := ClockOf(&Env{}).(RealClock); !ok {
		t.Fatal("ClockOf(empty env) should return RealClock")
	}
	before := time.Now()
	if now := Now(&Env{}); now.Before(before) || now.After(time.Now()) {
		t.Fatalf("Now(empty env) = %s outside wall time", now)
	}

	fixed := time.Date(2026, 12, 17, 10, 11, 12, 13, time.UTC)
	clock := settingsTestClock{now: fixed}
	env := &Env{Clock: clock}
	if got, ok := ClockOf(env).(settingsTestClock); !ok || got != clock {
		t.Fatalf("ClockOf(env) = %#v", ClockOf(env))
	}
	if got := Now(env); !got.Equal(fixed) || got.Location() != time.UTC {
		t.Fatalf("Now(env) = %s, want %s UTC", got, fixed)
	}
}

func TestLogConnection(t *testing.T) {
	LogConnection(nil, context.Background(), LogLevelInfo, "message", "caller")
	LogConnection(&Env{}, context.Background(), LogLevelInfo, "message", "caller")

	logger := &settingsTestLogger{}
	env := &Env{Name: "worker-ñ", Log: logger}
	LogConnection(env, nil, LogLevelError, "Connected to DB from caller-😀", "caller-😀")
	if logger.calls != 1 {
		t.Fatalf("log calls = %d, want 1", logger.calls)
	}
	if logger.ctx == nil {
		t.Fatal("nil context was not replaced")
	}
	if logger.level != LogLevelError || logger.worker != "worker-ñ" ||
		logger.message != "Connected to DB from caller-😀" {
		t.Fatalf("log entry = %+v", logger)
	}
	if logger.fields["caller"] != "caller-😀" {
		t.Fatalf("caller field = %#v", logger.fields["caller"])
	}
	if logger.opt.Destination != LogDestinationConsole {
		t.Fatalf("destination = %q", logger.opt.Destination)
	}

	defaultWorker := &settingsTestLogger{}
	LogConnection(&Env{Log: defaultWorker}, context.Background(), LogLevelInfo, "message", "caller")
	if defaultWorker.worker != "cron" {
		t.Fatalf("default worker = %q, want cron", defaultWorker.worker)
	}
}
