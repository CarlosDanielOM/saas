package defense

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
)

// Intercept at the command boundary so tests exercise the production key and
// argument assembly without a server or a real connection.
type cacheHook func(redis.Cmder) error

func (h cacheHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h cacheHook) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error { err := h(cmd); cmd.SetErr(err); return err }
}
func (h cacheHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

type fixtureCache struct{ client *redis.Client }

func (c fixtureCache) Client(context.Context, string) (*redis.Client, error) { return c.client, nil }

type fixedClock struct {
	core.RealClock
	at time.Time
}

func (c fixedClock) Now() time.Time { return c.at }

func fixture(t *testing.T, hook cacheHook) *service {
	c := redis.NewClient(&redis.Options{MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	c.AddHook(hook)
	return &service{cache: c, env: &core.Env{Clock: fixedClock{at: time.UnixMilli(1700000000000)}, Redis: fixtureCache{c}, Vars: core.MapVars{}}}
}

func TestSuppressionReceiptAndFailure(t *testing.T) {
	event := "español/⭐"
	receipt := fmt.Sprintf("twitch:c:follow-defense:suppressed:%x", sha256.Sum256([]byte(event)))
	attempts := 0
	failed := errors.New("summary index failure")
	s := fixture(t, func(cmd redis.Cmder) error {
		args := cmd.Args()
		if cmd.Name() != "eval" || args[1] != suppressScript || args[5] != receipt || args[7] != summaries || args[8] != "c" || num(args[10]) != retentionSeconds {
			t.Fatalf("unexpected suppression command: %s", cmd.Name())
		}
		attempts++
		if attempts == 1 {
			return failed
		}
		cmd.(*redis.Cmd).SetVal([]any{int64(1), ""})
		return nil
	})
	if suppressed, err := ShouldSuppressFollowAlerts(t.Context(), s.env, "c", event); suppressed || !errors.Is(err, failed) {
		t.Fatal(suppressed, err)
	}
	if suppressed, err := ShouldSuppressFollowAlerts(t.Context(), s.env, "c", event); !suppressed || err != nil {
		t.Fatal(suppressed, err)
	}
}

func TestCachedBaselineFreshness(t *testing.T) {
	for _, test := range []struct {
		age             time.Duration
		request, usable bool
	}{
		{day, false, true}, {day + time.Millisecond, true, true}, {2 * day, true, true}, {2*day + time.Millisecond, true, false},
	} {
		requested, queued := false, false
		s := fixture(t, func(cmd redis.Cmder) error {
			switch cmd.Name() {
			case "get":
				cmd.(*redis.StringCmd).SetVal(fmt.Sprintf(`{"calculatedAt":%d,"attackThreshold":923}`, 1700000000000-test.age.Milliseconds()))
			case "set":
				requested = true
				cmd.(*redis.BoolCmd).SetVal(true)
			case "zadd":
				if !requested || cmd.Args()[1] != due || !strings.EqualFold(str(cmd.Args()[2]), "lt") {
					t.Fatal(cmd.Args())
				}
				queued = true
				cmd.(*redis.IntCmd).SetVal(1)
			default:
				t.Fatal(cmd.Name())
			}
			return nil
		})
		got, err := s.baselineThreshold(t.Context(), "channel")
		if err != nil || queued != test.request || requested != test.request || test.usable && got != 923 || !test.usable && !math.IsInf(got, 1) {
			t.Fatal(test, got, err)
		}
	}
}

func TestReceiptSuppressesDuplicateAndStorageFailureRetries(t *testing.T) {
	fail := errors.New("cache outage")
	reads := 0
	s := fixture(t, func(cmd redis.Cmder) error {
		if cmd.Name() != "get" || cmd.Args()[1] != "twitch:c:follow-defense:completed:f" {
			t.Fatal("unexpected moderation write", cmd.Name())
		}
		reads++
		if reads == 1 {
			return fail
		}
		cmd.(*redis.StringCmd).SetVal("1")
		return nil
	})
	f := M{"channelID": "c", "eventID": "f"}
	if err := s.applyOnce(t.Context(), f, nil); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	if err := s.applyOnce(t.Context(), f, nil); err != nil || reads != 2 {
		t.Fatal(err)
	}
}

// Simulate a lost reply after Valkey projected the silent wave. The event is
// retried with its original occurrence time, then the receipt stops re-entry.
func TestSilentProjectionRetry(t *testing.T) {
	const now int64 = 1700000000000
	const event = "follow:東京🌱"
	const occurred = now - 4300
	lost := errors.New("projection response lost")
	var state string
	writes, transitions := 0, 0
	done := false
	s := fixture(t, func(cmd redis.Cmder) error {
		args := cmd.Args()
		switch cmd.Name() {
		case "get":
			switch args[1] {
			case key("c", "settings"):
				cmd.(*redis.StringCmd).SetVal(`{"silentThresholdX":1,"attackThreshold":100}`)
			case key("c", "completed:"+event):
				if !done {
					return redis.Nil
				}
				cmd.(*redis.StringCmd).SetVal("1")
			case key("c", "raid"):
				return redis.Nil
			default:
				t.Fatal("unexpected key", args[1])
			}
		case "set":
			switch args[1] {
			case key("c", "completed:"+event):
				done = true
			case key("c", "follow:"+event):
				writes++
			default:
				t.Fatal("unexpected write", args[1])
			}
			cmd.(*redis.StatusCmd).SetVal("OK")
		case "zadd":
			if args[1] == key("c", "recent") && (num(args[2]) != float64(occurred) || args[3] != event) {
				t.Fatal(args)
			}
		case "zcount":
			cmd.(*redis.IntCmd).SetVal(1)
		case "zremrangebyscore":
		case "zrangebyscore":
			cmd.(*redis.StringSliceCmd).SetVal([]string{event})
		case "eval":
			first := 3 + int(num(args[2]))
			switch args[first+1] {
			case "repair", "refresh":
			case "transition":
				transitions++
				candidate := str(args[first+2])
				projected := parse(candidate)
				if projected["triggerEventID"] != event || integer(projected["modeStartedAt"]) != occurred || integer(projected["expiresAt"]) != occurred+60000 || projected["mode"] != "silent" {
					t.Fatal(projected)
				}
				if state == "" {
					state = candidate
					return lost
				}
			default:
				t.Fatal(args[first+1])
			}
			cmd.(*redis.Cmd).SetVal([]any{int64(0), state})
		default:
			t.Fatal(cmd.Name())
		}
		return nil
	})
	f := M{"channelID": "c", "eventID": event, "followedAt": time.UnixMilli(occurred).UTC().Format(time.RFC3339Nano), "moderationExpiresAt": occurred + 60000}
	if err := s.applyOnce(t.Context(), f, nil); !errors.Is(err, lost) || done {
		t.Fatal(err, done)
	}
	for range 2 {
		if err := s.applyOnce(t.Context(), f, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !done || writes != 2 || transitions != 2 {
		t.Fatal(done, writes, transitions)
	}
}
