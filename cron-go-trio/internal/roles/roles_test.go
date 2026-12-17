package roles

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type clock struct {
	core.RealClock
	at time.Time
}

func (c clock) Now() time.Time { return c.at }

type grants map[role][]bson.M

func (g grants) candidates(_ context.Context, r role, _ time.Time, n int) ([]bson.M, error) {
	return g[r][:min(len(g[r]), n)], nil
}

func (g grants) remove(_ context.Context, r role, row bson.M) error {
	g[r] = slices.DeleteFunc(g[r], func(a bson.M) bool { return a["_id"] == row["_id"] })
	return nil
}

type notices struct {
	raw    []string
	status string
	fail   bool
}

func (n *notices) append(_ context.Context, id, raw string) error {
	if n.fail {
		return errors.New("append failed")
	}
	n.raw = append(n.raw, raw)
	return nil
}

func (n *notices) list(context.Context, string) ([]string, error) { return slices.Clone(n.raw), nil }

func (n *notices) acknowledge(_ context.Context, id string, items []string) error {
	n.raw = n.raw[len(items):]
	return nil
}

func (n *notices) board(context.Context) (string, error) { return n.status, nil }

type api struct {
	vipResult, modResult twitch.RoleResult
	vips, mods           []string
}

func (a *api) RemoveChannelVIP(_ context.Context, id, user string) twitch.RoleResult {
	a.vips = append(a.vips, id+"/"+user)
	return a.vipResult
}

func (a *api) RemoveChannelModerator(_ context.Context, id, user string) twitch.RoleResult {
	a.mods = append(a.mods, id+"/"+user)
	return a.modResult
}

func TestExpiry(t *testing.T) {
	legacy := bson.M{"expireDate": bson.M{"year": "2024", "month": int32(1), "day": 29}}
	at, ok := VIPExpiry(legacy)
	if !ok || !at.Equal(time.Date(2024, 2, 29, 23, 59, 59, 999000000, time.Local)) {
		t.Fatal(at)
	}
	legacy["expireTimestamp"] = bson.DateTime(1234)
	if at, ok = VIPExpiry(legacy); !ok || at.UnixMilli() != 1234 {
		t.Fatal(at)
	}
	for _, bad := range []bson.M{{}, {"expireTimestamp": "2023-02-14"}, {"expireDate": bson.M{"year": 2024, "month": 0}}, {"expireDate": bson.M{"year": 2024, "month": 0, "day": 3.5}}} {
		if _, ok = VIPExpiry(bad); ok {
			t.Fatal(bad)
		}
	}
}

func TestRemovalRetriesAndDefinitiveResponse(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	grants := grants{
		vip: {{"_id": 1, "userID": "5", "channelID": "7", "username": "\ufeff@@É猫🎤 ", "expireTimestamp": now},
			{"_id": 2, "expireTimestamp": now.Add(time.Hour)}, {"_id": 3, "expireDate": "bad"}},
		moderator: {{"_id": 4, "userID": "42", "channelID": "7", "username": "", "expireTimestamp": now}},
	}
	service := &api{
		vipResult: twitch.RoleResult{Error: true, Status: 429, Message: "try later"},
		modResult: twitch.RoleResult{Error: true, Status: 400, Message: "User DOES NOT HAVE MODERATOR status"},
	}
	pending := &notices{status: `[{"channelID":"7","fetchedAt":"2025-12-31T23:58:59.999Z"}]`}
	env := core.NewEnv(nil)
	env.Vars = core.MapVars{}
	env.Clock = clock{at: now}
	var sent []string
	client := Client{env: env, db: grants, twitch: service, pending: pending, maxAge: time.Minute,
		send: func(_ context.Context, id, text string) error { sent = append(sent, id+" "+text); return nil }}
	run := func() error { return client.Tick(t.Context(), 10, "interval") }
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if len(grants[vip]) != 3 || len(grants[moderator]) != 0 || len(sent) != 0 || len(pending.raw) != 1 {
		t.Fatal(grants, sent, pending)
	}
	if pending.raw[0] != `{"role":"moderator","username":"","userID":"42","removedAt":"2026-01-01T00:00:00.000Z"}` {
		t.Fatal(pending.raw)
	}
	service.vipResult = twitch.RoleResult{}
	pending.fail = true
	if err := run(); err == nil || len(grants[vip]) != 3 {
		t.Fatal(err, grants)
	}
	service.vipResult = twitch.RoleResult{Error: true, Status: 400, Message: "User is NOT A VIP"}
	pending.fail = false
	pending.status = `[{"channelID":7,"fetchedAt":"2025-12-31T23:59:00Z"}]`
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(service.vips, []string{"7/5", "7/5", "7/5"}) || !slices.Equal(service.mods, []string{"7/42"}) {
		t.Fatal(service)
	}
	if len(grants[vip]) != 2 || len(pending.raw) != 0 || !slices.Equal(sent, []string{"7 @é猫🎤 has been removed from VIP", "7 @42 has been removed from moderator"}) {
		t.Fatal(sent, grants, pending)
	}
}

func TestFlushReplayDedupeAndCompression(t *testing.T) {
	n := &notices{raw: []string{"{", `{"role":"vip","username":" @@İ🌈 "}`, `{"role":"vip","username":"i̇🌈"}`, `{"role":"owner","username":"x"}`}}
	for i := range 6 {
		n.raw = append(n.raw, fmt.Sprintf(`{"role":"moderator","userID":"%d"}`, i))
	}
	var sent []string
	client := Client{pending: n, send: func(_ context.Context, id, text string) error {
		sent = append(sent, text)
		if len(sent) == 2 {
			return errors.New("held")
		}
		if len(sent) == 4 {
			n.raw = append(n.raw, "concurrent")
		}
		return nil
	}}
	if _, err := client.Flush(t.Context(), "1"); err == nil || len(n.raw) != 10 {
		t.Fatal(err, n.raw)
	}
	if count, err := client.Flush(t.Context(), "1"); err != nil || count != 7 {
		t.Fatal(count, err)
	}
	if len(sent) != 4 || !slices.Equal(sent[:2], sent[2:]) || sent[0] != "@i̇🌈 has been removed from VIP" || sent[1] != "6 users were removed from moderator" || !slices.Equal(n.raw, []string{"concurrent"}) {
		t.Fatal(sent, n.raw)
	}
	if !absent("is not moderator") || absent("forbidden") {
		t.Fatal("wrong role classification")
	}
}

func TestLegacyNumericIDsAndCompressionBoundary(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	live := liveChannels(`[{"channelID":123456789,"fetchedAt":"2026-01-01T00:00:00Z"},{"channelID":"stale","fetchedAt":"invalid"}]`, now, time.Minute)
	if len(live) != 1 || !live["123456789"] {
		t.Fatal(live)
	}
	raw := []string{`{"role":"vip","userID":987654321}`}
	for _, name := range []string{"a", "b", "c", "d"} {
		raw = append(raw, fmt.Sprintf(`{"role":"vip","username":"%s"}`, name))
	}
	texts, n := messages(raw)
	if n != 5 || len(texts) != 5 || texts[0] != "@987654321 has been removed from VIP" {
		t.Fatal(texts)
	}
}
