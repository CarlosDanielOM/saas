package activationreminder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/wire"
)

type fakeSignCall struct {
	userID string
	login  string
}

type fakeLockCall struct {
	token string
	ttl   time.Duration
}

type fakeReleaseCall struct {
	token  string
	ctxErr error
}

type fakeFindCall struct {
	cutoff time.Time
	limit  int64
	ctxErr error
}

type fakeSendCall struct {
	to      string
	subject string
	html    string
}

type fakeMarkCall struct {
	id     any
	sentAt time.Time
	ctxErr error
}

type fakeLogCall struct {
	level   string
	message string
	fields  map[string]any
}

type fakeDeps struct {
	now     time.Time
	baseURL string

	acquire      bool
	acquireErr   error
	acquireCalls []fakeLockCall

	releaseErr   error
	releaseCalls []fakeReleaseCall

	users     []map[string]any
	findErr   error
	findFn    func(ctx context.Context, cutoff time.Time, limit int64) ([]map[string]any, error)
	findCalls []fakeFindCall

	sendErr   error
	sendFn    func(ctx context.Context, to, subject, html string) error
	sendCalls []fakeSendCall

	markErr   error
	markFn    func(ctx context.Context, id any, sentAt time.Time) error
	markCalls []fakeMarkCall

	signFn    func(ctx context.Context, userID, login string) string
	signCalls []fakeSignCall

	logs []fakeLogCall
}

func newFakeDeps(now time.Time) *fakeDeps {
	return &fakeDeps{
		now:     now,
		baseURL: "https://api.example.test/email/auth",
		acquire: true,
	}
}

func (f *fakeDeps) Now() time.Time { return f.now }
func (f *fakeDeps) ActivationBaseURL() string {
	return f.baseURL
}

func (f *fakeDeps) AcquireLock(ctx context.Context, token string, ttl time.Duration) (bool, error) {
	f.acquireCalls = append(f.acquireCalls, fakeLockCall{token: token, ttl: ttl})
	if f.acquireErr != nil {
		return false, f.acquireErr
	}
	return f.acquire, nil
}

func (f *fakeDeps) ReleaseLock(ctx context.Context, token string) error {
	var ctxErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	f.releaseCalls = append(f.releaseCalls, fakeReleaseCall{token: token, ctxErr: ctxErr})
	return f.releaseErr
}

func (f *fakeDeps) FindUsers(ctx context.Context, cutoff time.Time, limit int64) ([]map[string]any, error) {
	var ctxErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	f.findCalls = append(f.findCalls, fakeFindCall{cutoff: cutoff, limit: limit, ctxErr: ctxErr})
	if f.findFn != nil {
		return f.findFn(ctx, cutoff, limit)
	}
	if f.findErr != nil {
		return nil, f.findErr
	}
	return f.users, nil
}

func (f *fakeDeps) MarkReminderSent(ctx context.Context, id any, sentAt time.Time) error {
	var ctxErr error
	if ctx != nil {
		ctxErr = ctx.Err()
	}
	f.markCalls = append(f.markCalls, fakeMarkCall{id: id, sentAt: sentAt, ctxErr: ctxErr})
	if f.markFn != nil {
		return f.markFn(ctx, id, sentAt)
	}
	return f.markErr
}

func (f *fakeDeps) SendReminder(ctx context.Context, to, subject, html string) error {
	f.sendCalls = append(f.sendCalls, fakeSendCall{to: to, subject: subject, html: html})
	if f.sendFn != nil {
		return f.sendFn(ctx, to, subject, html)
	}
	return f.sendErr
}

func (f *fakeDeps) SignActivationToken(ctx context.Context, userID, twitchLogin string) string {
	f.signCalls = append(f.signCalls, fakeSignCall{userID: userID, login: twitchLogin})
	if f.signFn != nil {
		return f.signFn(ctx, userID, twitchLogin)
	}
	return "signed-" + userID + "-" + twitchLogin
}

func (f *fakeDeps) Log(ctx context.Context, level, message string, fields map[string]any) {
	f.logs = append(f.logs, fakeLogCall{level: level, message: message, fields: fields})
}

func (f *fakeDeps) findLog(message string) (fakeLogCall, bool) {
	for _, entry := range f.logs {
		if entry.message == message {
			return entry, true
		}
	}
	return fakeLogCall{}, false
}

func testConfig() Config {
	return Config{
		LockKey:        "worker:activation-reminder:lock",
		LockTTLSeconds: 3600,
		LockRetryMS:    10000,
		ReminderDays:   3,
		BatchSize:      50,
		RunOnStart:     true,
		RunOnce:        true,
	}
}

func TestSweepSuccessPersonalizesSpanishEmailAndMarksSent(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 34, 56, 789000000, time.UTC)
	deps := newFakeDeps(now)
	objectID, err := bson.ObjectIDFromHex("64b7a0f1c2d3e4f5a6b7c8d9")
	if err != nil {
		t.Fatalf("ObjectIDFromHex: %v", err)
	}
	deps.users = []map[string]any{{
		"_id":      objectID,
		"name":     "FallbackName",
		"email":    "user-ñ😀@example.test",
		"language": "es",
		"accounts": bson.A{
			bson.M{"name": "ActiveAccount", "actived": true},
			bson.M{"name": "Inactive_ñ😀", "actived": false, "email": "acct@example.test"},
		},
	}}
	cfg := testConfig()
	svc := NewService(deps, cfg)
	result, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if result.Events != 1 || result.Total != 1 || result.Sent != 1 || result.Failed != 0 || result.Skipped != 0 {
		t.Fatalf("unexpected result %+v", result)
	}

	if len(deps.acquireCalls) != 1 || deps.acquireCalls[0].ttl != 3600*time.Second {
		t.Fatalf("acquire calls %+v", deps.acquireCalls)
	}
	wantSuffix := fmt.Sprintf("-%d", now.UnixMilli())
	if !strings.HasPrefix(deps.acquireCalls[0].token, fmt.Sprintf("%d", os.Getpid())) ||
		!strings.HasSuffix(deps.acquireCalls[0].token, wantSuffix) {
		t.Fatalf("unexpected lock token %q", deps.acquireCalls[0].token)
	}
	if len(deps.releaseCalls) != 1 || deps.releaseCalls[0].token != deps.acquireCalls[0].token || deps.releaseCalls[0].ctxErr != nil {
		t.Fatalf("release calls %+v", deps.releaseCalls)
	}

	if len(deps.findCalls) != 1 || deps.findCalls[0].limit != 50 || !deps.findCalls[0].cutoff.Equal(now.AddDate(0, 0, -3)) {
		t.Fatalf("find calls %+v", deps.findCalls)
	}
	if len(deps.signCalls) != 1 || deps.signCalls[0].userID != objectID.Hex() || deps.signCalls[0].login != "Inactive_ñ😀" {
		t.Fatalf("sign calls %+v", deps.signCalls)
	}
	if len(deps.sendCalls) != 1 {
		t.Fatalf("send calls %+v", deps.sendCalls)
	}
	sent := deps.sendCalls[0]
	if sent.to != "user-ñ😀@example.test" || sent.subject != "Te falta un paso: activa tu DomDimaBot" {
		t.Fatalf("unexpected send %+v", sent)
	}
	encodedToken := wire.EncodeURIComponent("signed-" + objectID.Hex() + "-Inactive_ñ😀")
	wantLink := "https://api.example.test/email/auth?token=" + encodedToken
	if strings.Count(sent.html, wantLink) < 3 {
		t.Fatalf("HTML missing personalized encoded link %q", wantLink)
	}
	if !strings.Contains(sent.html, "Inactive_ñ😀, tu bot aún no está en tu chat") {
		t.Fatal("HTML missing inactive account streamer name")
	}

	if len(deps.markCalls) != 1 {
		t.Fatalf("mark calls %+v", deps.markCalls)
	}
	if deps.markCalls[0].id != objectID || !deps.markCalls[0].sentAt.Equal(now) || deps.markCalls[0].ctxErr != nil {
		t.Fatalf("unexpected mark call %+v", deps.markCalls[0])
	}

	starting, ok := deps.findLog("Starting activation reminder sweep")
	if !ok || starting.level != "info" || starting.fields["reminderDays"] != int64(3) || starting.fields["cutoffDate"] != wire.FormatISO(now.AddDate(0, 0, -3)) {
		t.Fatalf("starting log %+v ok=%v", starting, ok)
	}
	found, ok := deps.findLog("Found users needing activation reminder")
	if !ok || found.fields["count"] != 1 {
		t.Fatalf("found log %+v ok=%v", found, ok)
	}
	sentLog, ok := deps.findLog("Sent activation reminder email")
	if !ok || sentLog.fields["userId"] != objectID.Hex() || sentLog.fields["email"] != "user-ñ😀@example.test" {
		t.Fatalf("sent log %+v ok=%v", sentLog, ok)
	}
	completed, ok := deps.findLog("Activation reminder sweep completed")
	if !ok || completed.fields["total"] != 1 || completed.fields["sent"] != 1 || completed.fields["failed"] != 0 || completed.fields["skipped"] != 0 {
		t.Fatalf("completed log %+v ok=%v", completed, ok)
	}
	if _, ok := deps.findLog("Scheduled next activation reminder sweep"); ok {
		t.Fatal("--once pass must not log scheduled next run")
	}
}

func TestSweepFallbacksSkipsAndEnglishDefault(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.users = []map[string]any{
		{
			"_id":      "u1",
			"email":    "",
			"language": "fr",
			"accounts": bson.A{
				bson.M{"name": "Inactivo_ñ😀", "actived": false, "email": "cuenta_ñ😀@example.test"},
			},
		},
		{
			"_id":   "u2",
			"name":  "Name2",
			"email": nil,
			"accounts": bson.A{
				bson.M{"name": "Active", "actived": true, "email": "unused@example.test"},
			},
		},
		{
			"_id":   "u3",
			"email": "third@example.test",
		},
	}
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(context.Background())
	if err != nil {
		t.Fatalf("RunSweep error: %v", err)
	}
	if stats.Total != 3 || stats.Sent != 2 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Fatalf("unexpected stats %+v", stats)
	}
	if len(deps.sendCalls) != 2 {
		t.Fatalf("expected 2 sends, got %+v", deps.sendCalls)
	}
	first := deps.sendCalls[0]
	if first.to != "cuenta_ñ😀@example.test" || first.subject != "One step left: activate your DomDimaBot" {
		t.Fatalf("first send = %+v", first)
	}
	if !strings.Contains(first.html, "Inactivo_ñ😀, your bot isn’t in your chat yet") {
		t.Fatal("first send missing inactive account name fallback")
	}
	encodedFirst := wire.EncodeURIComponent("signed-u1-Inactivo_ñ😀")
	if !strings.Contains(first.html, "https://api.example.test/email/auth?token="+encodedFirst) {
		t.Fatal("first send missing encoded token link")
	}
	second := deps.sendCalls[1]
	if second.to != "third@example.test" {
		t.Fatalf("second send = %+v", second)
	}
	if !strings.Contains(second.html, "Streamer, your bot isn’t in your chat yet") {
		t.Fatal("second send missing Streamer fallback")
	}
	if !strings.Contains(second.html, wire.EncodeURIComponent("signed-u3-")) {
		t.Fatal("second send missing empty-login token link")
	}
	skipLog, ok := deps.findLog("Skipping user with no email")
	if !ok || skipLog.level != "warn" || skipLog.fields["userId"] != "u2" {
		t.Fatalf("skip log %+v ok=%v", skipLog, ok)
	}
}

func TestSweepSendFailureLeavesReminderUnset(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.users = []map[string]any{{"_id": "u1", "email": "u1@example.test"}}
	deps.sendErr = errors.New("provider 422: ñ😀 rejected")
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(context.Background())
	if err != nil {
		t.Fatalf("RunSweep error: %v", err)
	}
	if stats.Failed != 1 || stats.Sent != 0 || len(deps.markCalls) != 0 {
		t.Fatalf("unexpected stats/marks %+v %+v", stats, deps.markCalls)
	}
	warn, ok := deps.findLog("Failed to send activation reminder email")
	if !ok || warn.level != "warn" || warn.fields["userId"] != "u1" ||
		warn.fields["email"] != "u1@example.test" || warn.fields["error"] != "provider 422: ñ😀 rejected" {
		t.Fatalf("failure log %+v ok=%v", warn, ok)
	}
	completed, _ := deps.findLog("Activation reminder sweep completed")
	if completed.fields["failed"] != 1 || completed.fields["sent"] != 0 {
		t.Fatalf("completed log %+v", completed)
	}
	if len(deps.releaseCalls) != 1 {
		t.Fatal("lock must be released after send failure")
	}
}

func TestSweepMarkErrorCountsFailedAndReleasesLock(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.users = []map[string]any{{"_id": "u1", "email": "u1@example.test"}}
	deps.markErr = errors.New("mongo down")
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(context.Background())
	if err != nil {
		t.Fatalf("RunSweep error: %v", err)
	}
	if stats.Sent != 0 || stats.Failed != 1 || len(deps.markCalls) != 1 {
		t.Fatalf("unexpected stats %+v marks %+v", stats, deps.markCalls)
	}
	entry, ok := deps.findLog("Error sending activation reminder")
	if !ok || entry.level != "error" || entry.fields["userId"] != "u1" || entry.fields["error"] != "mongo down" {
		t.Fatalf("mark error log %+v ok=%v", entry, ok)
	}
	if len(deps.releaseCalls) != 1 {
		t.Fatal("lock must be released after mark error")
	}
}

func TestSweepLockContentionSkipsWithoutRelease(t *testing.T) {
	deps := newFakeDeps(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	deps.acquire = false
	deps.users = []map[string]any{{"_id": "u1", "email": "u1@example.test"}}
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(context.Background())
	if err != nil || stats.Total != 0 {
		t.Fatalf("contention returned stats=%+v err=%v", stats, err)
	}
	if len(deps.findCalls) != 0 || len(deps.sendCalls) != 0 || len(deps.releaseCalls) != 0 {
		t.Fatalf("contention must not sweep or release: find=%+v send=%+v release=%+v", deps.findCalls, deps.sendCalls, deps.releaseCalls)
	}
	entry, ok := deps.findLog("Another activation-reminder worker is active. Skipping this run.")
	if !ok || entry.level != "warn" {
		t.Fatalf("contention log %+v ok=%v", entry, ok)
	}
}

func TestSweepLockAcquireAndReleaseErrors(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	acquireErr := errors.New("cache unavailable")
	deps.acquireErr = acquireErr
	svc := NewService(deps, testConfig())
	if _, err := svc.RunSweep(context.Background()); !errors.Is(err, acquireErr) {
		t.Fatalf("acquire error = %v, want %v", err, acquireErr)
	}
	if len(deps.findCalls) != 0 || len(deps.releaseCalls) != 0 {
		t.Fatalf("acquire failure must not sweep/release: %+v %+v", deps.findCalls, deps.releaseCalls)
	}

	deps = newFakeDeps(now)
	releaseErr := errors.New("cache release failed")
	deps.releaseErr = releaseErr
	svc = NewService(deps, testConfig())
	if _, err := svc.RunSweep(context.Background()); !errors.Is(err, releaseErr) {
		t.Fatalf("release error = %v, want %v", err, releaseErr)
	}
	if len(deps.releaseCalls) != 1 || len(deps.findCalls) != 1 {
		t.Fatalf("expected one find and release, got find=%d release=%d", len(deps.findCalls), len(deps.releaseCalls))
	}
}

func TestSweepFindErrorLogsAndReleases(t *testing.T) {
	deps := newFakeDeps(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	deps.findErr = errors.New("mongo query failed")
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(context.Background())
	if err != nil || stats.Total != 0 {
		t.Fatalf("find error returned stats=%+v err=%v", stats, err)
	}
	entry, ok := deps.findLog("Unexpected error during activation reminder sweep")
	if !ok || entry.level != "error" || entry.fields["error"] != "mongo query failed" {
		t.Fatalf("unexpected error log %+v ok=%v", entry, ok)
	}
	if _, ok := entry.fields["durationMs"]; !ok {
		t.Fatal("unexpected error log missing durationMs")
	}
	if len(deps.releaseCalls) != 1 || deps.releaseCalls[0].ctxErr != nil {
		t.Fatalf("release call %+v", deps.releaseCalls)
	}
	if _, ok := deps.findLog("Activation reminder sweep completed"); ok {
		t.Fatal("completed log must not appear after find failure")
	}
}

func TestSweepCancellationUsesFreshReleaseContextAndStopsSending(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	deps := newFakeDeps(now)
	deps.users = []map[string]any{
		{"_id": "u1", "email": "u1@example.test"},
		{"_id": "u2", "email": "u2@example.test"},
	}
	deps.sendFn = func(ctx context.Context, to, subject, html string) error {
		cancel()
		return context.Canceled
	}
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(ctx)
	if err != nil {
		t.Fatalf("canceled sweep error: %v", err)
	}
	if stats.Sent != 0 || stats.Failed != 0 || len(deps.sendCalls) != 1 {
		t.Fatalf("unexpected canceled stats %+v sends %+v", stats, deps.sendCalls)
	}
	if len(deps.releaseCalls) != 1 || deps.releaseCalls[0].ctxErr != nil {
		t.Fatalf("release context must not be canceled: %+v", deps.releaseCalls)
	}
	if _, ok := deps.findLog("Failed to send activation reminder email"); ok {
		t.Fatal("canceled send must not be logged as provider failure")
	}

	// A canceled context during find must not produce an error log either.
	canceledCtx, cancelFind := context.WithCancel(context.Background())
	cancelFind()
	deps = newFakeDeps(now)
	deps.users = []map[string]any{{"_id": "u1", "email": "u1@example.test"}}
	deps.findFn = func(ctx context.Context, cutoff time.Time, limit int64) ([]map[string]any, error) {
		return nil, ctx.Err()
	}
	svc = NewService(deps, testConfig())
	if _, err := svc.RunSweep(canceledCtx); err != nil {
		t.Fatalf("canceled find error: %v", err)
	}
	if _, ok := deps.findLog("Unexpected error during activation reminder sweep"); ok {
		t.Fatal("canceled find must not log unexpected error")
	}
	if len(deps.releaseCalls) != 1 || deps.releaseCalls[0].ctxErr != nil {
		t.Fatalf("release context after canceled find: %+v", deps.releaseCalls)
	}
}

func TestSweepMarksSentWithFreshContextAfterCancel(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.Background())
	deps := newFakeDeps(now)
	deps.users = []map[string]any{
		{"_id": "u1", "email": "u1@example.test"},
		{"_id": "u2", "email": "u2@example.test"},
	}
	deps.sendFn = func(ctx context.Context, to, subject, html string) error {
		cancel()
		return nil
	}
	deps.markFn = func(ctx context.Context, id any, sentAt time.Time) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(ctx)
	if err != nil {
		t.Fatalf("RunSweep error: %v", err)
	}
	if stats.Sent != 1 || len(deps.markCalls) != 1 || deps.markCalls[0].ctxErr != nil {
		t.Fatalf("expected committed email to be marked with fresh context: stats=%+v marks=%+v", stats, deps.markCalls)
	}
	if len(deps.sendCalls) != 1 {
		t.Fatalf("remaining user must not be sent after cancellation: %+v", deps.sendCalls)
	}
}

func TestPassRunOnStartFalseSchedulesMidnightAndOnceAlwaysSweeps(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	deps := newFakeDeps(now)
	deps.users = []map[string]any{{"_id": "u1", "email": "u1@example.test"}}
	cfg := testConfig()
	cfg.RunOnStart = false
	cfg.RunOnce = false
	svc := NewService(deps, cfg)

	result, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("first Pass error: %v", err)
	}
	if result.Events != 0 || len(deps.acquireCalls) != 0 || len(deps.findCalls) != 0 || len(deps.sendCalls) != 0 {
		t.Fatalf("run-on-start false first pass must only schedule: result=%+v acquire=%+v find=%+v", result, deps.acquireCalls, deps.findCalls)
	}
	scheduled, ok := deps.findLog("Scheduled next activation reminder sweep")
	if !ok || scheduled.level != "info" || scheduled.fields["delayMs"] != (12*time.Hour).Milliseconds() ||
		scheduled.fields["nextRunAtUtc"] != "2026-12-18T00:00:00.000Z" {
		t.Fatalf("scheduled log %+v ok=%v", scheduled, ok)
	}

	if _, err := svc.Pass(context.Background()); err != nil {
		t.Fatalf("second Pass error: %v", err)
	}
	if len(deps.acquireCalls) != 1 || len(deps.sendCalls) != 1 {
		t.Fatalf("second pass must sweep: acquire=%d send=%d", len(deps.acquireCalls), len(deps.sendCalls))
	}
	if got := svc.Delay(); got != 12*time.Hour {
		t.Fatalf("Delay = %s, want 12h", got)
	}

	onceDeps := newFakeDeps(now)
	onceDeps.users = []map[string]any{{"_id": "u1", "email": "u1@example.test"}}
	onceCfg := testConfig()
	onceCfg.RunOnStart = false
	onceCfg.RunOnce = true
	onceSvc := NewService(onceDeps, onceCfg)
	if _, err := onceSvc.Pass(context.Background()); err != nil {
		t.Fatalf("once Pass error: %v", err)
	}
	if len(onceDeps.acquireCalls) != 1 || len(onceDeps.sendCalls) != 1 {
		t.Fatalf("once must sweep despite run-on-start false: acquire=%d send=%d", len(onceDeps.acquireCalls), len(onceDeps.sendCalls))
	}
	if _, ok := onceDeps.findLog("Scheduled next activation reminder sweep"); ok {
		t.Fatal("once must not log scheduled next run")
	}
}

func TestSweepNoUsersFoundLogsAndReleases(t *testing.T) {
	deps := newFakeDeps(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	svc := NewService(deps, testConfig())
	stats, err := svc.RunSweep(context.Background())
	if err != nil || stats.Total != 0 {
		t.Fatalf("no users stats=%+v err=%v", stats, err)
	}
	if _, ok := deps.findLog("No users found needing activation reminder"); !ok {
		t.Fatal("missing no-users log")
	}
	if _, ok := deps.findLog("Activation reminder sweep completed"); ok {
		t.Fatal("completed log must not appear when there are no users")
	}
	if len(deps.releaseCalls) != 1 {
		t.Fatal("lock must be released when no users found")
	}
}
