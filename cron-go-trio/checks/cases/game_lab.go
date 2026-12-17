package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Keep the first failure and stop launching passes after a bad precondition.
type gameLab struct {
	ctx context.Context
	*lab.Suite
	err error
}

func (g *gameLab) check(err error) {
	if g.err == nil {
		g.err = err
	}
}

func (g *gameLab) require(ok bool, message string) {
	if !ok {
		g.check(fmt.Errorf("%s", message))
	}
}

func (g *gameLab) insert(collection string, rows ...bson.M) {
	if g.err != nil {
		return
	}
	_, err := g.DB.Collection(collection).InsertMany(g.ctx, rows)
	g.check(err)
}

func (g *gameLab) patch(collection, id string, fields bson.M) {
	if g.err != nil {
		return
	}
	res, err := g.DB.Collection(collection).UpdateOne(g.ctx, bson.M{"_id": id}, bson.M{"$set": fields})
	g.check(err)
	g.require(err == nil && res.MatchedCount == 1, "missing fixture for update: "+collection+"/"+id)
}

func (g *gameLab) count(collection string, filter bson.M, want int64) {
	if g.err != nil {
		return
	}
	n, err := g.DB.Collection(collection).CountDocuments(g.ctx, filter)
	g.check(err)
	g.require(n == want, fmt.Sprintf("%s: expected %d matching documents, got %d", collection, want, n))
}

type gameAbsent struct{}
type gameTimestamp struct{ min, max float64 }

// Compare scalar and array BSON encodings. Null and a missing path are distinct.
// JS numbers outside the signed 32-bit range (including epoch ms) persist as doubles.
func (g *gameLab) expect(collection, id string, fields bson.M) {
	if g.err != nil {
		return
	}
	raw, err := g.DB.Collection(collection).FindOne(g.ctx, bson.M{"_id": id}).Raw()
	if err != nil {
		g.check(fmt.Errorf("%s/%s: %w", collection, id, err))
		return
	}
	for path, want := range fields {
		got := raw.Lookup(strings.Split(path, ".")...)
		var ok bool
		switch v := want.(type) {
		case gameAbsent:
			ok = got.Type == 0
		case gameTimestamp:
			ms, isDouble := got.DoubleOK()
			ok = isDouble && ms >= v.min && ms <= v.max && ms == float64(int64(ms))
		case nil:
			ok = got.Type == bson.TypeNull
		default:
			typ, data, e := bson.MarshalValue(want)
			g.check(e)
			ok = got.Type == typ && bytes.Equal(got.Value, data)
		}
		g.require(ok, fmt.Sprintf("%s/%s: unexpected value or BSON type at %s (got %v)", collection, id, path, got.Type))
	}
}

func (g *gameLab) index(collection string, ttl bool, keys ...string) {
	if g.err != nil {
		return
	}
	cursor, err := g.DB.Collection(collection).Indexes().List(g.ctx)
	if err != nil {
		g.check(err)
		return
	}
	var indexes []struct {
		Key                bson.D
		ExpireAfterSeconds *int64 `bson:"expireAfterSeconds"`
		Unique, Sparse     bool
		Partial            bson.D `bson:"partialFilterExpression"`
	}
	g.check(cursor.All(g.ctx, &indexes))
	var want bson.D
	for _, key := range keys {
		want = append(want, bson.E{Key: key, Value: int32(1)})
	}
	for _, idx := range indexes {
		if !reflect.DeepEqual(idx.Key, want) || idx.Unique || idx.Sparse || len(idx.Partial) > 0 {
			continue
		}
		if ttl && idx.ExpireAfterSeconds != nil && *idx.ExpireAfterSeconds == 0 || !ttl && idx.ExpireAfterSeconds == nil {
			return
		}
	}
	g.require(false, "missing or incorrect index: "+collection+" "+strings.Join(keys, ","))
}

func (g *gameLab) ttl(key string, want time.Duration) {
	if g.err != nil {
		return
	}
	ttl, err := g.Redis.PTTL(g.ctx, key).Result()
	g.check(err)
	g.require(ttl > want-10*time.Second && ttl <= want, "wrong TTL for "+key)
}

const gameBot = "698614112"

func (g *gameLab) account(id, plan string) {
	if g.err != nil {
		return
	}
	g.insert("users", bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": id, "name": "fixture" + id, "has_permissions": true, "actived": true, "up_to_date_permissions": true}}, "plan_tier": plan})
	key := "accounts:twitch:" + id + ":data"
	g.check(g.Redis.HSet(g.ctx, key, map[string]any{"id": id, "name": "fixture" + id, "has_permissions": "true", "userPlan": plan, "plan_tier": plan, "access_token": "fake-" + id, "expires_at": time.Now().Unix() + 3600}).Err())
	g.check(g.Redis.Expire(g.ctx, key, time.Hour).Err())
	g.check(g.Redis.Set(g.ctx, "app:twitch:token", "fake-app", time.Hour).Err())
}

func (g *gameLab) once() {
	if g.err == nil {
		g.check(g.Once(g.ctx))
	}
}

type gameClock struct {
	core.Clock
	at time.Time
}

func (c gameClock) Now() time.Time { return c.at }

type gameCall struct {
	method, path, query, token string
	body                       any
	status                     int
	response                   any
	during                     func()
}

func gameChat(channel, text string, during func()) gameCall {
	return gameCall{method: "POST", path: "chat/messages", token: "app", body: map[string]any{"broadcaster_id": channel, "sender_id": gameBot, "for_source_only": true, "message": text}, status: 200, response: bson.M{"data": bson.A{bson.M{"message_id": "fixture", "is_sent": true}}}, during: during}
}

// Inspect durable claims from inside the transport, while the effect is in flight.
func (g *gameLab) pass(ms float64, calls ...gameCall) {
	if g.err != nil {
		return
	}
	var mu sync.Mutex
	n := 0
	var handler http.Handler
	if len(calls) > 0 {
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if n >= len(calls) {
				g.require(false, "unexpected extra provider request")
				w.WriteHeader(500)
				return
			}
			call := calls[n]
			n++
			query, err := url.ParseQuery(call.query)
			g.check(err)
			label := fmt.Sprintf("call %d to %s", n, call.path)
			g.require(r.URL.Scheme == "https" && r.URL.Host == "api.twitch.tv" && r.URL.Path == "/helix/"+call.path && r.Method == call.method && reflect.DeepEqual(r.URL.Query(), query), label+": unexpected route")
			g.require(r.Header.Get("Authorization") == "Bearer fake-"+call.token && r.Header.Get("Client-Id") == "lab-client", label+": incorrect token owner or client")
			if call.body != nil {
				var got any
				g.require(json.NewDecoder(r.Body).Decode(&got) == nil && reflect.DeepEqual(got, call.body), label+": incorrect JSON body")
			}
			if call.during != nil {
				call.during()
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(call.status)
			if call.response != nil {
				g.check(json.NewEncoder(w).Encode(call.response))
			}
		})
	}
	err := g.Injected(g.ctx, map[string]string{"CLIENT_ID": "lab-client"}, handler, func(e *core.Env) { e.Clock = gameClock{e.Clock, time.UnixMilli(int64(ms)).UTC()} })
	mu.Lock()
	defer mu.Unlock()
	g.check(err)
	g.require(n == len(calls), fmt.Sprintf("expected %d provider calls, got %d", len(calls), n))
}
