package platform

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

// Vars is the read-only environment contract used by workers. Production uses
// OSVars; tests inject an in-memory implementation.
type Vars interface {
	Get(string) string
	Lookup(string) (string, bool)
}

// OSVars reads the process environment.
type OSVars struct{}

// Get returns the value of key, or "" when it is unset.
func (OSVars) Get(key string) string {
	return os.Getenv(key)
}

// Lookup returns the value of key and whether it is present.
func (OSVars) Lookup(key string) (string, bool) {
	return os.LookupEnv(key)
}

// MapVars is an in-memory Vars implementation for tests and isolated fixtures.
type MapVars map[string]string

// Get returns the value of key, or "" when it is unset.
func (m MapVars) Get(key string) string {
	return m[key]
}

// Lookup returns the value of key and whether it is present.
func (m MapVars) Lookup(key string) (string, bool) {
	value, ok := m[key]
	return value, ok
}

// Clock is the process clock. Workers and tests call it instead of time directly.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
	Sleep(context.Context, time.Duration) error
}

// RealClock is the wall-clock implementation of Clock.
type RealClock struct{}

// Now returns the current local time.
func (RealClock) Now() time.Time {
	return time.Now()
}

// After waits for d to elapse and then sends the current time on the channel.
func (RealClock) After(d time.Duration) <-chan time.Time {
	return time.After(d)
}

// Sleep waits for d or until ctx is canceled, whichever happens first.
func (RealClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Env carries one worker invocation's identity, dependencies and configuration.
type Env struct {
	Name, Prefix string
	Args         []string // forwarded flags, e.g. --once, --dry-run
	Vars         Vars
	Log          Logger
	Metrics      Metrics
	Clock        Clock
	Mongo        Mongo
	Cache        Cache
	HTTP         Doer
	Twitch       Twitch
	Polar        Polar
	Growth       Growth
	restore      restoreState
	ai           aiLifecycle
}

func (e *Env) envVars() Vars {
	if e != nil && e.Vars != nil {
		return e.Vars
	}
	return OSVars{}
}

// Int reads key as a base-10 integer in [min, max]. A missing or blank value
// uses def. Values outside the bounds are clamped, matching the TS Math.max /
// Math.min configuration rules; a non-integer value is an error.
func (e *Env) Int(key string, def, min, max int64) (int64, error) {
	if min > max {
		return 0, fmt.Errorf("env %s: invalid integer bounds [%d, %d]", key, min, max)
	}
	value := def
	raw := strings.TrimSpace(e.envVars().Get(key))
	if raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("env %s: must be a base-10 integer", key)
		}
		value = parsed
	}
	return clampInt64(value, min, max), nil
}

// Duration reads key as an integer number of milliseconds in [min, max]. A
// missing or blank value uses def. Values outside the bounds are clamped;
// non-integer values and conversions that overflow time.Duration are errors.
func (e *Env) Duration(key string, def, min, max time.Duration) (time.Duration, error) {
	if min > max {
		return 0, fmt.Errorf("env %s: invalid duration bounds [%s, %s]", key, min, max)
	}
	value := def
	raw := strings.TrimSpace(e.envVars().Get(key))
	if raw != "" {
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("env %s: must be an integer number of milliseconds", key)
		}
		if ms > math.MaxInt64/int64(time.Millisecond) || ms < math.MinInt64/int64(time.Millisecond) {
			return 0, fmt.Errorf("env %s: duration is out of range", key)
		}
		value = time.Duration(ms) * time.Millisecond
	}
	return clampDuration(value, min, max), nil
}

func clampInt64(value, min, max int64) int64 {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func clampDuration(value, min, max time.Duration) time.Duration {
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}
