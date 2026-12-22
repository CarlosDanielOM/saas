package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() {
	lab.Register("activation-reminder", scheduledReminders)
	lab.Register("billing-emails", scheduledBillingEmails)
	lab.Register("temporary-roles", scheduledRoles)
	lab.Register("timer", scheduledTimers)
}

func scheduledCount(ctx context.Context, s *lab.Suite, collection string, filter bson.M, want int64) error {
	n, err := s.DB.Collection(collection).CountDocuments(ctx, filter)
	if err != nil {
		return err
	}
	if n != want {
		return fmt.Errorf("%s matched %d rows, want %d", collection, n, want)
	}
	return nil
}

func scheduledTTL(ctx context.Context, s *lab.Suite, key string, want time.Duration) error {
	ttl, err := s.Redis.PTTL(ctx, key).Result()
	if err != nil {
		return err
	}
	if ttl > want || ttl < want-30*time.Second {
		return fmt.Errorf("incorrect expiry on %s: %s", key, ttl)
	}
	return nil
}

func scheduledAbsent(ctx context.Context, s *lab.Suite, keys ...string) error {
	n, err := s.Redis.Exists(ctx, keys...).Result()
	if err != nil {
		return err
	}
	if n != 0 {
		return fmt.Errorf("expected absent keys %v, found %d", keys, n)
	}
	return nil
}

const scheduledChannel = "99008801"

func scheduledTwitchVars() map[string]string {
	return map[string]string{"CLIENT_ID": "fixture-client", "SECRET_KEY": "fixture-key-00000000000000000000"}
}

func scheduledAccount(ctx context.Context, s *lab.Suite, allowed bool) error {
	if err := s.Redis.Set(ctx, "app:twitch:token", "fixture-app", time.Hour).Err(); err != nil {
		return err
	}
	return s.Redis.HSet(ctx, "accounts:twitch:"+scheduledChannel+":data", map[string]any{
		"id": scheduledChannel, "name": "timerhost", "plan_tier": "premium", "access_token": "fixture-streamer",
		"expires_at": time.Now().Unix() + 3600, "actived": "true", "has_permissions": fmt.Sprint(allowed), "chat_enabled": "true",
	}).Err()
}

// All requests are intercepted in memory. Inspect the claim during I/O,
// since an absent lock after the pass alone would also pass without locking.
type scheduledHandler func(http.ResponseWriter, *http.Request) error

func scheduledPass(ctx context.Context, s *lab.Suite, vars map[string]string, want int, handle scheduledHandler) error {
	key := "worker:" + s.Name + ":lock"
	ttl := 900 * time.Second
	if s.Name == "activation-reminder" {
		ttl = time.Hour
	}
	var mu sync.Mutex
	var bad error
	var calls int
	provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls > want || handle == nil {
			bad = fmt.Errorf("unexpected provider request #%d", calls)
		}
		if bad == nil && r.URL.Path != "/helix/channel_points/custom_rewards" {
			if owner, err := s.Redis.Get(ctx, key).Result(); err != nil || owner == "" {
				bad = fmt.Errorf("missing worker claim")
			} else {
				bad = scheduledTTL(ctx, s, key, ttl)
			}
		}
		if bad == nil && s.Name != "activation-reminder" && (r.URL.Scheme != "https" || r.URL.Host != "api.twitch.tv" || r.Header.Get("Client-Id") != "fixture-client") {
			bad = fmt.Errorf("invalid Helix endpoint or client ID")
		}
		if bad == nil {
			bad = handle(w, r)
		}
		if bad != nil {
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	if err := s.Injected(ctx, vars, provider); err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if bad != nil {
		return bad
	}
	if calls != want {
		return fmt.Errorf("got %d provider calls, want %d", calls, want)
	}
	return scheduledAbsent(ctx, s, key)
}

func scheduledChat(r *http.Request) (string, error) {
	var body map[string]any
	if r.Method != "POST" || r.URL.Path != "/helix/chat/messages" || r.Header.Get("Authorization") != "Bearer fixture-app" ||
		json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 4 || body["sender_id"] != "698614112" || body["broadcaster_id"] != scheduledChannel || body["for_source_only"] != true {
		return "", fmt.Errorf("wrong Twitch chat request or identity")
	}
	message, ok := body["message"].(string)
	if !ok || message == "" {
		return "", fmt.Errorf("empty chat text")
	}
	return message, nil
}
