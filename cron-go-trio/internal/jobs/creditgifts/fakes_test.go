package creditgifts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/gifts"
	"dimacron/internal/polar"
	"dimacron/internal/twitch"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Keep the worker's real Twitch, gift provider, cache and billing adapters.
// Only the backing services and the asynchronous activity sink are fakes.
type fixture struct {
	gifts.Store
	core.RealClock
	t                    *testing.T
	now                  time.Time
	gift                 gifts.Gift
	user                 polar.User
	env                  *core.Env
	proc                 *gifts.Processor
	cache                *redis.Client
	noToken              bool
	chatStatus           int
	chatBody             string
	sends                int
	rows                 []ast.ActivityInput
	panicActivity        bool
	polar                map[string]string
	reads, invalidations int
	snapshots            []billing.Credits
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	now := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	id := bson.NewObjectID()
	f := &fixture{t: t, now: now, polar: map[string]string{},
		chatStatus: 200, chatBody: `{"data":[{"message_id":"msg","is_sent":true}]}`,
		gift: gifts.Gift{ID: "gift", RecipientID: id, RecipientChannelID: "42", BuyerLogin: "a🎁b", RecipientLogin: "ana",
			Credits: 40000, PriceCurrency: "usd", PaidAt: now.Add(-time.Hour), PaidOrderID: "purchase", Status: gifts.StatusDelivered,
			DeliveredAt: now, FulfillmentCheckoutID: "checkout", FulfillmentProductID: "free", BenefitID: "benefit", GrantID: "grant"},
	}
	// The source checks the first named Twitch identity, not chat_enabled.
	raw, err := bson.Marshal(bson.M{"_id": id, "language": "es", "plan_tier": "free", "polar_sh_customer_id": nil,
		"accounts": bson.A{bson.M{"type": "twitch", "id": "other", "name": nil}, bson.M{"type": "twitch", "id": "42", "name": "Ana", "chat_enabled": false}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := bson.Unmarshal(raw, &f.user); err != nil {
		t.Fatal(err)
	}
	f.cache = redis.NewClient(&redis.Options{Addr: "offline.invalid:1"})
	f.cache.AddHook(f)
	t.Cleanup(func() { _ = f.cache.Close() })
	f.env = &core.Env{Clock: f, Redis: f, HTTP: f, Vars: core.MapVars{
		"CLIENT_ID": "offline", "POLARSH_OAT": "fixture", "POLARSH_API_BASE_URL": "https://polar.invalid",
	}}
	f.proc = newProcessor(f.env, f, f)
	return f
}

func (f *fixture) Now() time.Time { return f.now }
func (f *fixture) pass(events int, failed bool) {
	f.t.Helper()
	out, err := Pass(f.t.Context(), f.proc)
	if err != nil || out.Events != events || out.Failed != failed || f.gift.LeaseToken != "" {
		f.t.Fatalf("pass = %+v, %v, gift = %+v", out, err, f.gift)
	}
}

func (f *fixture) Claim(_ context.Context, now time.Time, token string) (*gifts.Gift, error) {
	g := &f.gift
	if now.Before(g.NextAttemptAt) || g.LeaseUntil.After(now) ||
		g.Status == gifts.StatusDelivered && (!g.AnnouncedAt.IsZero() || !g.AnnouncementStoppedAt.IsZero()) {
		return nil, nil
	}
	g.LeaseToken, g.LeaseUntil = token, now.Add(gifts.LeaseDuration)
	copy := *g
	return &copy, nil
}

func (f *fixture) Alive(_ context.Context, id, token string) (bool, error) {
	return id == f.gift.ID && token != "" && token == f.gift.LeaseToken && f.gift.LeaseUntil.After(f.now), nil
}

func (f *fixture) Update(ctx context.Context, id, token string, p gifts.Patch) (bool, error) {
	if ok, _ := f.Alive(ctx, id, token); !ok {
		return false, nil
	}
	f.gift.Apply(p)
	return true, nil
}

func (f *fixture) Release(ctx context.Context, id, token string, next time.Time) error {
	if ok, _ := f.Alive(ctx, id, token); !ok {
		f.t.Fatal("invalid release")
	}
	f.gift.NextAttemptAt, f.gift.LeaseToken, f.gift.LeaseUntil = next, "", time.Time{}
	return nil
}

func (f *fixture) User(_ context.Context, id bson.ObjectID) (*polar.User, error) {
	if id != f.user.ID {
		f.t.Fatal("wrong recipient")
	}
	u := f.user
	return &u, nil
}
func (f *fixture) LinkRecipientCustomer(_ context.Context, id bson.ObjectID, customer string) (bool, error) {
	if id != f.user.ID || customer != "customer" {
		f.t.Fatal("wrong billing identity")
	}
	if f.user.CustomerID != "" && f.user.CustomerID != customer {
		return false, nil
	}
	f.user.CustomerID = customer
	return true, nil
}

func (f *fixture) RecordActivity(row ast.ActivityInput) {
	f.rows = append(f.rows, row)
	if f.panicActivity {
		panic("activity unavailable")
	}
}

func (f *fixture) Do(r *http.Request) (*http.Response, error) {
	status, body := 200, ""
	switch {
	case r.Method == "POST" && r.URL.String() == twitch.HelixBaseURL+"/chat/messages":
		f.sends++
		if f.gift.AnnouncementAttempts != f.sends || f.gift.LeaseToken == "" || f.gift.Status != gifts.StatusDelivered {
			f.t.Fatal("send without a reserved attempt on a delivered gift")
		}
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			f.t.Fatal(err)
		}
		if len(payload) != 4 || payload["broadcaster_id"] != "42" || payload["sender_id"] != twitch.BotAccountID ||
			payload["for_source_only"] != true || payload["message"] != gifts.Announcement(&f.gift, f.user.Language) ||
			r.Header.Get("Authorization") != "Bearer app" || r.Header.Get("Client-Id") != "offline" {
			f.t.Fatalf("wrong chat payload %v", payload)
		}
		status, body = f.chatStatus, f.chatBody
	case r.Method == "GET" && r.URL.Host == "polar.invalid":
		f.reads++
		var ok bool
		body, ok = f.polar[r.URL.RequestURI()]
		if !ok {
			f.t.Fatalf("unexpected provider read %s", r.URL.RequestURI())
		}
	default:
		f.t.Fatalf("unexpected external action %s %s", r.Method, r.URL.Path)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func (f *fixture) Client(context.Context, string) (*redis.Client, error) { return f.cache, nil }
func (f *fixture) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) { panic("unexpected Redis connection") }
}
func (f *fixture) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error { panic("unexpected Redis pipeline") }
}
func (f *fixture) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		a := cmd.Args()
		switch cmd.Name() {
		case "get":
			switch a[1] {
			case "app:twitch:token":
				if f.noToken {
					return errors.New("cache unavailable")
				}
				cmd.(*redis.StringCmd).SetVal("app")
			case polar.CreditsKey("42"), billing.PlanCacheFenceKey("42"):
				return redis.Nil
			default:
				f.t.Fatalf("unexpected GET %v", a)
			}
		case "set":
			if !strings.HasPrefix(a[1].(string), "logger:twitch:42:error:") {
				f.t.Fatal("unexpected SET")
			}
		case "del":
			if len(a) != 2 || a[1] != polar.CreditsKey("42") || f.user.CustomerID != "customer" {
				f.t.Fatal("wrong cache invalidation")
			}
			f.invalidations++
		case "eval":
			if len(a) != 12 || a[2] != 4 || a[3] != polar.CreditsKey("42") || a[9] != "write" {
				f.t.Fatal("unexpected billing mutation")
			}
			var snapshot billing.Credits
			if err := json.Unmarshal([]byte(a[8].(string)), &snapshot); err != nil {
				f.t.Fatal(err)
			}
			f.snapshots = append(f.snapshots, snapshot)
			cmd.(*redis.Cmd).SetVal(int64(1))
		default:
			f.t.Fatalf("unexpected cache command %s", cmd.Name())
		}
		return nil
	}
}
