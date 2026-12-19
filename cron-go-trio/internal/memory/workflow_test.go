package memory

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/email"
	"dimacron/internal/qdrant"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type clock struct {
	core.RealClock
	sleeps []time.Duration
}

func (c *clock) Now() time.Time { return time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC) }
func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	return ctx.Err()
}

type logSink struct{}

func (logSink) Warn(string, core.Fields)  {}
func (logSink) Error(string, core.Fields) {}
func (logSink) Info(string, core.Fields)  {}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) Do(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, data any) *http.Response {
	body, err := json.Marshal(data)
	if err != nil {
		panic(err)
	}
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(string(body)))}
}

type fixture struct {
	p, row, user, summary, inserted bson.M
	wrote                           int
	saved                           int
	manyCalls, qdrantCalls          int
	insertErr, sessionErr           error
	onSession                       func(bson.M)
	point                           *qdrant.Point
	upserts, deletes                int
	charges                         []billing.Usage
	messages                        []email.Message
	valid                           bool
}

func (f *fixture) one(_ context.Context, name string, filter bson.M, _ bson.D) (bson.M, error) {
	switch name {
	case personalities:
		return f.p, nil
	case sessions:
		if f.onSession != nil {
			f.onSession(filter)
		}
		if f.sessionErr != nil {
			return nil, f.sessionErr
		}
		return f.row, nil
	case memories:
		return f.inserted, nil
	case "users":
		return f.user, nil
	}
	panic(name)
}

func (f *fixture) many(context.Context, string, bson.M, bson.D, int) ([]bson.M, error) {
	f.manyCalls++
	return nil, nil
}

func (f *fixture) count(context.Context, bson.M) (int64, error) { return 0, nil }
func (f *fixture) save(_ context.Context, key, m bson.M, _ time.Time) error {
	if _, ok := key["stream_session_id"].(bson.ObjectID); !ok {
		panic("session id was not an ObjectId")
	}
	f.saved++
	f.summary = m
	return nil
}

func (f *fixture) write(_ context.Context, q, m bson.M) error {
	f.wrote++
	if f.insertErr != nil {
		return f.insertErr
	}
	if q == nil || m == nil {
		f.inserted = m
	} else {
		maps.Copy(f.inserted, m)
	}
	return nil
}

func (f *fixture) Count(context.Context, string, qdrant.CountRequest) (int64, error) {
	f.qdrantCalls++
	return 0, nil
}
func (f *fixture) Scroll(context.Context, string, qdrant.ScrollRequest) (qdrant.ScrollResult, error) {
	panic("unexpected scroll")
}

func (f *fixture) Retrieve(context.Context, string, qdrant.RetrieveRequest) ([]qdrant.Point, error) {
	f.qdrantCalls++
	if f.point == nil {
		return nil, nil
	}
	return []qdrant.Point{*f.point}, nil
}

func (f *fixture) Upsert(_ context.Context, col string, p []qdrant.Point, wait bool) error {
	if col != qdrant.ChannelMemoriesCollection || !wait {
		panic("invalid vector write")
	}
	f.point = &p[0]
	f.upserts++
	return nil
}

func (f *fixture) Delete(_ context.Context, col string, req qdrant.DeleteRequest, wait bool) error {
	if !wait || col != qdrant.ChannelMemoriesCollection || req.Points[0] != f.point.ID {
		panic("invalid vector removal")
	}
	f.point = nil
	f.deletes++
	return nil
}

func setup(httpClient core.HTTP) (*Client, *fixture, Input) {
	cl := &clock{}
	env := &core.Env{Vars: core.MapVars{}, Clock: cl, HTTP: httpClient, Log: logSink{}}
	f := &fixture{
		valid: true, p: bson.M{"learningConfig": bson.M{"summaryMinChatMessages": 0}},
		row:  bson.M{"_id": bson.NewObjectID(), "stream_id": "stream", "started_at": cl.Now(), "ended_at": cl.Now().Add(time.Hour), "channel": "Ångel"},
		user: bson.M{"language": "es", "accounts": bson.A{bson.M{"type": "twitch", "id": "17", "actived": true, "email": "owner@example.test"}}},
	}
	c := &Client{env: env, repo: f, vectors: f, dashboard: "https://example.test",
		account: func(context.Context, string) (*twitch.Account, error) {
			return &twitch.Account{Name: "Ångel", PlanTier: "premium", PolarCustomerID: "customer"}, nil
		},
		ingest: func(_ context.Context, u billing.Usage) (billing.Result, error) {
			f.charges = append(f.charges, u)
			return billing.Result{}, nil
		},
		send: func(_ context.Context, m email.Message) (email.SendResult, error) {
			f.messages = append(f.messages, m)
			return email.SendResult{}, nil
		},
	}
	return c, f, Input{ChannelID: "17", Source: Offline, Active: func(context.Context) error {
		if !f.valid {
			return errInactive
		}
		return nil
	}}
}

const validDecision = `{"summary":{"headline":"ありがとう 🪷","recap":"¡Qué bonito!","highlights":[" 🏆 "]}, "actions":[{"action":"create","confidence":0.55,"type":"running_joke","content":"¿Dónde está el 🦊?"}]}`

func completion(content string) *http.Response {
	return response(200, map[string]any{
		"choices": []any{map[string]any{"message": map[string]string{"content": content}}},
		"usage": map[string]any{"cost": 0.00041,
			"prompt_tokens":     12,
			"completion_tokens": 9,
			"total_tokens":      21},
	})
}

func TestWorkflowCorrectionEmbeddingChargeAndEmail(t *testing.T) {
	calls := 0
	c, f, in := setup(roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if _, ok := r.Context().Deadline(); !ok {
			t.Fatal("missing deadline")
		}
		if calls == 3 {
			if doc.String(body, "kind") != "document" || doc.String(body, "input") != "¿Dónde está el 🦊?\n¿Dónde está el 🦊?" {
				t.Fatal(body)
			}
			return response(200, map[string]any{"data": []any{map[string]any{"embedding": []float64{.1, .2}}}}), nil
		}
		if r.URL.String() != summaryURL || doc.String(body, "model") != flash || doc.Int(body, "max_tokens") != 256000 || !doc.Bool(body, "response_format.json_schema.strict") {
			t.Fatal("bad OpenRouter request")
		}
		prompt := doc.String(body, "messages.0.content")
		if calls == 1 {
			if !strings.Contains(prompt, "in Spanish") {
				t.Fatal("language fallback")
			}
			return completion(`{"summary":{}}`), nil
		}
		if !strings.Contains(prompt, "CORRECTION FROM PREVIOUS ATTEMPT") {
			t.Fatal("missing correction prompt")
		}
		return completion("```json\n" + validDecision + "\n```"), nil
	}))
	result, err := c.Run(t.Context(), in)
	if err != nil || result.Status != "applied" || calls != 3 || f.saved != 1 || f.wrote != 1 || f.upserts != 1 {
		t.Fatalf("%+v %v, calls=%d, summary=%v", result, err, calls, f.summary)
	}
	if len(f.charges) != 1 ||
		f.charges[0].Cost != .00041 ||
		f.charges[0].Reason != "stream_summary" ||
		f.charges[0].LLM.TotalTokens != 21 ||
		doc.Float(f.charges[0].Usage, "receipt.costUsd") != .00041 {
		t.Fatal(f.charges)
	}
	if f.point.Payload["memory_id"] != f.inserted["_id"].(bson.ObjectID).Hex() ||
		f.point.ID != f.inserted["qdrantPointID"] ||
		doc.String(f.inserted, "createdBy.username") != "stream_memory_worker" {
		t.Fatal(f.inserted)
	}
	if len(f.messages) != 1 ||
		f.messages[0].To[0] != "owner@example.test" ||
		!strings.Contains(f.messages[0].Subject, "jueves, 17 de diciembre de 2026") ||
		!utf8.ValidString(f.messages[0].HTML) {
		t.Fatal("missing localized receipt")
	}
	if doc.String(f.summary, "headline") != "ありがとう 🪷" || doc.Int(f.summary, "duration_minutes") != 60 || doc.Int(f.summary, "totals.applied") != 1 {
		t.Fatal(f.summary)
	}
	if _, ok := f.summary["started_at"].(time.Time); !ok {
		t.Fatal("expected BSON date")
	}
}

func TestProviderFailureBackoffAndNoEmail(t *testing.T) {
	calls := 0
	c, f, in := setup(roundTrip(func(*http.Request) (*http.Response, error) { calls++; return response(503, nil), nil }))
	result, err := c.Run(t.Context(), in)
	if err != nil || result.Failed || result.Status != "noop" || calls != 4 || len(f.messages) != 0 || len(f.charges) != 0 || doc.String(f.summary, "error_message") == "" {
		t.Fatal(result, err, calls)
	}
	if !slices.Equal(c.env.Clock.(*clock).sleeps, []time.Duration{15 * time.Second, 30 * time.Second, time.Minute}) {
		t.Fatal("wrong backoff")
	}
}

func TestInterruptedAfterAIOrEmbeddingStopsEffects(t *testing.T) {
	for _, at := range []int{1, 2} {
		c, f, in := setup(nil)
		calls := 0
		c.env.HTTP = roundTrip(func(*http.Request) (*http.Response, error) {
			calls++
			if calls == at {
				f.valid = false
			}
			if calls == 1 {
				return completion(validDecision), nil
			}
			return response(200, map[string]any{"data": []any{map[string]any{"embedding": []float64{.2}}}}), nil
		})
		_, err := c.Run(t.Context(), in)
		if !errors.Is(err, errInactive) || calls != at || len(f.charges) != at-1 || f.saved+f.upserts+f.wrote+len(f.messages) != 0 {
			t.Fatal(at, err, calls)
		}
	}
}

func TestInsertFailureCompensatesOwnPointOnly(t *testing.T) {
	c, f, in := setup(roundTrip(func(*http.Request) (*http.Response, error) {
		return response(200, map[string]any{"data": []any{map[string]any{"embedding": []float64{.1}}}}), nil
	}))
	f.insertErr = errors.New("duplicate key")
	d, err := parseDecision(validDecision, "", 24)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.apply(t.Context(), in, &stream{channelName: "sample"}, d.actions, true)
	if err != nil || doc.Int(out.totals, "failed") != 1 || f.deletes != 1 || f.point != nil {
		t.Fatal(out, err)
	}
	f.point = &qdrant.Point{Payload: map[string]any{"channel_id": "other", "memory_id": "other"}}
	out, err = c.apply(t.Context(), in, &stream{}, d.actions, true)
	if err != nil || doc.Int(out.totals, "failed") != 1 || f.deletes != 1 || f.upserts != 1 || f.wrote != 1 {
		t.Fatal(out, err)
	}
}

func TestDisabledLearningAndInterruptedEmail(t *testing.T) {
	c, f, in := setup(roundTrip(func(*http.Request) (*http.Response, error) { return completion(validDecision), nil }))
	f.p["learningConfig"] = bson.M{"enabled": false, "summaryMinChatMessages": 0}
	if shouldRun(f.p, Weekly) || shouldRun(f.p, Monthly) {
		t.Fatal("maintenance must honor disabled learning")
	}
	sends := 0
	c.send = func(context.Context, email.Message) (email.SendResult, error) {
		sends++
		return email.SendResult{}, errors.New("ambiguous response")
	}
	_, err := c.Run(t.Context(), in)
	if err == nil || sends != 1 || f.saved != 1 || f.wrote != 0 || doc.String(f.summary, "applied_actions.0.reason") != "learning_disabled" {
		t.Fatal(err, sends, f.summary)
	}
}

func TestUTF8SchemaPolicyAndAge(t *testing.T) {
	title := strings.Repeat("🪷", 120)
	if _, err := parseDecision(strings.Replace(validDecision, "ありがとう 🪷", title, 1), "", 24); err != nil {
		t.Fatal(err)
	}
	if _, err := parseDecision(strings.Replace(validDecision, "ありがとう 🪷", title+"a", 1), "", 24); err == nil {
		t.Fatal("accepted oversized title")
	}
	if got := shortened(title+title, 180); !utf8.ValidString(got) || doc.RuneCount(got) != 180 {
		t.Fatal("broken truncation")
	}
	if violation("known_user_fact", "low", bson.M{"scope": "channel"}, nil) == "" || violation("running_joke", "medium", nil, nil) == "" {
		t.Fatal("policy bypass")
	}
	now := time.Now()
	m := bson.M{"createdAt": now.AddDate(0, 0, -30), "updatedAt": now.AddDate(0, 0, -21)}
	if deletionReason(now, m, nil) != "" {
		t.Fatal("boundary rejected")
	}
	m["lastUsedAt"] = now
	if deletionReason(now, m, nil) != "memory_recently_used_or_updated" {
		t.Fatal("recent memory deletable")
	}
}

func TestExtractMemoryCandidate(t *testing.T) {
	in := ChatInput{UserID: "42", ChannelID: "11", Username: "Álex", Message: "   Mi favorito\t es el   🦊 ", Badges: []Badge{{ID: "lead_mod"}}}
	item := ExtractMemoryCandidate(in, time.Unix(42, 0))
	if doc.String(item, "type") != "preference" ||
		doc.String(item, "content") != "Mi favorito es el 🦊" ||
		doc.String(item, "source") != "mod" ||
		doc.Int(item, "timestamp") != 42 ||
		doc.String(item, "subject.userID") != "42" {
		t.Fatal(item)
	}
	in.Message = "!mi favorito es el 🦊"
	if ExtractMemoryCandidate(in, time.Now()) != nil {
		t.Fatal("extracted a command")
	}
}

func TestEditArchiveAndPermanentDelete(t *testing.T) {
	c, f, in := setup(roundTrip(func(*http.Request) (*http.Response, error) {
		return response(200, map[string]any{"data": []any{map[string]any{"embedding": []float64{.1}}}}), nil
	}))
	id := bson.NewObjectID()
	now := c.env.Clock.Now()
	f.inserted = bson.M{
		"_id":           id,
		"channelID":     in.ChannelID,
		"type":          "preference",
		"status":        "confirmed",
		"subject":       bson.M{"scope": "channel"},
		"createdAt":     now.AddDate(0, 0, -38),
		"lastUsedAt":    now.AddDate(0, 0, -33),
		"qdrantPointID": int32(37),
	}
	in.Source = Weekly
	for _, kind := range []string{"edit", "archive", "delete"} {
		action := bson.M{"action": kind, "targetMemoryId": id.Hex(), "content": "日本語のメモ", "confidence": .95, "risk": "low"}
		out, err := c.apply(t.Context(), in, &stream{}, []bson.M{action}, true)
		if err != nil || doc.Int(out.totals, "applied") != 1 {
			t.Fatal(kind, out, err)
		}
		switch kind {
		case "edit":
			if f.point == nil || f.point.ID != int32(37) || f.point.Payload["summary"] != "日本語のメモ" {
				t.Fatal(f.point)
			}
		case "archive":
			if f.point != nil || f.deletes != 1 || doc.String(f.inserted, "reviewReason") != "auto_archive_weekly_maintenance" {
				t.Fatal(f.inserted)
			}
		case "delete":
			if f.inserted != nil || f.deletes != 1 {
				t.Fatal("unexpected second vector delete")
			}
		}
	}
}

func TestMissingSessionAndOfflineThreshold(t *testing.T) {
	c, f, in := setup(nil)
	row := f.row
	f.row = nil
	result, err := c.Run(t.Context(), in)
	if err != nil || !result.Failed || result.Uncertain || result.Message != "No closed stream session found" || f.saved != 0 {
		t.Fatal(result, err)
	}
	f.row = row
	f.p = nil
	result, err = c.Run(t.Context(), in)
	if err != nil || result.Failed || result.Status != "noop" || f.saved != 1 || len(f.messages) > 0 {
		t.Fatal(result, err)
	}
}

func TestProFallbackAndWeeklyBilling(t *testing.T) {
	calls := 0
	c, f, in := setup(roundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if doc.String(body, "model") != flash {
			t.Fatal("unexpected pro tier model")
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(doc.String(body, "messages.1.content")), &payload); err != nil {
			t.Fatal(err)
		}
		if _, ok := payload["sampledChatMessages"].([]any); !ok {
			t.Fatal("expected empty array")
		}
		if doc.String(payload, "mode") != Weekly || doc.String(payload, "persona.mode") != "chosen" {
			t.Fatal(payload)
		}
		switch calls {
		case 1:
			return response(400, nil), nil
		case 2:
			return completion("not valid json"), nil
		case 3:
			if !strings.Contains(doc.String(body, "messages.0.content"), "CORRECTION FROM PREVIOUS ATTEMPT") {
				t.Fatal("missing fallback correction")
			}
			return completion(`{"summary":{"headline":"Recap","recap":"Hi","highlights":[]},"actions":[]}`), nil
		default:
			t.Fatal("unexpected extra request")
			return nil, nil
		}
	}))
	c.account = func(context.Context, string) (*twitch.Account, error) {
		return &twitch.Account{PlanTier: "pro", PolarCustomerID: "paid"}, nil
	}
	in.Source = Weekly
	f.p = bson.M{"activeProfileId": "b", "profiles": bson.A{bson.M{"profileID": "a"}, bson.M{"profileID": "b", "personaMode": "chosen"}}}
	result, err := c.Run(t.Context(), in)
	if err != nil || result.Failed || calls != 3 || len(f.messages) > 0 || len(f.charges) != 1 || f.charges[0].Reason != "weekly_summary" || doc.String(f.summary, "headline") != "Recap" {
		t.Fatal(result, err, calls)
	}
}

func TestScheduledMaintenanceSkipsConfirmedAbsentClosedSession(t *testing.T) {
	for _, tc := range []struct {
		name, source, sessionID, streamID string
	}{
		{name: "weekly", source: Weekly},
		{name: "monthly", source: Monthly},
		{name: "weekly_whitespace_targets", source: Weekly, sessionID: "   ", streamID: "\t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpCalls := 0
			c, f, in := setup(roundTrip(func(*http.Request) (*http.Response, error) {
				httpCalls++
				t.Fatal("unexpected provider call")
				return nil, nil
			}))
			f.row = nil
			var seenFilter bson.M
			f.onSession = func(filter bson.M) { seenFilter = filter }
			in.Source = tc.source
			in.Reason = map[string]string{Weekly: "weekly_scheduled", Monthly: "monthly_scheduled"}[tc.source]
			in.SessionID = tc.sessionID
			in.StreamID = tc.streamID
			result, err := c.Run(t.Context(), in)
			if err != nil || result.Failed || result.Uncertain || result.Status != "skipped" || result.Message != errNoSession.Error() {
				t.Fatalf("got result=%+v err=%v", result, err)
			}
			if doc.String(seenFilter, "channelID") != in.ChannelID || doc.Map(seenFilter, "ended_at") == nil {
				t.Fatalf("unexpected session filter: %v", seenFilter)
			}
			if httpCalls != 0 || f.saved != 0 || f.wrote != 0 || f.manyCalls != 0 || f.qdrantCalls != 0 || f.upserts != 0 || f.deletes != 0 || len(f.charges) != 0 || len(f.messages) != 0 {
				t.Fatalf("unexpected side effects: http=%d saved=%d wrote=%d many=%d qdrant=%d charges=%d emails=%d",
					httpCalls, f.saved, f.wrote, f.manyCalls, f.qdrantCalls, len(f.charges), len(f.messages))
			}
		})
	}
}

func TestAbsentSessionPreservesErrorsExplicitTargetsManualAndInterruption(t *testing.T) {
	noHTTP := roundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected provider call")
		return nil, nil
	})
	for _, source := range []string{Weekly, Monthly} {
		t.Run("lookup_error_"+source, func(t *testing.T) {
			for _, dbErr := range []error{errors.New("mongo read timeout"), errors.New(errNoSession.Error())} {
				c, f, in := setup(noHTTP)
				f.row = nil
				f.sessionErr = dbErr
				in.Source = source
				in.Reason = map[string]string{Weekly: "weekly_scheduled", Monthly: "monthly_scheduled"}[source]
				result, err := c.Run(t.Context(), in)
				if err != nil || !result.Failed || result.Uncertain || result.Status != "failed" || result.Message != "Failed to build stream summary context" || f.saved != 0 || len(f.charges) != 0 {
					t.Fatalf("dbErr=%v result=%+v err=%v", dbErr, result, err)
				}
			}
		})
		t.Run("explicit_session_missing_"+source, func(t *testing.T) {
			c, f, in := setup(noHTTP)
			f.row = nil
			in.Source = source
			in.Reason = map[string]string{Weekly: "weekly_scheduled", Monthly: "monthly_scheduled"}[source]
			in.SessionID = bson.NewObjectID().Hex()
			result, err := c.Run(t.Context(), in)
			if err != nil || !result.Failed || result.Uncertain || result.Status != "failed" || result.Message != errNoSession.Error() || f.saved != 0 || len(f.charges) != 0 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
		t.Run("explicit_stream_missing_"+source, func(t *testing.T) {
			c, f, in := setup(noHTTP)
			f.row = nil
			in.Source = source
			in.Reason = map[string]string{Weekly: "weekly_scheduled", Monthly: "monthly_scheduled"}[source]
			in.StreamID = "stream-404"
			result, err := c.Run(t.Context(), in)
			if err != nil || !result.Failed || result.Uncertain || result.Status != "failed" || result.Message != errNoSession.Error() || f.saved != 0 || len(f.charges) != 0 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
		t.Run("non_nil_unclosed_row_"+source, func(t *testing.T) {
			c, f, in := setup(noHTTP)
			f.row = bson.M{"_id": bson.NewObjectID(), "started_at": c.env.Clock.Now(), "ended_at": nil}
			in.Source = source
			in.Reason = map[string]string{Weekly: "weekly_scheduled", Monthly: "monthly_scheduled"}[source]
			result, err := c.Run(t.Context(), in)
			if err != nil || !result.Failed || result.Uncertain || result.Status != "failed" || result.Message != errNoSession.Error() || f.saved != 0 || len(f.charges) != 0 {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
		t.Run("claim_lost_during_absent_lookup_"+source, func(t *testing.T) {
			c, f, in := setup(noHTTP)
			f.row = nil
			f.onSession = func(bson.M) { f.valid = false }
			in.Source = source
			in.Reason = map[string]string{Weekly: "weekly_scheduled", Monthly: "monthly_scheduled"}[source]
			_, err := c.Run(t.Context(), in)
			if !errors.Is(err, errInactive) || f.saved != 0 || len(f.charges) != 0 {
				t.Fatalf("expected errInactive, got %v", err)
			}
		})
	}
	t.Run("manual_absent_session_fails", func(t *testing.T) {
		c, f, in := setup(noHTTP)
		f.row = nil
		in.Source, in.Reason = Weekly, "manual"
		result, err := c.Run(t.Context(), in)
		if err != nil || !result.Failed || result.Uncertain || result.Status != "failed" || result.Message != errNoSession.Error() || f.saved != 0 || len(f.charges) != 0 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	})
	t.Run("context_canceled_during_lookup", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c, f, in := setup(noHTTP)
		f.row = nil
		f.sessionErr = context.Canceled
		f.onSession = func(bson.M) { cancel() }
		in.Source = Weekly
		_, err := c.Run(ctx, in)
		if !errors.Is(err, errInactive) {
			t.Fatalf("expected errInactive, got %v", err)
		}
	})
}
