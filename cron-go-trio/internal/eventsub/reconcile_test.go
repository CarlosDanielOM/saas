package eventsub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeRepo struct {
	rows, upserts, sets, deletes []bson.M
	raids                        bool
}

func (f *fakeRepo) active(context.Context) (channels, error) {
	return channels{[]string{"7"}, map[string]string{"7": "霜🌙"}}, nil
}
func (f *fakeRepo) raid(context.Context, string, bool, bool) (bool, error) { return f.raids, nil }
func (f *fakeRepo) find(_ context.Context, q bson.M) ([]bson.M, error) {
	if q["type"] == bits {
		return nil, nil
	}
	return f.rows, nil
}
func (f *fakeRepo) one(context.Context, bson.M) (bson.M, error) { return nil, nil }
func (f *fakeRepo) upsert(_ context.Context, row bson.M) error {
	f.upserts = append(f.upserts, row)
	return nil
}
func (f *fakeRepo) set(_ context.Context, _ bson.M, set bson.M, _ bool) error {
	f.sets = append(f.sets, set)
	return nil
}
func (f *fakeRepo) remove(_ context.Context, q bson.M, _ bool) (int64, error) {
	f.deletes = append(f.deletes, q)
	return 1, nil
}

type fakeHelix struct {
	calls       []twitch.Request
	reply       func(twitch.Request) (*twitch.Response, error)
	streamerErr error
}

func (f *fakeHelix) AppCredential(context.Context) (twitch.Credential, error) {
	return twitch.Credential{Role: twitch.RoleApp, ClientID: "app", Token: "fake"}, nil
}
func (f *fakeHelix) Account(context.Context, string) (*twitch.Account, error) {
	return &twitch.Account{Name: "霜🌙"}, nil
}
func (f *fakeHelix) StreamerCredential(context.Context, string, twitch.Secret) (twitch.Credential, error) {
	return twitch.Credential{Role: twitch.RoleStreamer}, f.streamerErr
}
func (f *fakeHelix) Helix(_ context.Context, c twitch.Credential, q twitch.Request) (*twitch.Response, error) {
	if c.Role != twitch.RoleApp || q.Path != endpoint {
		return nil, errors.New("bad credentials or path")
	}
	f.calls = append(f.calls, q)
	return f.reply(q)
}
func fixture() (p *pass, r *fakeRepo, f *fakeHelix) {
	r = &fakeRepo{}
	f = &fakeHelix{}
	env := &core.Env{Vars: core.MapVars{"TWITCH_EVENTSUB_SECRET": "test!"}, Clock: core.RealClock{}}
	p = &pass{env: env, repo: r, tw: f, opts: Options{MissingGrace: 12 * time.Hour, UnhealthyMinCount: 5, UnhealthyRatio: .25}}
	p.channels, _ = r.active(context.Background())
	return
}
func reply(code int, body string) (*twitch.Response, error) {
	return &twitch.Response{Status: code, Body: []byte(body)}, nil
}
func sample(t template, id, status string, at time.Time) bson.M {
	return bson.M{"id": id, "type": t.kind, "version": t.version, "condition": t.condition("7"), "status": status, "created_at": doc.ISOTime(at), "cost": float64(1)}
}

func TestCatalogAndPending(t *testing.T) {
	now := time.Unix(10000, 0).UTC()
	keys := map[string]bool{}
	for _, tmpl := range catalog {
		row := sample(tmpl, "id", "webhook_callback_verification_pending", now.Add(-30*time.Minute))
		k := rowKey(row)
		if channel(row) != "7" || keys[k] || !healthy(row, now) || healthy(row, now.Add(time.Millisecond)) {
			t.Fatal(k)
		}
		keys[k] = true
	}
	if len(keys) != 30 || catalog[0].condition("7")["user_id"] != "698614112" || catalog[2].condition("7")["moderator_user_id"] != "698614112" {
		t.Fatal(len(keys))
	}
	if !keys[key("channel.raid", "1", bson.M{"from_broadcaster_user_id": "7", "to_broadcaster_user_id": ""})] {
		t.Fatal("empty direction")
	}
}

func TestIncompletePagesAbortBeforeEffects(t *testing.T) {
	for _, last := range []string{`{"data":[],"pagination":{"cursor":"x+"}}`, `{"data":null}`, `{"error":"private"}`, `{"data":[{}]}`} {
		p, r, f := fixture()
		f.reply = func(q twitch.Request) (*twitch.Response, error) {
			if len(f.calls) == 1 {
				return reply(200, `{"data":[{"id":"a","type":"channel.cheer","condition":{"broadcaster_user_id":"7"}}],"pagination":{"cursor":"x+"}}`)
			}
			if q.RawQuery != "first=100&after=x%2B" {
				t.Fatal(q.RawQuery)
			}
			return reply(200, last)
		}
		if err := p.run(t.Context()); err == nil || len(r.upserts)+len(r.deletes)+len(r.sets) != 0 || len(f.calls) != 2 {
			t.Fatal(err, r, f.calls)
		}
	}
}

func TestCircuitStrictRatio(t *testing.T) {
	p, r, f := fixture()
	var rows []bson.M
	for i := range 20 {
		status := "enabled"
		if i < 5 {
			status = "disabled"
		}
		rows = append(rows, sample(catalog[0], fmt.Sprint(i), status, time.Now()))
	}
	if err := p.breaker(rows); err != nil {
		t.Fatal(err)
	}
	rows[5]["status"] = "disabled"
	raw, _ := json.Marshal(bson.M{"data": rows})
	f.reply = func(twitch.Request) (*twitch.Response, error) { return reply(200, string(raw)) }
	if err := p.run(t.Context()); err == nil || !strings.Contains(err.Error(), "6/20") || len(f.calls) != 1 || len(r.deletes) != 0 {
		t.Fatal(err, r)
	}
}

func TestUnsubscribeFailureAndScope(t *testing.T) {
	p, r, f := fixture()
	tmpl := catalog[0]
	bad := sample(tmpl, "bad", "disabled", time.Now())
	foreign := sample(tmpl, "foreign", "disabled", time.Now())
	foreign["condition"] = bson.M{"broadcaster_user_id": "7", "user_id": "999"}
	f.reply = func(q twitch.Request) (*twitch.Response, error) {
		if q.Method != "DELETE" || q.Query.Get("id") != "bad" {
			t.Fatal(q.Method, q.Query)
		}
		return reply(503, `{"error":"private"}`)
	}
	if err := p.indexRemote(t.Context(), []bson.M{bad, foreign}); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(t.Context(), "7", tmpl); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || len(r.deletes) != 0 || len(p.result.Errors) != 1 {
		t.Fatal(f.calls, r, p.result)
	}
}

func TestDeduplicateAndPreserve(t *testing.T) {
	p, r, f := fixture()
	now := time.Now()
	tmpl := catalog[3]
	old := sample(tmpl, "stale", "enabled", now)
	old["_id"] = bson.NewObjectID()
	old["enabled"] = false
	old["message"] = "明日🌕"
	r.rows = []bson.M{old}
	rows := []bson.M{sample(tmpl, "pending", "webhook_callback_verification_pending", now.Add(-time.Minute)), sample(tmpl, "new", "enabled", now), sample(tmpl, "chosen", "enabled", now.Add(-time.Hour))}
	f.reply = func(q twitch.Request) (*twitch.Response, error) {
		if q.Method != "DELETE" || q.Query.Get("id") == "chosen" {
			t.Fatal(q.Method, q.Query)
		}
		return reply(404, "")
	}
	if err := p.indexLocal(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	if err := p.indexRemote(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	if err := p.sync(t.Context(), "7", tmpl); err != nil {
		t.Fatal(err)
	}
	if len(r.upserts) != 1 || len(r.deletes) != 3 || len(r.sets) != 1 || p.result.RemoteSubscriptionsRemoved != 2 {
		t.Fatal(r, p.result)
	}
	row := r.upserts[0]
	if row["message"] != "明日🌕" || row["enabled"] != false || row["id"] != "chosen" || row["cost"] != int32(1) {
		t.Fatal(row)
	}
	if doc.Get(UpsertFields(row), "$setOnInsert", "enabled") != nil {
		t.Fatal("conflicting defaults")
	}
}

func TestUpsertFieldsPreservesExplicitDefaults(t *testing.T) {
	set := bson.M{"message": "星🌙", "enabled": false, "delay": int32(0), "remote_missing_since": nil}
	update := UpsertFields(set)
	defaults := update["$setOnInsert"].(bson.M)
	for k, v := range set {
		if got, ok := update["$set"].(bson.M)[k]; !ok || got != v {
			t.Fatalf("lost explicit %s", k)
		}
		if _, ok := defaults[k]; ok {
			t.Fatalf("conflicting insert default for %s", k)
		}
	}
	if defaults["minViewers"] != int32(2) || defaults["watchStreakEnabled"] != true ||
		doc.Get(UpsertFields(bson.M{}), "$setOnInsert", "enabled") != true {
		t.Fatal("missing or shared defaults")
	}
}

func TestMissingGraceRaidAndLock(t *testing.T) {
	p, r, f := fixture()
	tmpl := catalog[3]
	recent := sample(tmpl, "recent", "enabled", time.Now())
	ancient := sample(catalog[2], "ancient", "enabled", time.Now())
	ancient["remote_missing_since"] = bson.NewDateTimeFromTime(time.Now().Add(-13 * time.Hour))
	r.rows = []bson.M{recent, ancient}
	if err := p.indexLocal(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	for _, item := range []template{tmpl, catalog[5], catalog[6]} {
		if err := p.sync(t.Context(), "7", item); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.deletes) != 1 || r.deletes[0]["remote_missing_since"] != ancient["remote_missing_since"] || len(f.calls) != 0 {
		t.Fatal(r, f)
	}
	p.opts.ShouldContinue = func(context.Context) (bool, error) { return false, nil }
	if _, err := p.unsubscribe(t.Context(), "a"); err == nil || len(f.calls) != 0 {
		t.Fatal("lost lock allowed removal")
	}
}

func TestBitsMigrationAndWebhook(t *testing.T) {
	for _, fail := range []bool{false, true} {
		p, r, f := fixture()
		r.rows = []bson.M{{"id": "old", "type": "channel.cheer", "enabled": false, "message": "🎁🌿", "minViewers": int32(0)}}
		var methods []string
		f.reply = func(q twitch.Request) (*twitch.Response, error) {
			methods = append(methods, q.Method)
			if q.Method == "DELETE" {
				return reply(204, "")
			}
			if doc.String(q.JSON, "transport", "method") != "webhook" || doc.String(q.JSON, "transport", "callback") != callback || doc.String(q.JSON, "transport", "secret") != "test!" {
				t.Fatal("invalid transport")
			}
			if fail {
				return reply(403, `{"error":"private"}`)
			}
			return reply(202, `{"data":[{"id":"new","type":"channel.bits.use","version":"1","condition":{"broadcaster_user_id":"7"}}]}`)
		}
		if err := p.migrateChannel(t.Context(), "7", []string{"old"}); err != nil {
			t.Fatal(err)
		}
		if fail {
			if !slices.Equal(methods, []string{"POST"}) || len(r.deletes) != 0 || len(p.result.Errors) != 1 {
				t.Fatal(methods, p.result)
			}
		} else if !slices.Equal(methods, []string{"POST", "DELETE"}) || len(r.upserts) != 1 || r.upserts[0]["message"] != "🎁🌿" || r.upserts[0]["enabled"] != false {
			t.Fatal(methods, r)
		}
		merged := bitsConfig(bson.M{"message": "⭐", "minViewers": int32(2)}, r.rows)
		if merged["message"] != "⭐" || merged["minViewers"] != int32(0) {
			t.Fatal(merged)
		}
	}
}

type pacing struct {
	core.RealClock
	waits []time.Duration
}

func (c *pacing) Sleep(ctx context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	return ctx.Err()
}

func TestFullPassPacesCreatesAndReplaysWithoutWritesToTwitch(t *testing.T) {
	p, r, f := fixture()
	r.raids = true
	c := &pacing{}
	p.env.Clock = c
	p.opts.RequestDelay = 250 * time.Millisecond
	remote := []bson.M{}
	posts := 0
	f.reply = func(q twitch.Request) (*twitch.Response, error) {
		switch q.Method {
		case "":
			encoded, err := json.Marshal(bson.M{"data": remote})
			if err != nil {
				t.Fatal(err)
			}
			return reply(200, string(encoded))
		case "POST":
			if posts >= len(catalog) {
				t.Fatal("unexpected repeat webhook")
			}
			tmpl := catalog[posts]
			row := sample(tmpl, fmt.Sprint(posts), "enabled", time.Now())
			if rowKey(row) != rowKey(doc.Map(q.JSON)) {
				t.Fatal("provider order", posts)
			}
			remote = append(remote, row)
			posts++
			encoded, err := json.Marshal(bson.M{"data": []bson.M{row}})
			if err != nil {
				t.Fatal(err)
			}
			return reply(202, string(encoded))
		default:
			t.Fatal("unexpected provider deletion")
		}
		return nil, errors.New("unexpected method")
	}
	if err := p.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.result.SubscriptionsCreated != len(catalog) || len(c.waits) != len(catalog) || len(r.upserts) != len(catalog) {
		t.Fatal(p.result, c.waits)
	}
	for _, d := range c.waits {
		if d != 250*time.Millisecond {
			t.Fatal(d)
		}
	}
	r.rows = r.upserts
	r.upserts = nil
	if err := p.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.result.LocalSubscriptionsSynced != len(catalog) || p.result.SubscriptionsCreated != 0 || len(c.waits) != len(catalog) || len(r.deletes) != 0 {
		t.Fatal(p.result, c.waits, r.deletes)
	}
}

func TestStreamerCredentialsGateCreate(t *testing.T) {
	p, r, f := fixture()
	f.streamerErr = errors.New("missing credentials")
	problem, err := p.subscribe(t.Context(), "7", catalog[2], nil, true)
	if err != nil || problem == "" || len(f.calls) > 0 || len(r.upserts) > 0 {
		t.Fatal(problem, err)
	}
}
