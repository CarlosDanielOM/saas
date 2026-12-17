package clips

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeClock struct {
	core.RealClock
	waits []time.Duration
}

func (*fakeClock) Now() time.Time { return time.Unix(1800000000, 0).UTC() }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.waits = append(c.waits, d)
	return ctx.Err()
}

type transport func(*http.Request) (*http.Response, error)

func (fn transport) Do(r *http.Request) (*http.Response, error) { return fn(r) }
func response(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}
func completion(provider, content string) *http.Response {
	encoded, _ := json.Marshal(content)
	return response(200, fmt.Sprintf(`{"provider":%q,"choices":[{"finish_reason":"stop","message":{"content":%s}}]}`, provider, encoded))
}

type savedResults struct {
	key, value string
	ttl        time.Duration
}

func (s *savedResults) load(_ context.Context, key string) (string, error) {
	if key == s.key {
		return s.value, nil
	}
	return "", nil
}
func (s *savedResults) save(_ context.Context, key, value string, ttl time.Duration) error {
	s.key, s.value, s.ttl = key, value, ttl
	return nil
}
func active(ctx context.Context) error { return ctx.Err() }

func TestAudioCheckpointRetryAndUTF8(t *testing.T) {
	c := &fakeClock{}
	cache := &savedResults{}
	env := &core.Env{Clock: c, Vars: core.MapVars{"OPENROUTER_API_KEY": "fixture"}}
	f := &flow{Service: &Service{env: env, cache: cache}, active: active, channel: "á", rec: bson.M{"_id": bson.NewObjectID()}}
	w := audioWindow(300, 800)
	body, err := requestBody(audio, f.channel, "¿Qué? 🎯 <&>", []byte("abc"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"model":"qwen/qwen3.8-omni-flash","reasoning":{"enabled":false},"user":"á","provider":{"only":["alibaba"],"data_collection":"deny","allow_fallbacks":false},"messages":[{"role":"user","content":[{"type":"text","text":"¿Qué? 🎯 <&>"},{"type":"input_audio","input_audio":{"data":"YWJj","format":"mp3"}}]}],"response_format":{"type":"json_object"},"max_tokens":4500}`
	if string(body) != want {
		t.Fatalf("request changed: %s", body)
	}
	calls := 0
	title := strings.Repeat("🎯", 499) + "é界"
	env.HTTP = transport(func(req *http.Request) (*http.Response, error) {
		sent, _ := io.ReadAll(req.Body)
		if string(sent) != want || req.Header.Get("Authorization") != "Bearer fixture" || req.URL.Host != "openrouter.ai" {
			t.Fatal("request changed on retry")
		}
		calls++
		if calls == 1 {
			return response(429, "private"), nil
		}
		return completion("Alibaba", "```json\n"+`{"moments":[{"decision":"keep","payoff":14.9},{"decision":"near_miss"},{"decision":"keep","start":10,"payoff":15,"end":20,"title":"`+title+`","score":93},{"decision":"keep","payoff":315}]}`+"\n```"), nil
	})
	parse := func(v any) ([]candidate, error) { return parseAudio(v, w) }
	for range 2 {
		result, err := checkpoint(t.Context(), f, audio, body, parse)
		if err != nil || len(result) != 1 || !utf8.ValidString(result[0].Reason) || result[0].Reason != strings.TrimSuffix(title, "界") || result[0].Confidence != .93 {
			t.Fatalf("unexpected result %+v %v", result, err)
		}
	}
	key := fmt.Sprintf("clip-recommendations:v1:%s:%x", f.id(), sha256.Sum256(body))
	if cache.key != key || cache.ttl != 24*time.Hour || calls != 2 || !slices.Equal(c.waits, []time.Duration{30 * time.Second}) {
		t.Fatalf("checkpoint or budget mismatch %+v, %d", cache, calls)
	}
}
func TestProviderFailureBudgetAndLease(t *testing.T) {
	for _, test := range []struct {
		name      string
		status    int
		provider  string
		lose      bool
		calls     int
		permanent bool
	}{
		{"http", 413, "", false, 1, true}, {"wrong route", 200, "Alibaba", false, 1, true}, {"lease", 503, "", true, 1, false}, {"bad cut", 200, "Meta", false, 2, false}, {"gateway", 502, "", false, 2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := &fakeClock{}
			cache := &savedResults{}
			calls := 0
			env := &core.Env{Clock: c, Vars: core.MapVars{}, HTTP: transport(func(*http.Request) (*http.Response, error) {
				calls++
				if test.status != 200 {
					return response(test.status, "private"), nil
				}
				return completion(test.provider, `{"decision":"keep","start":1,"end":9,"payoff":8.5,"reason":"private"}`), nil
			})}
			f := &flow{Service: &Service{env: env, cache: cache}, active: func(context.Context) error {
				if test.lose && calls > 0 {
					return errors.New("lease lost")
				}
				return nil
			}}
			_, err := checkpoint(t.Context(), f, video, []byte("fixture"), func(v any) (verdict, error) { return parseVideo(v, 10, candidate{}) })
			_, fatal := err.(permanent)
			if err == nil || strings.Contains(err.Error(), "private") || calls != test.calls || fatal != test.permanent || cache.key != "" {
				t.Fatalf("err %v, calls %d, cache %s", err, calls, cache.key)
			}
			if test.lose && err.Error() != "lease lost" {
				t.Fatal(err)
			}
		})
	}
}

func TestWindowOwnershipAndReview(t *testing.T) {
	w := audioWindow(300, 600.5)
	if w != (window{285, 315.5, 15, 315}) {
		t.Fatal(w)
	}
	a := candidate{8, 14.5, 18, "¡Mirá! 🦊", .9}
	b := a.shift(7)
	b.Confidence = .95
	if got := shortlist([]candidate{a, b, a.shift(40)}, 1000); !slices.Equal(got, []candidate{b, a.shift(40)}) {
		t.Fatal(got)
	}
	if !strings.Contains(audioPrompt("es", w), "[15,315)") || !strings.Contains(videoPrompt("es", 30, a), `{"idea":"¡Mirá! 🦊","inicio":8,"remate":14.5,"fin":18}`) {
		t.Fatal("local prompt")
	}
	data, _ := doc.Parse([]byte(`{"decision":"keep","start":10,"payoff":25,"end":30,"reason":"El salto"}`))
	v, err := parseVideo(data, 29.4, a)
	if err != nil || v.End != 29.4 || !v.Approved {
		t.Fatal(v, err)
	}
	for _, bad := range []string{`{"moments":{}}`, `{"moments":[null]}`, `{"moments":[{"start":"10","payoff":15,"end":20,"decision":"keep","score":4,"title":"x"}]}`} {
		parsed, _ := doc.Parse([]byte(bad))
		if _, err := parseAudio(parsed, w); err == nil {
			t.Fatal(bad)
		}
	}
}
