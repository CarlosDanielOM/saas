package billing

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// Intercept go-redis before dispatch. The dial hook never permits a connection.
type commands func(context.Context, redis.Cmder)

func (h commands) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) { panic("unexpected Redis connection") }
}
func (h commands) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return nil
}
func (h commands) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error { h(ctx, cmd); return cmd.Err() }
}

type testCache struct{ client *redis.Client }

func (r testCache) Client(context.Context, string) (*redis.Client, error) { return r.client, nil }
func attach(t *testing.T, c *Client, handler func(redis.Cmder)) {
	t.Helper()
	attachContext(t, c, func(_ context.Context, cmd redis.Cmder) { handler(cmd) })
}
func attachContext(t *testing.T, c *Client, handler commands) {
	t.Helper()
	cache := redis.NewClient(&redis.Options{Addr: "offline.invalid:1"})
	cache.AddHook(handler)
	t.Cleanup(func() { cache.Close() })
	c.env.Redis = testCache{cache}
}

func TestDurableUsageRetry(t *testing.T) {
	finalCtx, stop := context.WithCancel(t.Context())
	defer stop()
	var pending, receipts []string
	var debits, calls, hooks int
	var owner string
	c := offlineClient(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Path != "/v1/events/ingest" || req.Method != "POST" || hooks != 1 || debits != 1 || len(receipts) != 1 {
			t.Fatal("projection must precede delivery")
		}
		var body struct{ Events []map[string]any }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body.Events) != 1 || body.Events[0]["external_id"] != "語" || body.Events[0]["customer_id"] != "c" {
			t.Fatal(body)
		}
		switch calls {
		case 1:
			return response(503, "unavailable")
		case 2:
			return response(200, `{"inserted":0,"duplicates":0}`)
		default:
			pending = append(pending, "new")
			stop()
			return response(200, `{"inserted":0,"duplicates":1}`)
		}
	})
	attachContext(t, c, func(ctx context.Context, cmd redis.Cmder) {
		a := cmd.Args()
		switch cmd.Name() {
		case "set":
			if owner != "" || a[1] != "locks:polar-ingest:42" {
				t.Fatal(a)
			}
			owner = a[2].(string)
			cmd.(*redis.BoolCmd).SetVal(true)
		case "type":
			cmd.(*redis.StatusCmd).SetVal("list")
		case "rpush":
			switch a[1] {
			case receiptQueue:
				receipts = append(receipts, a[2].(string))
			case "twitch:42:ai:polarshevent":
				pending = append(pending, a[2].(string))
			default:
				t.Fatal(a)
			}
		case "lrange":
			cmd.(*redis.StringSliceCmd).SetVal(slices.Clone(pending))
		case "eval":
			switch a[1] {
			case applyUsage:
				if len(pending) != 1 || a[6] != fmt.Sprintf("twitch:42:ai:usage-local:%x", sha256.Sum256([]byte("語"))) || a[7] != 123.0 || a[9] != 3 || a[10] != 2678400 || a[11] != "1" {
					t.Fatal(a)
				}
				debits++
			case releaseLock:
				checkCleanupContext(t, ctx)
				if a[4] != owner {
					t.Fatal("wrong owner")
				}
				owner = ""
			case trimConfirmed:
				checkCleanupContext(t, ctx)
				if a[5] != owner || a[6] != 1 || calls != 3 {
					t.Fatal("unexpected trim", a)
				}
				pending = pending[1:]
			default:
				t.Fatal(a)
			}
			cmd.(*redis.Cmd).SetVal(int64(1))
		default:
			t.Fatal(a)
		}
	})
	u := Usage{CustomerID: "c", ChannelID: "42", ExternalID: "語", Cost: 0.123, OnProjected: func() { hooks++; panic("bookkeeping failed") }}
	r, err := c.Ingest(t.Context(), u)
	if err == nil || !r.Queued || len(pending) != 1 || owner != "" {
		t.Fatal(r, err, pending)
	}
	if err = c.Flush(t.Context(), "42"); err == nil || len(pending) != 1 {
		t.Fatal("partial ack removed data")
	}
	if err = c.Flush(finalCtx, "42"); err != nil || !slices.Equal(pending, []string{"new"}) || owner != "" || calls != 3 || debits != 1 || len(receipts) != 1 {
		t.Fatal(err, pending)
	}
	var receipt map[string]any
	if err = json.Unmarshal([]byte(receipts[0]), &receipt); err != nil || receipt["id"] != "語" || receipt["enqueuedAt"] == nil || receipt["credits"] != 123.0 {
		t.Fatal(receipt, err)
	}
}

func TestImmediateGrantAndCacheOrdering(t *testing.T) {
	calls, receipts, queued, debits := 0, 0, 0, 0
	c := offlineClient(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(200, `{"inserted":0}`)
		}
		if calls == 3 {
			var body struct{ Events []map[string]any }
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			e := body.Events[0]
			m := object(e["metadata"])
			if e["external_id"] != "period" || m["credits"] != -5000.0 || m["entry_kind"] != "adjustment" || m["cost"] != 0.0 || m["_cost"] != nil {
				t.Fatal(e)
			}
		}
		return response(200, `{"inserted":1}`)
	})
	attach(t, c, func(cmd redis.Cmder) {
		a := cmd.Args()
		switch cmd.Name() {
		case "set":
			cmd.(*redis.BoolCmd).SetVal(true)
		case "type":
			cmd.(*redis.StatusCmd).SetVal("none")
		case "rpush":
			if a[1] == receiptQueue {
				receipts++
				if receipts == 2 {
					var r map[string]any
					if json.Unmarshal([]byte(a[2].(string)), &r) != nil || r["adjustmentType"] != "monthly_reset" {
						t.Fatal(a)
					}
				}
			} else {
				queued++
			}
		case "eval":
			if a[1] == applyUsage {
				debits++
				cmd.(*redis.Cmd).SetVal(int64(2))
			} else if a[1] != releaseLock {
				t.Fatal(a)
			}
		default:
			t.Fatal(a)
		}
	})
	u := Usage{CustomerID: "c", ChannelID: "1", Mode: "immediate", LLM: &LLM{}, Cost: 1, NoCharge: true}
	if _, err := c.Ingest(t.Context(), u); err == nil || receipts != 0 || debits != 0 {
		t.Fatal("incomplete immediate charge projected")
	}
	if _, err := c.Ingest(t.Context(), u); err != nil || receipts != 1 || debits != 0 {
		t.Fatal("sponsored usage", err)
	}
	if err := c.GrantCredits(t.Context(), Grant{CustomerID: "c", ChannelID: "1", ExternalID: "period", Credits: 5000.99, Source: "free_credit_reset_worker"}); err != nil {
		t.Fatal(err)
	}
	projected := false
	u.Mode = "cache"
	u.NoCharge = false
	u.OnProjected = func() { projected = true }
	if _, err := c.Ingest(t.Context(), u); err != nil || calls != 3 || queued != 1 || receipts != 3 || debits != 1 || !projected {
		t.Fatal("cache-only", err)
	}
}

func TestConcurrentPlanFence(t *testing.T) {
	for _, fail := range []bool{false, true} {
		published := false
		c := offlineClient(func(req *http.Request) (*http.Response, error) {
			published = true
			if fail {
				return response(503, "retry")
			}
			return response(200, fmt.Sprintf(`{"active_meters":[{"meter_id":"%s","consumed_units":5}]}`, MeterID))
		})
		attach(t, c, func(cmd redis.Cmder) {
			a := cmd.Args()
			switch cmd.Name() {
			case "get":
				if a[1] == PlanCacheFenceKey("1") && published {
					cmd.(*redis.StringCmd).SetVal("new")
				} else {
					cmd.SetErr(redis.Nil)
				}
			case "eval":
				if a[1] != acceptCredits || a[6] != PlanCacheFenceKey("1") || a[7] != "" || a[9] != "write" || a[11] != 300 {
					t.Fatal(a)
				}
				cmd.(*redis.Cmd).SetVal(int64(0))
			default:
				t.Fatal("touched flags after invalidation", a)
			}
		})
		s, err := c.GetCredits(t.Context(), User{CustomerID: "c", PlanTier: Pro}, "1", true)
		if !published || err != nil || s.Available || s.Limit != FreeLimit || s.Balance != 0 {
			t.Fatal(s, err)
		}
	}
}

type advancingClock struct{ now time.Time }

func (c *advancingClock) Now() time.Time                       { return c.now }
func (c *advancingClock) After(time.Duration) <-chan time.Time { panic("unexpected timer") }
func (c *advancingClock) Sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

func TestBusyFlushAndLegacyQueue(t *testing.T) {
	c := offlineClient(func(*http.Request) (*http.Response, error) { panic("busy lock must not send") })
	clock := &advancingClock{now: time.Unix(0, 0)}
	c.env.Clock = clock
	const old = `{"name":"ai_usage","customerId":"c","externalId":"old","metadata":{"cost":0.000000123456}}`
	migrated, queued := false, false
	attach(t, c, func(cmd redis.Cmder) {
		a := cmd.Args()
		switch cmd.Name() {
		case "set":
			cmd.(*redis.BoolCmd).SetVal(false)
		case "type":
			cmd.(*redis.StatusCmd).SetVal("string")
		case "get":
			cmd.(*redis.StringCmd).SetVal("[" + old + "]")
		case "eval":
			if a[1] != replaceLegacy || a[5] != old {
				t.Fatal(a)
			}
			migrated = true
			cmd.(*redis.Cmd).SetVal(int64(1))
		case "rpush":
			if a[1] != receiptQueue {
				queued = true
			}
		default:
			t.Fatal(a)
		}
	})
	_, err := c.Ingest(t.Context(), Usage{CustomerID: "c", ChannelID: "42"})
	if err != nil || !migrated || !queued || clock.Now().UnixMilli() != 2800 {
		t.Fatal(err, migrated, queued, clock.Now())
	}
	if err = c.Flush(t.Context(), "42"); err == nil {
		t.Fatal("reported success while lease held")
	}
}
