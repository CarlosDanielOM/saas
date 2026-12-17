package activationreminder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/email"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type stubHTTP func(*http.Request) (*http.Response, error)

func (f stubHTTP) Do(req *http.Request) (*http.Response, error) { return f(req) }

type fakeClock struct {
	now     time.Time
	sleeps  []time.Duration
	onSleep func(context.Context, time.Duration) error
}

func (c *fakeClock) Now() time.Time                       { return c.now }
func (c *fakeClock) After(time.Duration) <-chan time.Time { return make(chan time.Time) }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	if c.onSleep != nil {
		return c.onSleep(ctx, d)
	}
	c.now = c.now.Add(d)
	return ctx.Err()
}

type fakeLocker struct {
	heldBy       string
	acquireErr   error
	refreshOwned bool
	refreshErr   error
	released     int
	acquired     int
	refreshed    int
}

func (l *fakeLocker) Acquire(_ context.Context, _, owner string, _ time.Duration) (bool, error) {
	l.acquired++
	if l.acquireErr != nil {
		return false, l.acquireErr
	}
	if l.heldBy != "" {
		return false, nil
	}
	l.heldBy = owner
	return true, nil
}

func (l *fakeLocker) Refresh(_ context.Context, _, owner string, _ time.Duration) (bool, error) {
	l.refreshed++
	if l.refreshErr != nil {
		return false, l.refreshErr
	}
	if !l.refreshOwned || l.heldBy != owner {
		return false, nil
	}
	return true, nil
}

func (l *fakeLocker) Release(_ context.Context, _, owner string) error {
	if l.heldBy == owner {
		l.heldBy = ""
		l.released++
	}
	return nil
}

type fakeStore struct {
	users      []User
	findErr    error
	markErrFor map[string]error
	marked     map[string]time.Time
	findCalls  int
}

func (s *fakeStore) FindEligibleUsers(_ context.Context, cutoff time.Time, limit int) ([]User, error) {
	s.findCalls++
	if s.findErr != nil {
		return nil, s.findErr
	}
	var out []User
	for _, u := range s.users {
		if _, already := s.marked[u.ID]; already {
			continue
		}
		out = append(out, u)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *fakeStore) MarkReminderSent(_ context.Context, rawID any, sentAt time.Time) error {
	id := shared.FormatDocumentID(rawID)
	if err := s.markErrFor[id]; err != nil {
		return err
	}
	if s.marked == nil {
		s.marked = map[string]time.Time{}
	}
	s.marked[id] = sentAt
	return nil
}

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestDryRunDoesNotConnectAndWritesJSON(t *testing.T) {
	var stdout bytes.Buffer
	env := &core.Env{
		Args: []string{"--dry-run", "--once"},
		Vars: core.MapVars{
			"ACTIVATION_REMINDER_DAYS":             "0",
			"ACTIVATION_REMINDER_BATCH_SIZE":       "25",
			"ACTIVATION_REMINDER_LOCK_TTL_SECONDS": "10",
		},
		Stdout: &stdout,
	}
	if err := Run(context.Background(), env); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid dry-run JSON: %v\n%s", err, stdout.String())
	}
	if parsed["mode"] != "once" || parsed["dryRun"] != true {
		t.Fatalf("unexpected dry-run report: %+v", parsed)
	}
	intervals := parsed["intervals"].(map[string]any)
	if intervals["REMINDER_DAYS"] != float64(1) || intervals["LOCK_TTL_SECONDS"] != float64(60) || intervals["BATCH_SIZE"] != float64(25) {
		t.Fatalf("clamping mismatch: %+v", intervals)
	}
}

func TestDelayToNextUTCMidnight(t *testing.T) {
	cases := []struct {
		now  time.Time
		want time.Duration
	}{
		{time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), 24 * time.Hour},
		{time.Date(2026, 12, 17, 23, 59, 59, 0, time.UTC), time.Second},
		{time.Date(2026, 12, 31, 12, 30, 0, 0, time.UTC), 11*time.Hour + 30*time.Minute},
	}
	for _, tc := range cases {
		if got := DelayToNextUTCMidnight(tc.now); got != tc.want {
			t.Errorf("now=%s: got %v, want %v", tc.now, got, tc.want)
		}
	}
}

func TestReminderSentUpdateWritesBothBSONDates(t *testing.T) {
	sentAt := time.Date(2026, 12, 17, 7, 42, 0, 123456789, time.FixedZone("local", 3600))
	data, err := bson.Marshal(reminderSentUpdate(sentAt))
	if err != nil {
		t.Fatal(err)
	}
	set := bson.Raw(data).Lookup("$set").Document()
	fields, err := set.Elements()
	if err != nil || len(fields) != 2 {
		t.Fatal("expected only the reminder and user update timestamps")
	}
	for _, field := range []string{"reminder_sent_at", "updated_at"} {
		if got, ok := set.Lookup(field).DateTimeOK(); !ok || got != sentAt.UnixMilli() {
			t.Errorf("%s must be the delivery time as a BSON date", field)
		}
	}
}

func TestEligibilityAndDocParsingGuards(t *testing.T) {
	cutoff := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	oid := bson.NewObjectID()

	raw := bson.M{
		"_id":        oid,
		"name":       "FallbackName",
		"email":      "",
		"language":   "es",
		"created_at": time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		"accounts": bson.A{
			bson.M{"type": "twitch", "name": "active_acc", "email": "a@example.test", "actived": true},
			bson.M{"type": "twitch", "name": "Sofía_配信者", "email": "sofia@example.test", "actived": false},
		},
	}
	data, err := bson.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var decoded bson.M
	if err := bson.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	parsed := parseUserDoc(decoded)
	if parsed.RawID != oid || !parsed.CreatedAt.Equal(raw["created_at"].(time.Time)) {
		t.Fatal("BSON user ID or creation date was lost")
	}
	cand, ok, reason := EvaluateEligibility(parsed, cutoff)
	if !ok {
		t.Fatalf("expected eligible, got reason=%q", reason)
	}
	if cand.UserID != oid.Hex() || cand.StreamerName != "Sofía_配信者" || cand.Email != "sofia@example.test" || cand.Language != "es" {
		t.Fatalf("unexpected candidate: %+v", cand)
	}

	// Already reminded must be rejected (one-time guard).
	parsed.ReminderSentAt = cutoff.Add(-time.Hour)
	if _, ok, reason := EvaluateEligibility(parsed, cutoff); ok || reason != "already_reminded" {
		t.Fatalf("expected already_reminded rejection, got ok=%v reason=%q", ok, reason)
	}

	// Too new rejected.
	parsed.ReminderSentAt = time.Time{}
	parsed.CreatedAt = cutoff
	if _, ok, reason := EvaluateEligibility(parsed, cutoff); ok || reason != "not_old_enough" {
		t.Fatalf("expected not_old_enough rejection, got ok=%v reason=%q", ok, reason)
	}

	// Active-only rejected.
	parsed.CreatedAt = cutoff.Add(-time.Hour)
	parsed.Accounts = []Account{{Type: "twitch", Name: "ok", Email: "a@b.test", Actived: true}}
	if _, ok, reason := EvaluateEligibility(parsed, cutoff); ok || reason != "no_inactive_account" {
		t.Fatalf("expected no_inactive_account rejection, got ok=%v reason=%q", ok, reason)
	}

	// Missing email rejected.
	parsed.Accounts = []Account{{Type: "twitch", Name: "", Email: "", Actived: false}}
	if _, ok, reason := EvaluateEligibility(parsed, cutoff); ok || reason != "no_email" {
		t.Fatalf("expected no_email rejection, got ok=%v reason=%q", ok, reason)
	}
}

func TestSweepRendersLocalizedHTMLSignsJWTAndRetriesAfterProviderFailure(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 5, 0, time.UTC)
	clock := &fakeClock{now: now}
	var sentPayloads, attempts []email.Message
	failFirst := true

	env := &core.Env{
		Vars: core.MapVars{
			"RESEND_API_KEY":        "re_test_key",
			"EMAIL_AUTH_JWT_SECRET": "jwt-test-secret",
			"EMAIL_AUTH_BASE_URL":   "https://api.domdimabot.com/email/auth",
		},
		Clock: clock,
		HTTP: stubHTTP(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodPost || req.URL.String() != "https://api.resend.com/emails" ||
				req.Header.Get("Authorization") != "Bearer re_test_key" || req.Header.Get("Content-Type") != "application/json" {
				t.Fatal("unexpected Resend request")
			}
			var m email.Message
			if err := json.NewDecoder(req.Body).Decode(&m); err != nil || len(m.To) != 1 || m.From != email.DefaultFrom {
				t.Fatal("unexpected reminder envelope")
			}
			attempts = append(attempts, m)
			if failFirst && m.To[0] == "retry@example.test" {
				failFirst = false
				return jsonResp(503, `{"name":"service_unavailable","message":"try later"}`), nil
			}
			sentPayloads = append(sentPayloads, m)
			return jsonResp(200, `{"id":"em_ok"}`), nil
		}),
	}

	oid1 := bson.NewObjectID()
	oid2 := bson.NewObjectID()
	store := &fakeStore{
		users: []User{
			{
				RawID: oid1, ID: oid1.Hex(), Name: "Sofía 🎮", Email: "sofia@example.test", Language: "es",
				CreatedAt: now.AddDate(0, 0, -5),
				Accounts:  []Account{{Type: "twitch", Name: "sofía_配信者", Actived: false}},
			},
			{
				RawID: oid2, ID: oid2.Hex(), Name: "Alex", Email: "retry@example.test", Language: "en",
				CreatedAt: now.AddDate(0, 0, -4),
				Accounts:  []Account{{Type: "twitch", Name: "alex_live", Actived: false}},
			},
			{
				RawID: "no-email", ID: "no-email", Name: "Ghost", Email: "", Language: "en",
				CreatedAt: now.AddDate(0, 0, -10),
				Accounts:  []Account{{Type: "twitch", Name: "ghost", Actived: false}},
			},
		},
	}
	locker := &fakeLocker{refreshOwned: true}
	cfg := LoadConfig(env)
	sweeper := NewSweeper(env, cfg, locker, store, email.New(env))

	// First sweep: oid1 succeeds, oid2 fails on 503 (must NOT be marked), ghost skipped.
	stats1, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("first sweep err: %v", err)
	}
	if stats1.Sent != 1 || stats1.Failed != 1 || stats1.Skipped != 1 {
		t.Fatalf("unexpected stats1: %+v", stats1)
	}
	if locker.released != 1 || locker.heldBy != "" {
		t.Fatalf("expected lock released after sweep, got heldBy=%q released=%d", locker.heldBy, locker.released)
	}
	if _, ok := store.marked[oid1.Hex()]; !ok {
		t.Fatal("expected oid1 marked reminder_sent_at")
	}
	if _, ok := store.marked[oid2.Hex()]; ok {
		t.Fatal("oid2 must NOT be marked reminder_sent_at after provider failure")
	}

	// Verify localized Spanish HTML + valid signed JWT for oid1.
	if len(attempts) != 2 || len(sentPayloads) != 1 {
		t.Fatalf("expected 1 sent payload, got %d", len(sentPayloads))
	}
	msg1 := sentPayloads[0]
	if msg1.To[0] != "sofia@example.test" || msg1.Subject != "Te falta un paso: activa tu DomDimaBot" {
		t.Fatalf("unexpected ES subject %q", msg1.Subject)
	}
	if !strings.Contains(msg1.HTML, "sofía_配信者, tu bot aún no está en tu chat") || !strings.Contains(msg1.HTML, "Activar Bot") {
		t.Fatal("Spanish HTML content missing multibyte streamer name or localized copy")
	}
	re := regexp.MustCompile(`https://api\.domdimabot\.com/email/auth\?token=([^"&<\s]+)`)
	match := re.FindStringSubmatch(msg1.HTML)
	if len(match) != 2 || strings.Count(msg1.HTML, match[0]) < 3 || !strings.Contains(msg1.Text, match[0]) {
		t.Fatal("activation JWT link missing from HTML")
	}
	rawToken, _ := url.QueryUnescape(match[1])
	claims, err := email.VerifyActivationToken(env, rawToken, now.Add(10*time.Minute))
	if err != nil {
		t.Fatalf("VerifyActivationToken failed: %v", err)
	}
	if claims.UserID != oid1.Hex() || claims.Login != "sofía_配信者" {
		t.Fatalf("unexpected JWT claims: %+v", claims)
	}

	// Second sweep retries oid2 and marks it sent; oid1 is not sent again.
	stats2, err := sweeper.Sweep(context.Background())
	if err != nil {
		t.Fatalf("second sweep err: %v", err)
	}
	if stats2.Sent != 1 || stats2.Failed != 0 {
		t.Fatalf("unexpected stats2: %+v", stats2)
	}
	if _, ok := store.marked[oid2.Hex()]; !ok {
		t.Fatal("expected oid2 marked reminder_sent_at on retry")
	}
	if len(attempts) != 3 || len(sentPayloads) != 2 || sentPayloads[1].Subject != "One step left: activate your DomDimaBot" {
		t.Fatalf("expected EN retry email, got %d payloads", len(sentPayloads))
	}
	for _, msg := range attempts[1:] {
		link := re.FindStringSubmatch(msg.HTML)
		if msg.To[0] != "retry@example.test" || msg.Subject != sentPayloads[1].Subject ||
			len(link) != 2 || !strings.Contains(msg.Text, link[0]) || !strings.Contains(msg.HTML, "Activate my bot") {
			t.Fatal("incorrect English reminder on initial delivery or retry")
		}
		claims, err := email.VerifyActivationToken(env, link[1], now)
		if err != nil || claims.UserID != oid2.Hex() || claims.Login != "alex_live" {
			t.Fatal("incorrect English reminder JWT")
		}
	}
	// Only the skipped user without an address remains in the fake store.
	if stats, err := sweeper.Sweep(context.Background()); err != nil || stats != (SweepStats{Total: 1, Skipped: 1}) || len(attempts) != 3 {
		t.Fatal("reminders were repeated after successful retry")
	}
}

func TestSweepLockContentionAndSchedulerShutdown(t *testing.T) {
	now := time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC)
	clock := &fakeClock{now: now}
	env := &core.Env{
		Vars:  core.MapVars{"ACTIVATION_REMINDER_RUN_ON_START": "true"},
		Clock: clock,
	}
	store := &fakeStore{}
	locker := &fakeLocker{heldBy: "other-worker"}
	cfg := LoadConfig(env)
	sweeper := NewSweeper(env, cfg, locker, store, email.New(env))

	stats, err := sweeper.Sweep(context.Background())
	if err != nil || !stats.LockedOut || store.findCalls != 0 {
		t.Fatalf("expected lock contention skip without DB query, stats=%+v err=%v calls=%d", stats, err, store.findCalls)
	}

	// Scheduler runs once on start, sleeps 1h to midnight, runs again, then cancels cleanly.
	locker.heldBy = ""
	ctx, cancel := context.WithCancel(context.Background())
	sleepCount := 0
	clock.onSleep = func(_ context.Context, d time.Duration) error {
		sleepCount++
		clock.now = clock.now.Add(d)
		if sleepCount >= 2 {
			cancel()
			return context.Canceled
		}
		return nil
	}
	if err := runLoop(ctx, env, cfg, sweeper); err != nil {
		t.Fatalf("runLoop returned error on clean shutdown: %v", err)
	}
	if store.findCalls != 2 {
		t.Fatalf("expected 2 sweeps (start + midnight), got %d", store.findCalls)
	}
	if len(clock.sleeps) != 2 || clock.sleeps[0] != time.Hour || clock.sleeps[1] != 24*time.Hour {
		t.Fatalf("unexpected scheduler sleeps: %v", clock.sleeps)
	}
}

func TestSweepStoreErrorReleasesLockAndHandlesLockLoss(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 0, 0, 0, time.UTC)
	env := &core.Env{
		Vars: core.MapVars{
			"RESEND_API_KEY":        "re_test_key",
			"EMAIL_AUTH_JWT_SECRET": "jwt-test-secret",
		},
		Clock: &fakeClock{now: now},
		HTTP: stubHTTP(func(*http.Request) (*http.Response, error) {
			return jsonResp(200, `{"id":"em_1"}`), nil
		}),
	}
	locker := &fakeLocker{refreshOwned: true}
	store := &fakeStore{findErr: errors.New("mongo down")}
	sweeper := NewSweeper(env, LoadConfig(env), locker, store, email.New(env))

	if _, err := sweeper.Sweep(context.Background()); err == nil {
		t.Fatal("expected store error")
	}
	if locker.heldBy != "" || locker.released != 1 {
		t.Fatalf("lock must be released on store error: heldBy=%q released=%d", locker.heldBy, locker.released)
	}

	// Lock loss at 10-user refresh boundary stops remaining users.
	users := make([]User, 12)
	for i := range users {
		id := bson.NewObjectID()
		users[i] = User{
			RawID: id, ID: id.Hex(), Name: "u", Email: "u@example.test", Language: "en",
			CreatedAt: now.AddDate(0, 0, -5),
			Accounts:  []Account{{Type: "twitch", Name: "u", Actived: false}},
		}
	}
	locker2 := &fakeLocker{refreshOwned: false}
	store2 := &fakeStore{users: users}
	sweeper2 := NewSweeper(env, LoadConfig(env), locker2, store2, email.New(env))
	stats, err := sweeper2.Sweep(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stats.Sent != lockRefreshEveryNUsers {
		t.Fatalf("expected sweep to stop at %d after lock loss, got %d", lockRefreshEveryNUsers, stats.Sent)
	}
	if locker2.refreshed != 1 {
		t.Fatalf("expected 1 lock refresh check, got %d", locker2.refreshed)
	}
}
