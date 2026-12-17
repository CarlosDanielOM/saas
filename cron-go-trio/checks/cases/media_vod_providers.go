package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type mediaClipProviders struct {
	mu      sync.Mutex
	suite   *lab.Suite
	calls   int
	invalid bool
	digests [2][32]byte
}

func (f *mediaClipProviders) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fail := func() { f.invalid = true; w.WriteHeader(400) }
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil || r.Method != "POST" {
		fail()
		return
	}
	ctx := r.Context()
	active := bson.M{"jobID": "lab-vod", "status": "processing", "leaseUntil": bson.M{"$gt": time.Now()},
		"token": bson.M{"$type": "string", "$ne": ""}, "owner": bson.M{"$type": "string", "$ne": ""}}
	if mediaCount(ctx, f.suite, mediaIntents, active, 1) != nil {
		fail()
		return
	}
	if n, err := f.suite.Redis.LLen(ctx, mediaProcessing).Result(); err != nil || n != 1 {
		fail()
		return
	}
	if err := mediaTTL(ctx, f.suite, mediaClipLock, 30*time.Minute); err != nil {
		fail()
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch f.calls {
	case 0, 1:
		if r.URL.Hostname() != "openrouter.ai" || r.URL.Path != "/api/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer ai-lab" || !mediaClipRequest(body, f.calls == 0) {
			fail()
			return
		}
		f.digests[f.calls] = sha256.Sum256(body)
		provider, content := "alibaba", `{"moments":[{"decision":"reject"},{"decision":"keep","start":0,"payoff":4,"end":6,"score":93,"title":"¡Qué salto! 猫"}]}`
		if f.calls == 1 {
			provider, content = "meta", `{"decision":"reject","reason":"Sin reacción 😴"}`
		}
		fmt.Fprintf(w, `{"provider":%q,"choices":[{"finish_reason":"stop","message":{"content":%q}}]}`, provider, content)
	case 2, 3:
		if r.URL.Hostname() != "api.polar.sh" || strings.TrimSuffix(r.URL.Path, "/") != "/v1/events/ingest" ||
			r.Header.Get("Authorization") != "Bearer billing-lab" || !mediaIngest(body) {
			fail()
			return
		}
		if mediaCount(ctx, f.suite, mediaClips, bson.M{"queueJobID": "lab-vod", "status": "completed", "analysisCompletedAt": bson.M{"$type": "date"}}, 1) != nil {
			fail()
			return
		}
		// An HTTP success with no inserted or duplicate entry is still a failure.
		if f.calls == 2 {
			fmt.Fprint(w, `{"inserted":0,"duplicates":0}`)
		} else {
			fmt.Fprint(w, `{"inserted":0,"duplicates":1}`)
		}
	default:
		fail()
		return
	}
	f.calls++
}

func mediaClipRequest(raw []byte, audio bool) bool {
	var body struct {
		Model, User string
		Max         int `json:"max_tokens"`
		Provider    struct {
			Only       []string
			Collection string `json:"data_collection"`
			Fallback   *bool  `json:"allow_fallbacks"`
		}
		Messages []struct {
			Role    string
			Content []struct {
				Type, Text string
				Audio      struct{ Format, Data string } `json:"input_audio"`
				Video      struct{ URL string }          `json:"video_url"`
			}
		}
	}
	if json.Unmarshal(raw, &body) != nil || body.User != "7921" || body.Max != 4500 ||
		body.Provider.Collection != "deny" || body.Provider.Fallback == nil || *body.Provider.Fallback || len(body.Provider.Only) != 1 ||
		len(body.Messages) != 1 || body.Messages[0].Role != "user" || len(body.Messages[0].Content) != 2 {
		return false
	}
	parts := body.Messages[0].Content
	if parts[0].Type != "text" || !strings.Contains(parts[0].Text, "Spanish") {
		return false
	}
	if audio {
		data, err := base64.StdEncoding.DecodeString(parts[1].Audio.Data)
		return err == nil && len(data) > 1000 && body.Model == "qwen/qwen3.8-omni-flash" && body.Provider.Only[0] == "alibaba" &&
			parts[1].Type == "input_audio" && parts[1].Audio.Format == "mp3"
	}
	payload, ok := strings.CutPrefix(parts[1].Video.URL, "data:video/mp4;base64,")
	data, err := base64.StdEncoding.DecodeString(payload)
	return ok && err == nil && len(data) > 1000 && string(data[4:8]) == "ftyp" && body.Model == "meta/muse-ember-1.1" &&
		body.Provider.Only[0] == "meta" && parts[1].Type == "video_url" && strings.Contains(parts[0].Text, "¡Qué salto! 猫")
}

func mediaIngest(raw []byte) bool {
	var batch struct {
		Events []struct {
			Name     string
			Customer string `json:"customer_id"`
			External string `json:"external_id"`
			Metadata map[string]any
		}
	}
	if json.Unmarshal(raw, &batch) != nil || len(batch.Events) != 1 {
		return false
	}
	e := batch.Events[0]
	m := e.Metadata
	_, providerCost := m["_cost"]
	return e.Name == "ai_usage" && e.Customer == "customer-lab" && e.External == mediaCharge && !providerCost &&
		m["credits"] == float64(2800) && m["cost"] == 0.028 && m["currency"] == "usd" && m["reason"] == "vod_clip_recommendation" &&
		m["channel_id"] == "7921" && m["entry_id"] == mediaCharge && m["operation"] == "analyze_vod" && m["category"] == "clip_recommendation"
}

func mediaClipCheckpoints(ctx context.Context, s *lab.Suite, f *mediaClipProviders) error {
	var row struct {
		ID bson.ObjectID `bson:"_id"`
	}
	if err := s.DB.Collection(mediaClips).FindOne(ctx, bson.M{"queueJobID": "lab-vod"}).Decode(&row); err != nil {
		return err
	}
	for i, digest := range f.digests {
		key := fmt.Sprintf("clip-recommendations:v1:%s:%x", row.ID.Hex(), digest)
		if err := mediaTTL(ctx, s, key, 24*time.Hour); err != nil {
			return err
		}
		raw, err := s.Redis.Get(ctx, key).Result()
		if err != nil {
			return err
		}
		if i == 0 {
			var result []struct {
				Reason     string
				Confidence float64
			}
			if json.Unmarshal([]byte(raw), &result) != nil || len(result) != 1 || result[0].Reason != "¡Qué salto! 猫" || result[0].Confidence != 0.93 {
				return fmt.Errorf("incorrect audio checkpoint")
			}
		} else {
			var result struct {
				Approved bool
				Why      string
			}
			if json.Unmarshal([]byte(raw), &result) != nil || result.Approved || result.Why != "Sin reacción 😴" {
				return fmt.Errorf("incorrect video checkpoint")
			}
		}
	}
	return nil
}
