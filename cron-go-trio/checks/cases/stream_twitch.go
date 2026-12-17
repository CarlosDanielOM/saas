package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"time"

	"dimacron/checks/lab"
)

type streamRequest struct {
	method, path string
	body         map[string]any
	status       int
	response     any
}

func streamTwitch(ctx context.Context, s *lab.Suite, vars map[string]string, now time.Time, requests ...streamRequest) error {
	key, ttl := "worker:stream-analytics:lock", 900*time.Second
	if s.Name == "eventsub-reconciliation" {
		key, ttl = "worker:eventsub-reconciliation:lock", 3*time.Hour
	}
	var mu sync.Mutex
	var problem error
	calls := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		if calls > len(requests) {
			problem = errors.New("unexpected additional Twitch request")
			w.WriteHeader(503)
			return
		}
		want := requests[calls-1]
		var body map[string]any
		if r.Method == "POST" {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				problem = errors.New("invalid Twitch POST body")
				w.WriteHeader(400)
				return
			}
		}
		if r.Method != want.method || r.URL.String() != "https://api.twitch.tv/helix/"+want.path ||
			r.Header.Get("Authorization") != "Bearer fixture-app" || r.Header.Get("Client-Id") != "fixture-client" ||
			r.Header.Get("Content-Type") != "application/json" || !reflect.DeepEqual(body, want.body) {
			problem = fmt.Errorf("wrong Helix request, body or app credentials at call %d", calls)
			w.WriteHeader(400)
			return
		}
		if err := streamTTL(ctx, s, key, ttl); err != nil {
			problem = err
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(want.status)
		if want.response != nil {
			if err := json.NewEncoder(w).Encode(want.response); err != nil {
				problem = err
			}
		}
	})
	if err := s.Injected(ctx, vars, handler, streamAt(now)); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if problem != nil {
		return problem
	}
	if calls != len(requests) {
		return fmt.Errorf("Helix request count %d, want %d", calls, len(requests))
	}
	if n, err := s.Redis.Exists(ctx, key).Result(); err != nil || n != 0 {
		return errors.New("worker must release the Valkey lock on every pass")
	}
	return nil
}
