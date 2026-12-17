package ledger

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeAPI struct {
	fetch   func(twitch.Request) (*twitch.Response, error)
	authErr error
}

func (a fakeAPI) Account(context.Context, string) (*twitch.Account, error) {
	return &twitch.Account{Name: " \ufeff猫🎮 "}, nil
}

func (a fakeAPI) StreamerCredential(context.Context, string, twitch.Secret) (twitch.Credential, error) {
	return twitch.Credential{}, a.authErr
}

func (a fakeAPI) HelixStreamer(_ context.Context, _ string, r twitch.Request) (*twitch.Response, error) {
	return a.fetch(r)
}

type graph struct {
	mu       sync.Mutex
	records  []bson.M
	maxBatch int
}

func matches(row, filter bson.M) bool {
	for key, want := range filter {
		if sub, ok := want.(bson.M); ok {
			if !slices.Contains(sub["$in"].([]string), doc.String(row, key)) {
				return false
			}
		} else if row[key] != want {
			return false
		}
	}
	return true
}

func (g *graph) rows(_ context.Context, filter, projection bson.M, visit func(bson.M) error) error {
	g.mu.Lock()
	var selected []bson.M
	for _, row := range g.records {
		if matches(row, filter) {
			selected = append(selected, maps.Clone(row))
		}
	}
	g.mu.Unlock()
	for _, row := range selected {
		if err := visit(row); err != nil {
			return err
		}
	}
	return nil
}

func (g *graph) bulk(_ context.Context, ops []change) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.maxBatch = max(g.maxBatch, len(ops))
	for _, op := range ops {
		var row bson.M
		for _, item := range g.records {
			if matches(item, op.filter) {
				row = item
				break
			}
		}
		if row == nil && op.upsert {
			row = maps.Clone(op.filter)
			row["_id"] = len(g.records) + 1
			maps.Copy(row, doc.Map(op.update, "$setOnInsert"))
			g.records = append(g.records, row)
		}
		if row != nil {
			maps.Copy(row, doc.Map(op.update, "$set"))
		}
	}
	return nil
}

func (g *graph) many(_ context.Context, filter, update bson.M) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, row := range g.records {
		if matches(row, filter) {
			maps.Copy(row, doc.Map(update, "$set"))
		}
	}
	return nil
}

func edge(from, to string, id int) bson.M {
	return bson.M{"_id": id, "platform": "twitch", "status": "active", "follower_id": from, "followed_id": to, "mutual": true}
}

func response(status int, body string) (*twitch.Response, error) {
	return &twitch.Response{Status: status, Body: []byte(body)}, nil
}

func TestSyncPagesMutualEndsAndReplay(t *testing.T) {
	db := &graph{records: []bson.M{edge("old", "1", 1), edge("1", "old", 2)}}
	api := fakeAPI{fetch: func(r twitch.Request) (*twitch.Response, error) {
		if r.Query.Get("first") != "100" || r.Worker != "follow_ledger" {
			t.Error(r)
		}
		switch r.Path {
		case "channels/followers":
			if r.Query.Get("broadcaster_id") != "1" {
				t.Error(r)
			}
			switch r.Query.Get("after") {
			case "":
				return response(200, `{"data":[{"user_id":"2","user_login":" 友 ","user_name":" A🎙️ ","followed_at":"2020-03-04T22:04:05.123Z"},{"user_id":" 3 "},{"user_id":" "}],"total":3,"pagination":{"cursor":"続+/"}}`)
			case "続+/":
				return response(200, `{"data":[{"user_id":"4"}],"total":2}`)
			}
		case "channels/followed":
			if r.Query.Get("user_id") != "1" {
				t.Error(r)
			}
			return response(200, `{"data":[{"broadcaster_id":"2","broadcaster_login":"ß"}],"total":1}`)
		}
		return nil, errors.New("bad request")
	}}
	c := Client{db: db, api: api, clock: core.RealClock{}, batch: 1}
	for _, ends := range []int{2, 0} {
		got := c.Sync(t.Context(), " 1 ")
		if got.Error || got.Stats != (Stats{TotalFromAPI: 4, Requests: 3, Pages: 3, ActiveUpserts: 4, EndedCount: ends}) {
			t.Fatal(got)
		}
		if len(db.records) != 6 || db.maxBatch != 1 {
			t.Fatal(db.records, db.maxBatch)
		}
		for i, row := range db.records {
			if i < 2 {
				if row["status"] != "ended" || row["mutual"] != false || row["ended_reason"] != direction(i).reason() || doc.Time(row, "ended_at").IsZero() {
					t.Fatal(row)
				}
				continue
			}
			if row["__v"] != int32(0) || doc.Time(row, "created_at").IsZero() || row["ended_at"] != nil || row["status"] != "active" {
				t.Fatal(row)
			}
			if row["mutual"] != (row["follower_id"] == "2" || row["followed_id"] == "2") {
				t.Fatal(row)
			}
			if row["follower_id"] == "2" && (row["follower_login"] != "友" || row["follower_name"] != "A🎙️" || row["followed_name"] != "猫🎮" || doc.ISOTime(doc.Time(row, "followed_at")) != "2020-03-04T22:04:05.123Z") {
				t.Fatal(row)
			}
		}
	}
}

func TestIncompletePagesNeverEndUnseenFollows(t *testing.T) {
	for _, failure := range []string{"rate", "transport", "repeat", "badjson"} {
		t.Run(failure, func(t *testing.T) {
			db := &graph{records: []bson.M{edge("unseen", "1", 1), edge("1", "unseen", 2)}}
			c := Client{db: db, clock: core.RealClock{}, batch: 10, api: fakeAPI{fetch: func(r twitch.Request) (*twitch.Response, error) {
				if r.Path == "channels/followed" {
					return response(200, `{"data":[]}`)
				}
				if r.Query.Get("after") == "" || failure == "repeat" {
					return response(200, `{"data":[],"pagination":{"cursor":"again"}}`)
				}
				if failure == "transport" {
					return nil, errors.New("offline")
				}
				if failure == "badjson" {
					return response(200, "{")
				}
				return response(429, `{"error":"Too Many Requests","message":"wait"}`)
			}}}
			got := c.Sync(t.Context(), "1")
			if !got.Error || got.Requests != 3 || got.EndedCount != 1 || db.records[0]["status"] != "active" || db.records[0]["mutual"] != false || db.records[1]["status"] != "ended" {
				t.Fatal(got, db.records)
			}
			if failure == "rate" && got.Message != "wait" {
				t.Fatal(got)
			}
		})
	}
	c := Client{api: fakeAPI{authErr: errors.New("no credential")}}
	if result := c.Sync(t.Context(), "1"); !result.Error || result.Message != "no credential" || result.Requests != 0 {
		t.Fatal(result)
	}
}

type testClock struct {
	core.RealClock
	now   time.Time
	waits []time.Duration
}

func (c *testClock) Now() time.Time { return c.now }

func (c *testClock) Sleep(_ context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	c.now = c.now.Add(d)
	return nil
}

func TestIndependentLimitsAndEligibility(t *testing.T) {
	clock := &testClock{now: time.Unix(2000, 0)}
	limits := [2]limiter{{interval: time.Second}, {interval: time.Second}}
	for _, i := range []int{0, 1, 0, 1, 1} {
		if err := limits[i].wait(t.Context(), clock); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(clock.waits, []time.Duration{time.Second, time.Second}) {
		t.Fatal(clock.waits)
	}
	a := bson.M{"id": " 42 ", "type": "twitch", "actived": true, "has_permissions": true, "refresh_token": bson.M{"content": "test"}}
	if eligible(a) != "42" {
		t.Fatal("valid account excluded")
	}
	for key := range a {
		bad := maps.Clone(a)
		delete(bad, key)
		if eligible(bad) != "" {
			t.Fatal("accepted without", key)
		}
	}
}
