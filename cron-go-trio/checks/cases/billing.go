package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() {
	lab.Register("ai-usage-receipts", billingReceipts)
	lab.Register("ai-usage-backfill", billingBackfill)
	lab.Register("free-credit-reset", billingReset)
	lab.Register("tts-usage", billingSpeech)
	lab.Register("credit-gifts", billingGifts)
}

const (
	billingMeter    = "5103e79b-fd74-4ba8-a287-f95574f9addf"
	billingCustomer = "11111111-1111-4111-8111-111111111111"
	billingReceiptQ = "cron:ai-usage-receipts:queue"
	billingDay      = 24 * time.Hour
)

type billingCase struct {
	ctx context.Context
	*lab.Suite
}

func billingHash(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

func billingUser(id bson.ObjectID, channel, customer, tier string, created time.Time) bson.M {
	return bson.M{"_id": id, "created_at": created, "name": "Café", "email": "lab@example.invalid", "plan_tier": tier, "polar_sh_customer_id": customer,
		"accounts": bson.A{bson.M{"type": "twitch", "id": channel, "name": "stream_" + channel}}}
}

func (b billingCase) count(collection string, filter bson.M, want int64) error {
	got, err := b.DB.Collection(collection).CountDocuments(b.ctx, filter)
	if err != nil {
		return err
	}
	if got != want {
		keys := make([]string, 0, len(filter))
		for key := range filter {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		return fmt.Errorf("%s matching fields %v: got %d rows, want %d", collection, keys, got, want)
	}
	return nil
}

// Match ordered index keys and options, independently of generated names.
func (b billingCase) index(collection, fields string, unique, expiry bool) error {
	cursor, err := b.DB.Collection(collection).Indexes().List(b.ctx)
	if err != nil {
		return err
	}
	defer cursor.Close(b.ctx)
	found := false
	for cursor.Next(b.ctx) {
		var idx struct {
			Key    bson.D `bson:"key"`
			Unique bool   `bson:"unique"`
			TTL    *int64 `bson:"expireAfterSeconds"`
		}
		if err := cursor.Decode(&idx); err != nil {
			return err
		}
		if collection == "creditgifts" && idx.TTL != nil {
			return errors.New("gift receipts must be permanent")
		}
		var names []string
		for _, p := range idx.Key {
			switch fmt.Sprint(p.Value) {
			case "1":
				names = append(names, p.Key)
			case "-1":
				names = append(names, "-"+p.Key)
			default:
				names = append(names, "?"+p.Key)
			}
		}
		if strings.Join(names, " ") == fields && idx.Unique == unique && ((expiry && idx.TTL != nil && *idx.TTL == 0) || (!expiry && idx.TTL == nil)) {
			found = true
		}
	}
	if err := cursor.Err(); err != nil {
		return err
	}
	if found {
		return nil
	}
	return fmt.Errorf("%s missing index (%s) unique=%t expiry=%t", collection, fields, unique, expiry)
}

func (b billingCase) absent(keys ...string) error {
	n, err := b.Redis.Exists(b.ctx, keys...).Result()
	if err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("%d unexpected keys among %v", n, keys)
	}
	return nil
}
func (b billingCase) value(key, want string) error {
	got, err := b.Redis.Get(b.ctx, key).Result()
	if err != nil || got != want {
		return fmt.Errorf("unexpected value for %s (read error %v)", key, err)
	}
	return nil
}
func (b billingCase) ttl(key string, want time.Duration) error {
	ttl, err := b.Redis.TTL(b.ctx, key).Result()
	if err != nil || ttl > want || ttl < want-15*time.Second {
		return fmt.Errorf("%s TTL %s, expected near %s (%v)", key, ttl, want, err)
	}
	return nil
}
func (b billingCase) list(key string, want ...string) error {
	vals, err := b.Redis.LRange(b.ctx, key, 0, -1).Result()
	if err != nil {
		return err
	}
	if !slices.Equal(vals, want) {
		return fmt.Errorf("%s unexpected contents or order (%d entries, want %d)", key, len(vals), len(want))
	}
	return nil
}
func (b billingCase) jsonList(key string, want ...map[string]any) error {
	vals, err := b.Redis.LRange(b.ctx, key, 0, -1).Result()
	if err != nil {
		return err
	}
	if len(vals) != len(want) {
		return fmt.Errorf("%s got %d entries, want %d", key, len(vals), len(want))
	}
	for i, raw := range vals {
		var obj map[string]any
		if json.Unmarshal([]byte(raw), &obj) != nil {
			return fmt.Errorf("%s[%d] invalid JSON", key, i)
		}
		if err := billingFields(obj, want[i]); err != nil {
			return fmt.Errorf("%s[%d]: %w", key, i, err)
		}
	}
	return nil
}

// Compare JSON types as well as values. Deliberately omit payloads from failures.
func billingFields(obj, want map[string]any) error {
	for k, v := range want {
		got, ok := obj[k]
		if !ok {
			return fmt.Errorf("missing %s", k)
		}
		if nested, ok := v.(map[string]any); ok {
			sub, _ := got.(map[string]any)
			if err := billingFields(sub, nested); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		} else if !reflect.DeepEqual(got, v) {
			return fmt.Errorf("unexpected JSON field %s", k)
		}
	}
	return nil
}

type billingClock struct {
	core.Clock
	at time.Time
}

func (c billingClock) Now() time.Time { return c.at }

type billingCall struct {
	route    string
	query    map[string]string
	status   int
	response any
	check    func(*http.Request) error
}

func billingGet(path string, query map[string]string, result any) billingCall {
	return billingCall{route: "GET " + path, query: query, response: result}
}

func billingIngest(customer, id string, metadata map[string]any, inserted, duplicates int) billingCall {
	return billingCall{route: "POST /v1/events/ingest", response: bson.M{"inserted": inserted, "duplicates": duplicates}, check: func(r *http.Request) error {
		var body struct {
			Events []map[string]any `json:"events"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Events) != 1 {
			return errors.New("expected exactly one Polar event")
		}
		event := body.Events[0]
		if err := billingFields(event, map[string]any{"name": "ai_usage", "customer_id": customer, "external_id": id, "metadata": metadata}); err != nil {
			return err
		}
		meta, _ := event["metadata"].(map[string]any)
		for _, key := range []string{"_cost", "_llm", "voice", "actor", "actorName", "receipt"} {
			if _, want := metadata[key]; !want {
				if _, present := meta[key]; present {
					return fmt.Errorf("unexpected Polar metadata %s", key)
				}
			}
		}
		return nil
	}}
}

// Each HTTP expectation is consumed once. Parallel product reads may arrive in either order.
func (b billingCase) inject(at time.Time, failed bool, calls ...billingCall) error {
	var mu sync.Mutex
	var problem error
	pending := slices.Clone(calls)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		bad := func(reason string) {
			if problem == nil {
				problem = errors.New(reason)
			}
			w.WriteHeader(400)
		}
		auth := "Bearer lab-polar"
		path := strings.TrimSuffix(r.URL.Path, "/")
		host := "api.polar.sh"
		if path == "/api/v1/generation" {
			host = "openrouter.ai"
			auth = "Bearer lab-router"
		}
		if path == "/helix/chat/messages" {
			host = "api.twitch.tv"
			auth = "Bearer lab-app"
		}
		if r.URL.Scheme != "https" || r.URL.Host != host || r.Header.Get("Authorization") != auth {
			bad("unexpected provider origin or authorization")
			return
		}
		q := r.URL.Query()
		mismatch := "unexpected provider method or path"
		for i, c := range pending {
			if c.route != r.Method+" "+path {
				continue
			}
			if len(q) != len(c.query) {
				mismatch = c.route + ": unexpected query parameter count"
				continue
			}
			matches := true
			for key, value := range c.query {
				mismatch = c.route + ": unexpected query parameter " + key
				if len(q[key]) != 1 {
					matches = false
					break
				}
				if key == "start_timestamp" || key == "end_timestamp" {
					t, err := time.Parse(time.RFC3339Nano, q.Get(key))
					if err != nil || t.UTC().Format(time.RFC3339Nano) != value {
						matches = false
						break
					}
				} else if q.Get(key) != value {
					matches = false
					break
				}
			}
			if !matches {
				continue
			}
			if c.check != nil {
				if err := c.check(r); err != nil {
					bad(c.route + ": " + err.Error())
					return
				}
			}
			pending = slices.Delete(pending, i, i+1)
			w.Header().Set("Content-Type", "application/json")
			if c.status != 0 {
				w.WriteHeader(c.status)
			}
			if err := json.NewEncoder(w).Encode(c.response); err != nil {
				problem = err
			}
			return
		}
		bad(mismatch)
	})
	vars := map[string]string{"CLIENT_ID": "lab-client", "POLARSH_OAT": "lab-polar", "OPENROUTER_API_KEY": "lab-router", "AI_USAGE_BACKFILL_REQUEST_DELAY_MS": "250", "AI_USAGE_BACKFILL_MAX_ATTEMPTS": "2", "FREE_CREDIT_RESET_BATCH_SIZE": "1"}
	err := b.Injected(b.ctx, vars, handler, func(e *core.Env) { e.Clock = billingClock{e.Clock, at} })
	mu.Lock()
	defer mu.Unlock()
	if problem != nil {
		return problem
	}
	if len(pending) > 0 {
		return fmt.Errorf("%d missing provider calls, first %s", len(pending), pending[0].route)
	}
	if failed {
		if err == nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return errors.New("expected failed once pass without timeout")
		}
		return nil
	}
	return err
}
