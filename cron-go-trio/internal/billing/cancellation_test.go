package billing

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/redis/go-redis/v9"
)

func checkCleanupContext(t *testing.T, ctx context.Context) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil || time.Until(deadline) > time.Second {
		t.Fatal("expected live, bounded cache cleanup")
	}
}

func TestCreditProviderDeadline(t *testing.T) {
	for _, tc := range []struct {
		name                                              string
		refresh, fenced, fenceError, flagError, exhausted bool
		limit, balance                                    float64
	}{
		{name: "unavailable estimate", limit: ProLimit, balance: ProLimit},
		{name: "either exhaustion flag", refresh: true, exhausted: true, limit: ProLimit},
		{name: "plan changed", fenced: true, limit: FreeLimit},
		{name: "unknown fence", refresh: true, fenceError: true, limit: FreeLimit},
		{name: "flags unavailable", flagError: true, limit: ProLimit, balance: ProLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 750*time.Millisecond)
				defer cancel()
				calls, fenceReads, flagReads := 0, 0, 0
				c := offlineClient(func(req *http.Request) (*http.Response, error) {
					calls++
					if calls != 1 || req.Method != "GET" || req.URL.Path != "/v1/customers/c/state" {
						t.Fatal("unexpected Polar request")
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				})
				attachContext(t, c, func(read context.Context, cmd redis.Cmder) {
					a := cmd.Args()
					if calls > 0 {
						checkCleanupContext(t, read)
					}
					switch cmd.Name() {
					case "get":
						if a[1] == creditKeys("1")[0] && !tc.refresh && calls == 0 {
							cmd.SetErr(redis.Nil)
							return
						}
						if a[1] != PlanCacheFenceKey("1") {
							t.Fatal(a)
						}
						fenceReads++
						switch {
						case calls > 0 && tc.fenced:
							cmd.(*redis.StringCmd).SetVal("new")
						case calls > 0 && tc.fenceError:
							cmd.SetErr(errors.New("cache unavailable"))
						default:
							cmd.SetErr(redis.Nil)
						}
					case "exists":
						flagReads++
						if fenceReads != 2 || tc.fenced || tc.fenceError || len(a) != 3 || a[1] != "twitch:1:ai:exhaust" || a[2] != "1:ai:exhaust" {
							t.Fatal(a)
						}
						if tc.flagError {
							cmd.SetErr(errors.New("flags unavailable"))
						} else if tc.exhausted {
							cmd.(*redis.IntCmd).SetVal(1)
						}
					default:
						t.Fatal("fallback must be read only", a)
					}
				})
				read := c.GetCredits
				if tc.refresh {
					read = c.RefreshCredits
				}
				got, err := read(ctx, User{CustomerID: "c", PlanTier: Pro}, "1", true)
				want := c.unavailable()
				want.Limit, want.Balance = tc.limit, tc.balance
				if tc.exhausted {
					want.Used, want.Status, want.Available = tc.limit, "exhausted", true
				}
				if err != nil || got != want || calls != 1 || fenceReads != 2 || (!tc.fenced && !tc.fenceError && flagReads != 1) {
					t.Fatalf("got %+v, %v, want %+v (requests %d, fence %d, flags %d)", got, err, want, calls, fenceReads, flagReads)
				}
			})
		})
	}
}

func TestCreditReadStopsOnLeaseCancellation(t *testing.T) {
	parent, stop := context.WithCancel(t.Context())
	defer stop()
	ctx, cancel := context.WithTimeout(parent, time.Minute)
	defer cancel()
	c := offlineClient(func(req *http.Request) (*http.Response, error) {
		stop()
		return nil, req.Context().Err()
	})
	attach(t, c, func(cmd redis.Cmder) {
		if ctx.Err() != nil || cmd.Name() != "get" {
			t.Fatal("continued after losing lease", cmd.Args())
		}
		cmd.SetErr(redis.Nil)
	})
	got, err := c.GetCredits(ctx, User{CustomerID: "c", PlanTier: Pro}, "1", false)
	if !errors.Is(err, context.Canceled) || got.Available || got.Balance != 0 {
		t.Fatal(got, err)
	}
}

func TestConfirmedFlushLostLockDoesNotRetry(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	calls, trims := 0, 0
	c := offlineClient(func(*http.Request) (*http.Response, error) {
		calls++
		stop()
		return response(200, `{"inserted":1}`)
	})
	attachContext(t, c, func(cleanup context.Context, cmd redis.Cmder) {
		a := cmd.Args()
		switch cmd.Name() {
		case "lrange":
			cmd.(*redis.StringSliceCmd).SetVal([]string{`{"name":"ai_usage","customerId":"c"}`})
		case "eval":
			checkCleanupContext(t, cleanup)
			if a[1] != trimConfirmed || a[3] != "lock" || a[4] != "queue" || a[5] != "expired" || a[6] != 1 {
				t.Fatal(a)
			}
			trims++
			cmd.(*redis.Cmd).SetVal(int64(0))
		default:
			t.Fatal(a)
		}
	})
	q := queue{cache: c.env.Redis.(testCache).client, key: "queue", lock: "lock", token: "expired"}
	if err := c.flush(ctx, q); err == nil || calls != 1 || trims != 1 {
		t.Fatal(err, calls, trims)
	}
}
