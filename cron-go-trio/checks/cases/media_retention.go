package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("chat-log-retention", mediaRetention) }

const mediaCompleted = "worker:chat-log-retention:last-completed"
const mediaAttempts = "worker:chat-log-retention:attempts:"
const mediaChatPath = "/collections/twitch_chat_logs/"

type mediaRetentionFake struct {
	mu             sync.Mutex
	calls          []string
	invalid        bool
	at             time.Time
	owner, channel string
	days           int
}

func (f *mediaRetentionFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	reject := func() { f.invalid = true; w.WriteHeader(400) }
	path := r.URL.Path
	if strings.TrimSuffix(path, "/") == "/v1/subscriptions" {
		q := r.URL.Query()
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer fixture" || q.Get("limit") != "100" {
			reject()
			return
		}
		if q.Get("external_customer_id") == f.owner && f.owner != "" && q.Get("customer_id") == "" && q.Get("page") == "1" {
			f.calls = append(f.calls, "external")
			fmt.Fprint(w, `{"items":[],"pagination":{"max_page":1}}`)
			return
		}
		if q.Get("customer_id") != "linked" || q.Get("external_customer_id") != "" {
			reject()
			return
		}
		f.calls = append(f.calls, "page"+q.Get("page"))
		switch q.Get("page") {
		case "1":
			fmt.Fprint(w, `{"items":[{"id":"ended","status":"canceled","ended_at":"2020-01-01T00:00:00Z","product_id":"1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"}],"pagination":{"max_page":2}}`)
		case "2":
			switch f.days {
			case 0:
				w.WriteHeader(429)
				fmt.Fprint(w, `{"error":"limited"}`)
			case 45:
				fmt.Fprint(w, `{"items":[{"id":"live","status":"active","product_id":"55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"}],"pagination":{"max_page":2}}`)
			case 120:
				fmt.Fprint(w, `{"items":[{"id":"due","status":"past_due","ended_at":null,"product_id":"1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"}],"pagination":{"max_page":2}}`)
			default:
				reject()
			}
		default:
			reject()
		}
		return
	}
	if r.Header.Get("api-key") != "lab" {
		reject()
		return
	}
	if path == "/collections" && r.Method == "GET" {
		fmt.Fprint(w, `{"result":{"collections":[]},"status":"ok","time":0}`)
		return
	}
	var body map[string]any
	if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&body) != nil {
		reject()
		return
	}
	switch path {
	case mediaChatPath + "facet":
		if body["key"] != "channel_id" || body["exact"] != true || body["limit"] != float64(10000) {
			reject()
			return
		}
		f.calls = append(f.calls, "facet")
		if f.channel == "" {
			fmt.Fprint(w, `{"result":{"hits":[]},"status":"ok","time":0}`)
			return
		}
		fmt.Fprintf(w, `{"result":{"hits":[{"value":" bad","count":1},{"value":%q,"count":3},{"value":%q,"count":3}]},"status":"ok","time":0}`, f.channel, f.channel)
	case mediaChatPath + "points/count", mediaChatPath + "points/delete":
		want := map[string]any{"must": []any{
			map[string]any{"key": "channel_id", "match": map[string]any{"value": f.channel}},
			map[string]any{"key": "timestamp", "range": map[string]any{"lt": float64(f.at.Unix() - int64(f.days)*86400)}},
		}}
		if !reflect.DeepEqual(body["filter"], want) || len(body) > 2 {
			reject()
			return
		}
		if strings.HasSuffix(path, "count") {
			if body["exact"] != true {
				reject()
				return
			}
			f.calls = append(f.calls, "count")
			count := 1
			if f.days == 15 {
				count = 0
			}
			fmt.Fprintf(w, `{"result":{"count":%d},"status":"ok","time":0}`, count)
		} else {
			if r.URL.Query().Get("wait") != "true" || len(body) != 1 {
				reject()
				return
			}
			f.calls = append(f.calls, "delete")
			fmt.Fprint(w, `{"result":{"operation_id":1,"status":"completed"},"status":"ok","time":0}`)
		}
	default:
		reject()
	}
}

func (f *mediaRetentionFake) expect(want ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.invalid || !slices.Equal(f.calls, want) {
		return fmt.Errorf("incorrect retention requests, expected %v", want)
	}
	f.calls = nil
	return nil
}

func mediaRetention(ctx context.Context, s *lab.Suite) error {
	empty := &mediaRetentionFake{}
	server := s.Server(empty)
	endpoint, err := url.Parse(server.URL)
	if err != nil {
		return err
	}
	vars := map[string]string{"QDRANT_HOST": "127.0.0.1", "QDRANT_PORT": endpoint.Port(), "QDRANT_API_KEY": "lab", "POLARSH_OAT": "fixture"}
	if err := s.Once(ctx, vars); err != nil {
		return err
	}
	if err := empty.expect("facet"); err != nil {
		return err
	}
	if err := mediaTTL(ctx, s, mediaCompleted, 8*24*time.Hour); err != nil {
		return err
	}
	if err := s.Reset(ctx); err != nil {
		return err
	}
	id := bson.NewObjectID()
	_, err = s.DB.Collection("users").InsertOne(ctx, bson.M{"_id": id, "accounts": bson.A{bson.M{"type": "twitch", "id": "猫42"}},
		"plan_tier": "pro", "polar_plan_event_key": "stale", "polar_sh_customer_id": "linked"})
	if err != nil {
		return err
	}
	start := time.Date(2027, 4, 1, 1, 2, 3, 789000000, time.UTC)
	for i, days := range []int{0, 45, 120, 15} {
		at := start.AddDate(0, 0, max(0, i-1))
		day := at.Format(time.DateOnly)
		fixture := &mediaRetentionFake{owner: id.Hex(), channel: "猫42", at: at, days: days}
		if days == 15 {
			fixture.channel = "unknown"
		}
		err := s.Injected(ctx, vars, fixture, mediaAt(at))
		if days == 0 {
			if !errors.Is(err, core.ErrPassFailed) {
				return fmt.Errorf("unresolved tier must fail once")
			}
			if n, e := s.Redis.Exists(ctx, mediaCompleted).Result(); e != nil || n != 0 {
				return fmt.Errorf("recorded completion after rate limit")
			}
		} else if err != nil {
			return err
		}
		want := []string{"facet", "external", "page1", "page2"}
		if days == 15 {
			want = []string{"facet", "count"}
		} else if days > 0 {
			want = append(want, "count", "delete")
		}
		if err := fixture.expect(want...); err != nil {
			return err
		}
		attempts := 1
		if days == 45 {
			attempts = 2
		}
		if n, err := s.Redis.Get(ctx, mediaAttempts+day).Result(); err != nil || n != strconv.Itoa(attempts) {
			return fmt.Errorf("wrong retention attempt counter")
		}
		if err := mediaTTL(ctx, s, mediaAttempts+day, 48*time.Hour); err != nil {
			return err
		}
		if days == 0 {
			continue
		}
		if got, err := s.Redis.Get(ctx, mediaCompleted).Result(); err != nil || got != day {
			return fmt.Errorf("missing UTC completion marker")
		}
		if err := s.Injected(ctx, vars, fixture, mediaAt(at)); err != nil {
			return err
		}
		if err := fixture.expect(); err != nil {
			return err
		}
	}
	capDay := start.AddDate(0, 0, 3)
	if err := s.Redis.Set(ctx, mediaAttempts+capDay.Format(time.DateOnly), "3", 48*time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, empty, mediaAt(capDay)); err != nil {
		return err
	}
	return empty.expect()
}
