package functions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/roles"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type moderationFakeBackend struct {
	mu sync.Mutex

	now      time.Time
	afterChs []chan time.Time
	randSeq  int
	logs     []string

	channelName string
	users       map[string]moderationUserResult
	moderators  map[string]bool

	roleLookupErr string
	addVIPErr     string
	remVIPErr     string
	addModRes     moderationOpResult
	remModErr     string
	banErr        string
	warnErr       string
	clearErr      string
	getEmoteRes   moderationEmoteSettingsResult
	setEmoteErr   string
	vipUpsertErr  error
	modUpsertErr  error
	permitErr     error
	schedErr      error
	claimErr      error
	requeueErr    error

	effects    []string
	vipRecords []moderationTempVIPRecord
	modRecords []moderationTempModRecord
	permits    []struct {
		channel, login string
		seconds        int
	}
	jobs   map[string]string
	queue  map[string]int64
	timers []struct {
		delay time.Duration
		fn    func(context.Context)
	}
	warnCalls []struct{ channel, userID, reason string }
	banCalls  []struct {
		channel, userID, modID, reason string
		duration                       *int
	}
	onAddMod func(userID string)
}

func newModerationFakeBackend() *moderationFakeBackend {
	return &moderationFakeBackend{
		now:         time.Date(2026, time.June, 15, 12, 0, 0, 0, time.UTC),
		channelName: "StreamerCafé",
		users: map[string]moderationUserResult{
			"fixtureviewer": {Data: &moderationUser{ID: "200", Login: "fixtureviewer", DisplayName: "FixtureViewer"}},
			"badmod":        {Data: &moderationUser{ID: "300", Login: "badmod", DisplayName: "BadMod"}},
			"gooduser":      {Data: &moderationUser{ID: "400", Login: "gooduser", DisplayName: "GoodUser"}},
			"someuser":      {Data: &moderationUser{ID: "500", Login: "someuser", DisplayName: "SomeUser"}},
		},
		moderators: map[string]bool{},
		addModRes:  moderationOpResult{Status: http.StatusOK, Message: "Success"},
		jobs:       map[string]string{},
		queue:      map[string]int64{},
	}
}

func (f *moderationFakeBackend) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *moderationFakeBackend) After(_ time.Duration) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan time.Time, 1)
	f.afterChs = append(f.afterChs, ch)
	return ch
}

func (f *moderationFakeBackend) RandIntN(n int) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.randSeq % n
	f.randSeq++
	return v
}

func (f *moderationFakeBackend) LogInfo(msg string, _ core.Fields) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, "INFO:"+msg)
}

func (f *moderationFakeBackend) LogError(msg string, _ core.Fields) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logs = append(f.logs, "ERROR:"+msg)
}

func (f *moderationFakeBackend) GetChannelName(_ context.Context, _ string) string {
	return f.channelName
}

func (f *moderationFakeBackend) GetUserByLogin(_ context.Context, login string) moderationUserResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	if res, ok := f.users[login]; ok {
		return res
	}
	return moderationUserResult{Error: true, Message: "User not found"}
}

func (f *moderationFakeBackend) AddChannelVIP(_ context.Context, channelID, userID string) moderationOpResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.effects = append(f.effects, "add_vip:"+channelID+":"+userID)
	if f.addVIPErr != "" {
		return moderationOpResult{Error: true, Message: f.addVIPErr, Status: 403}
	}
	return moderationOpResult{Status: http.StatusOK, Message: "Success"}
}

func (f *moderationFakeBackend) RemoveChannelVIP(_ context.Context, channelID, userID string) twitch.RoleResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.effects = append(f.effects, "rem_vip:"+channelID+":"+userID)
	if f.remVIPErr != "" {
		return twitch.RoleResult{Error: true, Message: f.remVIPErr, Status: 403}
	}
	return twitch.RoleResult{Status: http.StatusOK, Message: "Success"}
}

func (f *moderationFakeBackend) AddModerator(_ context.Context, channelID, userID string) moderationOpResult {
	f.mu.Lock()
	f.effects = append(f.effects, "mod:"+userID)
	hook := f.onAddMod
	if f.addModRes.Error || f.addModRes.Status != http.StatusOK {
		res := f.addModRes
		f.mu.Unlock()
		return res
	}
	f.moderators[userID] = true
	f.mu.Unlock()
	if hook != nil {
		hook(userID)
	}
	return moderationOpResult{Status: http.StatusOK, Message: "Success"}
}

func (f *moderationFakeBackend) RemoveChannelModerator(_ context.Context, _ string, userID string) twitch.RoleResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.effects = append(f.effects, "unmod:"+userID)
	if f.remModErr != "" {
		return twitch.RoleResult{Error: true, Message: f.remModErr, Status: 403}
	}
	f.moderators[userID] = false
	return twitch.RoleResult{Status: http.StatusOK, Message: "Moderator removed"}
}

func (f *moderationFakeBackend) IsModeratorByID(_ context.Context, _ string, userID string) moderationModStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.roleLookupErr != "" {
		return moderationModStatus{Error: true, IsModerator: false, Message: f.roleLookupErr}
	}
	return moderationModStatus{Error: false, IsModerator: f.moderators[userID]}
}

func (f *moderationFakeBackend) Ban(_ context.Context, channelID, userID, moderatorID string, duration *int, reason string) moderationOpResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	var durCopy *int
	if duration != nil {
		v := *duration
		durCopy = &v
		f.effects = append(f.effects, "timeout:"+userID+":"+strings.TrimSpace(ast.FormatNumber(float64(v))))
	} else {
		f.effects = append(f.effects, "ban:"+userID)
	}
	f.banCalls = append(f.banCalls, struct {
		channel, userID, modID, reason string
		duration                       *int
	}{channelID, userID, moderatorID, reason, durCopy})
	if f.banErr != "" {
		return moderationOpResult{Error: true, Message: f.banErr, Status: 403}
	}
	return moderationOpResult{Status: http.StatusOK, Message: "Success"}
}

func (f *moderationFakeBackend) WarnUser(_ context.Context, channelID, userID, reason string) moderationOpResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.warnCalls = append(f.warnCalls, struct{ channel, userID, reason string }{channelID, userID, reason})
	if f.warnErr != "" {
		return moderationOpResult{Error: true, Message: f.warnErr, Status: 403}
	}
	return moderationOpResult{Status: http.StatusOK, Message: "Warning issued"}
}

func (f *moderationFakeBackend) ClearChat(_ context.Context, channelID, moderatorID string) moderationOpResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.effects = append(f.effects, "clear:"+channelID+":"+moderatorID)
	if f.clearErr != "" {
		return moderationOpResult{Error: true, Message: f.clearErr, Status: 403}
	}
	return moderationOpResult{Status: http.StatusOK, Message: "Chat cleared"}
}

func (f *moderationFakeBackend) GetOnlyEmotes(_ context.Context, _ string, _ string) moderationEmoteSettingsResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.getEmoteRes
}

func (f *moderationFakeBackend) SetOnlyEmotes(_ context.Context, channelID string, emotes bool, _ string) moderationOpResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	mode := "off"
	if emotes {
		mode = "on"
	}
	f.effects = append(f.effects, "emoteonly:"+channelID+":"+mode)
	if f.setEmoteErr != "" {
		return moderationOpResult{Error: true, Message: f.setEmoteErr, Status: 403}
	}
	return moderationOpResult{Status: http.StatusOK, Message: "Success"}
}

func (f *moderationFakeBackend) UpsertTempVIP(_ context.Context, rec moderationTempVIPRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.vipUpsertErr != nil {
		return f.vipUpsertErr
	}
	f.vipRecords = append(f.vipRecords, rec)
	return nil
}

func (f *moderationFakeBackend) UpsertTempMod(_ context.Context, rec moderationTempModRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.modUpsertErr != nil {
		return f.modUpsertErr
	}
	f.modRecords = append(f.modRecords, rec)
	return nil
}

func (f *moderationFakeBackend) GrantPermit(_ context.Context, channelID string, seconds int, login string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.permitErr != nil {
		return f.permitErr
	}
	f.permits = append(f.permits, struct {
		channel, login string
		seconds        int
	}{channelID, login, seconds})
	return nil
}

func (f *moderationFakeBackend) ScheduleRestoreModerator(_ context.Context, job moderationRestoreJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.schedErr != nil {
		return f.schedErr
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return err
	}
	f.jobs[job.JobID] = string(raw)
	f.queue[job.JobID] = job.ExecuteAt
	return nil
}

func (f *moderationFakeBackend) DueRestoreJobs(_ context.Context, nowMs int64, limit int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	var ids []string
	for id, score := range f.queue {
		if score <= nowMs {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	if len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

func (f *moderationFakeBackend) ClaimRestoreJob(_ context.Context, id string, nowMs int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	score, ok := f.queue[id]
	if !ok || score < 0 || score > nowMs {
		return false, nil
	}
	delete(f.queue, id)
	return true, nil
}

func (f *moderationFakeBackend) GetRestoreJob(_ context.Context, jobID string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.jobs[jobID]
	return raw, ok, nil
}

func (f *moderationFakeBackend) DeleteRestoreJob(_ context.Context, jobID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.jobs, jobID)
	return nil
}

func (f *moderationFakeBackend) RequeueRestoreJob(_ context.Context, job moderationRestoreJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.requeueErr != nil {
		return f.requeueErr
	}
	raw, err := json.Marshal(job)
	if err != nil {
		return err
	}
	f.jobs[job.JobID] = string(raw)
	f.queue[job.JobID] = job.ExecuteAt
	return nil
}

func (f *moderationFakeBackend) ScheduleTimer(_ context.Context, delay time.Duration, fn func(context.Context)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.timers = append(f.timers, struct {
		delay time.Duration
		fn    func(context.Context)
	}{delay, fn})
}

func moderationTestEngine(t *testing.T, fb *moderationFakeBackend) *ast.Engine {
	t.Helper()
	reg := ast.NewRegistry()
	if err := registerModerationWithBackend(reg, fb); err != nil {
		t.Fatalf("registerModerationWithBackend: %v", err)
	}
	if err := registerUser(reg, Deps{}); err != nil {
		t.Fatalf("registerUser: %v", err)
	}
	eng, err := ast.NewEngine(&core.Env{}, ast.Options{Functions: reg})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return eng
}

func moderationEval(t *testing.T, eng *ast.Engine, src string, ec *ast.ExecutionContext) string {
	t.Helper()
	parsed := eng.Parse(src)
	if parsed.Error != "" {
		t.Fatalf("parse %q failed: %s", src, parsed.Error)
	}
	res, err := eng.Evaluate(t.Context(), parsed.AST, ec)
	if err != nil {
		t.Fatalf("evaluate %q failed: %v", src, err)
	}
	return ast.Text(res.Value)
}

func TestModerationRegistrationSideEffectFreeAndMetadata(t *testing.T) {
	reg := ast.NewRegistry()
	if err := registerModeration(reg, Deps{}); err != nil {
		t.Fatalf("registerModeration with empty deps must be side-effect-free: %v", err)
	}

	expected := []struct {
		name        string
		level       int
		aliasOf     string
		destructive bool
		surfaces    []ast.Surface
	}{
		{"warn", 7, "", true, nil},
		{"vip", 7, "add.vip", false, nil},
		{"add.vip", 7, "", false, nil},
		{"channel.add.vip", 7, "add.vip", false, nil},
		{"twitch.add.vip", 7, "add.vip", false, nil},
		{"unvip", 7, "", true, nil},
		{"ban", 7, "", true, nil},
		{"ban.self", 1, "", true, []ast.Surface{ast.SurfaceAction}},
		{"ban.mod", 8, "", true, nil},
		{"mod", 8, "add.mod", false, nil},
		{"add.mod", 8, "", false, nil},
		{"channel.add.mod", 8, "add.mod", false, nil},
		{"twitch.add.mod", 8, "add.mod", false, nil},
		{"unmod", 8, "", true, nil},
		{"permit", 7, "", false, nil},
		{"clear.chat", 7, "", true, nil},
		{"emoteonly", 7, "", false, nil},
	}

	all := reg.All()
	if len(all) != len(expected) {
		t.Fatalf("registered count = %d, want %d", len(all), len(expected))
	}
	for i, want := range expected {
		got := all[i]
		if got.Name != want.name {
			t.Fatalf("entry[%d].Name = %q, want %q", i, got.Name, want.name)
		}
		if got.Metadata == nil {
			t.Fatalf("entry %q missing metadata", want.name)
		}
		if got.Metadata.Category != "moderation" {
			t.Errorf("%s category = %q, want moderation", want.name, got.Metadata.Category)
		}
		if got.Metadata.MinUserLevel != want.level {
			t.Errorf("%s MinUserLevel = %d, want %d", want.name, got.Metadata.MinUserLevel, want.level)
		}
		if got.Metadata.AliasOf != want.aliasOf {
			t.Errorf("%s AliasOf = %q, want %q", want.name, got.Metadata.AliasOf, want.aliasOf)
		}
		if got.Metadata.Destructive != want.destructive {
			t.Errorf("%s Destructive = %v, want %v", want.name, got.Metadata.Destructive, want.destructive)
		}
		if !slices.Equal(got.Metadata.Surfaces, want.surfaces) {
			t.Errorf("%s Surfaces = %v, want %v", want.name, got.Metadata.Surfaces, want.surfaces)
		}
	}
}

func TestModerationWarnMultibyteAndErrors(t *testing.T) {
	fb := newModerationFakeBackend()
	eng := moderationTestEngine(t, fb)
	ec := func(level int) *ast.ExecutionContext {
		ctx := ast.NewExecutionContext()
		ctx.BroadcasterID = "100"
		ctx.UserLevel = level
		return ctx
	}

	// Permission gate rejects viewer before lookup
	if got := moderationEval(t, eng, `$(warn someuser No spoilers)`, ec(1)); !strings.Contains(got, "permission denied") {
		t.Fatalf("expected permission denied, got %q", got)
	}
	if len(fb.warnCalls) != 0 {
		t.Fatalf("warn called despite permission denial")
	}

	// Usage validation
	for _, src := range []string{`$(warn someuser)`, `$(warn someuser "")`, `$(warn @@someuser reason)`} {
		if got := moderationEval(t, eng, src, ec(7)); got != "Usage: $(warn username reason)" {
			t.Fatalf("%s = %q, want Usage", src, got)
		}
	}

	// Native UTF-8 rune count: 500 4-byte emojis = 500 runes (1000 UTF-16 units) MUST succeed!
	reason500 := strings.Repeat("🎵", 500)
	if got := moderationEval(t, eng, `$(warn @SomeUser "`+reason500+`")`, ec(7)); got != "" {
		t.Fatalf("500-rune multibyte warn failed: %q", got)
	}
	if len(fb.warnCalls) != 1 || fb.warnCalls[0].userID != "500" || fb.warnCalls[0].reason != reason500 {
		t.Fatalf("unexpected warn call: %+v", fb.warnCalls)
	}

	// 501 runes must fail
	reason501 := strings.Repeat("🎵", 501)
	if got := moderationEval(t, eng, `$(warn @SomeUser "`+reason501+`")`, ec(7)); got != "warn: reason must be at most 500 characters" {
		t.Fatalf("501-rune warn = %q", got)
	}

	// Missing user and provider failure
	if got := moderationEval(t, eng, `$(warn nobody stop)`, ec(7)); got != "warn: User not found" {
		t.Fatalf("missing user = %q", got)
	}
	fb.warnErr = "Fixture denied"
	if got := moderationEval(t, eng, `$(warn someuser stop)`, ec(7)); got != "warn: Fixture denied" {
		t.Fatalf("provider error = %q", got)
	}
}

func TestModerationBanSelfSecurity(t *testing.T) {
	fb := newModerationFakeBackend()
	eng := moderationTestEngine(t, fb)

	makeSelf := func(mut func(*ast.ExecutionContext)) *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "100"
		ec.UserID = "200"
		ec.UserLogin = "viewer"
		ec.UserLevel = 1
		ec.Authorization = &ast.Authorization{Origin: "llm", Identity: &ast.AuthorizationIdentity{Level: 1}}
		if mut != nil {
			mut(ec)
		}
		return ec
	}

	// Valid timeout & permanent ban
	if got := moderationEval(t, eng, `$(ban.self 600)`, makeSelf(nil)); got != "" {
		t.Fatalf("ban.self 600 = %q", got)
	}
	if got := moderationEval(t, eng, `$(ban.self)`, makeSelf(nil)); got != "" {
		t.Fatalf("ban.self perm = %q", got)
	}
	if len(fb.banCalls) != 2 || fb.banCalls[0].userID != "200" || fb.banCalls[0].modID != twitch.BotAccountID ||
		*fb.banCalls[0].duration != 600 || fb.banCalls[0].reason != "DimaBot AI channel rule violation" ||
		fb.banCalls[1].duration != nil {
		t.Fatalf("unexpected ban.self calls: %+v", fb.banCalls)
	}

	// Reject non-eligible callers without making any ban call
	fb.banCalls = nil
	rejectCases := []func(*ast.ExecutionContext){
		func(e *ast.ExecutionContext) { e.UserID = "" },
		func(e *ast.ExecutionContext) { e.UserID = "notdigits" },
		func(e *ast.ExecutionContext) { e.UserID = "100" },                 // broadcaster
		func(e *ast.ExecutionContext) { e.UserID = twitch.BotAccountID },   // bot itself
		func(e *ast.ExecutionContext) { e.UserLevel = 7 },                  // moderator
		func(e *ast.ExecutionContext) { e.Authorization.Origin = "chat" },  // not llm
		func(e *ast.ExecutionContext) { e.Authorization = nil },            // missing auth
		func(e *ast.ExecutionContext) { e.SkipFunctionPermissions = true }, // authored command
	}
	for i, mut := range rejectCases {
		got := moderationEval(t, eng, `$(ban.self 600)`, makeSelf(mut))
		if got != "Error: self moderation requires a verified non-moderator chat message" {
			t.Errorf("rejectCase[%d] = %q", i, got)
		}
	}

	// Bad durations and extra args
	for _, src := range []string{`$(ban.self 0)`, `$(ban.self 604801)`, `$(ban.self 1.5)`, `$(ban.self abc)`, `$(ban.self 600 otheruser)`} {
		got := moderationEval(t, eng, src, makeSelf(nil))
		if !strings.HasPrefix(got, "Error:") && !strings.HasPrefix(got, "Usage:") {
			t.Errorf("%s = %q", src, got)
		}
	}
	if len(fb.banCalls) != 0 {
		t.Fatalf("expected 0 ban calls on invalid self-mod requests, got %d", len(fb.banCalls))
	}

	// Provider failure surfaced with Error: prefix
	fb.banErr = "Fixture denied"
	if got := moderationEval(t, eng, `$(ban.self 600)`, makeSelf(nil)); got != "Error: Fixture denied" {
		t.Fatalf("ban.self error = %q", got)
	}
}

func TestModerationBanModRoleSecurityAndRestoreRetries(t *testing.T) {
	fb := newModerationFakeBackend()
	eng := moderationTestEngine(t, fb)
	worker := newModerationRestoreWorkerWithBackend(fb)

	makeCtx := func() *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "fixture-channel"
		ec.UserLevel = 10
		ec.EventData = map[string]any{"chatter_user_name": "FixtureViewer"}
		return ec
	}

	// 1. Ordinary viewer with return_mod=true must NEVER be unmodded or granted mod later.
	if got := moderationEval(t, eng, `$(ban.mod $(user) 900 true)`, makeCtx()); got != "" {
		t.Fatalf("viewer ban.mod = %q", got)
	}
	if !slices.Equal(fb.effects, []string{"timeout:200:900"}) || len(fb.queue) != 0 || len(fb.jobs) != 0 {
		t.Fatalf("unexpected viewer effects=%v queue=%v", fb.effects, fb.queue)
	}
	fb.now = fb.now.Add(24 * time.Hour)
	if err := worker.ProcessDue(t.Context()); err != nil {
		t.Fatalf("ProcessDue: %v", err)
	}
	if fb.moderators["200"] {
		t.Fatalf("viewer must never become moderator")
	}

	// 2. Prior moderator restored only after timeout+5s, with retry on temporary failure.
	fb.effects = nil
	fb.moderators["200"] = true
	beforeMs := fb.now.UnixMilli()
	if got := moderationEval(t, eng, `$(ban.mod $(user) 900 true)`, makeCtx()); got != "" {
		t.Fatalf("mod ban.mod = %q", got)
	}
	if !slices.Equal(fb.effects, []string{"unmod:200", "timeout:200:900"}) || fb.moderators["200"] {
		t.Fatalf("unexpected mod effects=%v isMod=%v", fb.effects, fb.moderators["200"])
	}
	if len(fb.queue) != 1 || len(fb.jobs) != 1 {
		t.Fatalf("expected 1 restore job, queue=%d jobs=%d", len(fb.queue), len(fb.jobs))
	}
	for _, score := range fb.queue {
		if score != beforeMs+905000 {
			t.Fatalf("restore executeAt = %d, want %d", score, beforeMs+905000)
		}
	}

	// Not due yet
	if err := worker.ProcessDue(t.Context()); err != nil {
		t.Fatalf("ProcessDue early: %v", err)
	}
	if fb.moderators["200"] {
		t.Fatalf("mod restored before timeout elapsed")
	}

	// Temporary failure on first due attempt -> requeued +30s with attempts=1
	fb.now = fb.now.Add(906 * time.Second)
	fb.addModRes = moderationOpResult{Error: true, Status: 500, Message: "Twitch 500"}
	if err := worker.ProcessDue(t.Context()); err != nil {
		t.Fatalf("ProcessDue fail 1: %v", err)
	}
	if len(fb.queue) != 1 || len(fb.jobs) != 1 {
		t.Fatalf("expected job requeued on failure, queue=%d jobs=%d", len(fb.queue), len(fb.jobs))
	}
	for _, raw := range fb.jobs {
		var job moderationRestoreJob
		if err := json.Unmarshal([]byte(raw), &job); err != nil || job.Attempts != 1 || job.ExecuteAt != fb.now.UnixMilli()+30000 {
			t.Fatalf("unexpected retry job: %s", raw)
		}
	}

	// Succeed on second attempt
	fb.now = fb.now.Add(30 * time.Second)
	fb.addModRes = moderationOpResult{Status: http.StatusOK, Message: "Success"}
	if err := worker.ProcessDue(t.Context()); err != nil {
		t.Fatalf("ProcessDue retry success: %v", err)
	}
	if !fb.moderators["200"] || len(fb.queue) != 0 || len(fb.jobs) != 0 {
		t.Fatalf("expected mod restored and job cleaned: isMod=%v queue=%d jobs=%d", fb.moderators["200"], len(fb.queue), len(fb.jobs))
	}

	// 3. Exhaust 5 retries -> drops job and logs error
	fb.jobs["bad-job"] = `{"jobId":"bad-job","channelID":"fixture-channel","userID":"300","userLogin":"badmod","attempts":4,"executeAt":1}`
	fb.queue["bad-job"] = 1
	fb.addModRes = moderationOpResult{Error: true, Status: 500, Message: "Persistent failure"}
	if err := worker.ProcessDue(t.Context()); err != nil {
		t.Fatalf("ProcessDue max attempts: %v", err)
	}
	if len(fb.queue) != 0 || len(fb.jobs) != 0 {
		t.Fatalf("job should be dropped after 5 attempts")
	}

	// 4. Malformed JSON job cleaned up; already-mod user skipped without addModerator call
	fb.effects = nil
	fb.jobs["corrupt"] = `{bad json`
	fb.queue["corrupt"] = 1
	fb.moderators["300"] = true
	fb.jobs["already"] = `{"jobId":"already","channelID":"fixture-channel","userID":"300","userLogin":"badmod","attempts":0,"executeAt":1}`
	fb.queue["already"] = 1
	if err := worker.ProcessDue(t.Context()); err != nil {
		t.Fatalf("ProcessDue cleanup: %v", err)
	}
	if len(fb.jobs) != 0 || len(fb.effects) != 0 {
		t.Fatalf("expected cleanup with 0 addModerator calls, jobs=%v effects=%v", fb.jobs, fb.effects)
	}

	// 5. Failure at role / unmod / timeout never schedules restore
	fb.addModRes = moderationOpResult{Status: http.StatusOK}
	for _, mode := range []string{"role", "unmod", "timeout"} {
		fb.effects = nil
		fb.moderators["200"] = true
		fb.roleLookupErr, fb.remModErr, fb.banErr = "", "", ""
		switch mode {
		case "role":
			fb.roleLookupErr = "Role lookup failed"
		case "unmod":
			fb.remModErr = "Unmod failed"
		case "timeout":
			fb.banErr = "Timeout failed"
		}
		got := moderationEval(t, eng, `$(ban.mod $(user) 900 true)`, makeCtx())
		if !strings.Contains(strings.ToLower(got), "failed") {
			t.Errorf("mode=%s got=%q, want failure message", mode, got)
		}
		if len(fb.queue) != 0 || len(fb.jobs) != 0 {
			t.Errorf("mode=%s scheduled restore unexpectedly", mode)
		}
	}

	// 6. Schedule failure after timeout returns explicit warning message
	fb.roleLookupErr, fb.remModErr, fb.banErr = "", "", ""
	fb.moderators["200"] = true
	fb.schedErr = errors.New("redis down")
	if got := moderationEval(t, eng, `$(ban.mod $(user) 900 true)`, makeCtx()); got != "Timeout applied, but failed to schedule moderator restore" {
		t.Fatalf("schedule failure = %q", got)
	}

	// 7. Usage validation errors
	fb.schedErr = nil
	for _, src := range []string{
		`$(ban.mod)`,
		`$(ban.mod badmod 0 true)`,
		`$(ban.mod badmod 604801 true)`,
		`$(ban.mod badmod 300 maybe)`,
		`$(ban.mod badmod "" true)`,
	} {
		if got := moderationEval(t, eng, src, makeCtx()); !strings.HasPrefix(got, "Usage error:") {
			t.Errorf("%s = %q, want Usage error", src, got)
		}
	}
}

func TestModerationTempRolesEligibilityAndExpiryCompatibility(t *testing.T) {
	fb := newModerationFakeBackend()
	eng := moderationTestEngine(t, fb)

	makeCtx := func(plan ast.Plan, level int) *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "100"
		ec.UserPlan = plan
		ec.UserLevel = level
		return ec
	}

	// Free plan ignores days (grants permanent VIP/mod, no DB record)
	if got := moderationEval(t, eng, `$(add.vip @GoodUser 7)`, makeCtx(ast.PlanFree, 8)); got != "" {
		t.Fatalf("free vip = %q", got)
	}
	if got := moderationEval(t, eng, `$(add.mod @GoodUser 30)`, makeCtx(ast.PlanFree, 8)); got != "" {
		t.Fatalf("free mod = %q", got)
	}
	if len(fb.vipRecords) != 0 || len(fb.modRecords) != 0 {
		t.Fatalf("free plan must not persist temp role records")
	}

	// Premium/Pro persists temp VIP & temp mod with exact expiry compatible with internal/roles.VIPExpiry
	if got := moderationEval(t, eng, `$(twitch.add.vip @GoodUser 7)`, makeCtx(ast.PlanPremium, 7)); got != "" {
		t.Fatalf("premium vip = %q", got)
	}
	if got := moderationEval(t, eng, `$(channel.add.mod @GoodUser 30)`, makeCtx(ast.PlanPro, 8)); got != "" {
		t.Fatalf("pro mod = %q", got)
	}
	if len(fb.vipRecords) != 1 || fb.vipRecords[0].DurationDays != 7 || fb.vipRecords[0].Channel != "StreamerCafé" {
		t.Fatalf("unexpected vip record: %+v", fb.vipRecords)
	}
	if len(fb.modRecords) != 1 || fb.modRecords[0].DurationDays != 30 {
		t.Fatalf("unexpected mod record: %+v", fb.modRecords)
	}
	// Verify legacy expireDate shape matches internal/roles.VIPExpiry
	expLocal := fb.vipRecords[0].ExpireTimestamp.In(time.Local)
	legacyRow := bson.M{
		"expireDate": bson.M{
			"day":   int32(expLocal.Day()),
			"month": int32(expLocal.Month() - 1),
			"year":  int32(expLocal.Year()),
		},
	}
	parsedExp, ok := roles.VIPExpiry(legacyRow)
	if !ok || parsedExp.Year() != expLocal.Year() || parsedExp.Month() != expLocal.Month() || parsedExp.Day() != expLocal.Day() {
		t.Fatalf("roles.VIPExpiry mismatch: parsed=%v ok=%v want=%v", parsedExp, ok, expLocal)
	}

	// Out-of-range days on paid plan returns exact error
	if got := moderationEval(t, eng, `$(vip gooduser 366)`, makeCtx(ast.PlanPro, 7)); got != "Invalid days value. Days must be between 1 and 365." {
		t.Fatalf("invalid vip days = %q", got)
	}
	if got := moderationEval(t, eng, `$(mod gooduser 0)`, makeCtx(ast.PlanPro, 8)); got != "Invalid days value. Days must be between 1 and 365." {
		t.Fatalf("invalid mod days = %q", got)
	}
}

func TestModerationPermitClearAndEmoteonlyTimers(t *testing.T) {
	fb := newModerationFakeBackend()
	eng := moderationTestEngine(t, fb)

	makeCtx := func(arg string) *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "100"
		ec.UserLevel = 7
		ec.Argument = arg
		return ec
	}

	// Permit variants + fallback to ctx.Argument
	if got := moderationEval(t, eng, `$(permit)`, makeCtx("")); got != "Everyone has been permitted to bypass moderation filters for 60 seconds" {
		t.Fatalf("permit empty = %q", got)
	}
	if got := moderationEval(t, eng, `$(permit)`, makeCtx("@GoodUser 120")); got != "@gooduser has been permitted to bypass moderation filters for 120 seconds" {
		t.Fatalf("permit fallback = %q", got)
	}
	if got := moderationEval(t, eng, `$(permit 601)`, makeCtx("")); got != "Duration must be between 1 and 600 seconds." {
		t.Fatalf("permit out-of-range 1 arg = %q", got)
	}
	if got := moderationEval(t, eng, `$(permit gooduser 601)`, makeCtx("")); got != "Duration must be a number between 1 and 600 seconds." {
		t.Fatalf("permit out-of-range 2 args = %q", got)
	}
	if got := moderationEval(t, eng, `$(permit 120 gooduser)`, makeCtx("")); got != moderationPermitUsage {
		t.Fatalf("permit reversed = %q", got)
	}
	fb.permitErr = errors.New("redis offline")
	if got := moderationEval(t, eng, `$(permit gooduser)`, makeCtx("")); got != "Failed to grant permit" {
		t.Fatalf("permit redis error = %q", got)
	}
	fb.permitErr = nil

	// clear.chat
	if got := moderationEval(t, eng, `$(clear.chat)`, makeCtx("")); got != "" {
		t.Fatalf("clear.chat = %q", got)
	}
	fb.clearErr = "Forbidden"
	if got := moderationEval(t, eng, `$(clear.chat)`, makeCtx("")); got != "Forbidden" {
		t.Fatalf("clear.chat err = %q", got)
	}

	// emoteonly: enabling with duration schedules auto-disable timer; disabling does NOT
	fb.effects = nil
	fb.getEmoteRes = moderationEmoteSettingsResult{Enabled: false}
	if got := moderationEval(t, eng, `$(emoteonly 120)`, makeCtx("")); got != "" {
		t.Fatalf("emoteonly enable = %q", got)
	}
	if len(fb.timers) != 1 || fb.timers[0].delay != 120*time.Second {
		t.Fatalf("expected 120s auto-disable timer, got %+v", fb.timers)
	}
	// Fire timer -> disables emoteonly
	fb.timers[0].fn(t.Context())
	if !slices.Equal(fb.effects, []string{"emoteonly:100:on", "emoteonly:100:off"}) {
		t.Fatalf("emoteonly effects = %v", fb.effects)
	}

	// Already enabled -> toggles off, schedules NO timer
	fb.timers = nil
	fb.effects = nil
	fb.getEmoteRes = moderationEmoteSettingsResult{Enabled: true}
	if got := moderationEval(t, eng, `$(emoteonly 120)`, makeCtx("")); got != "" {
		t.Fatalf("emoteonly disable = %q", got)
	}
	if len(fb.timers) != 0 || !slices.Equal(fb.effects, []string{"emoteonly:100:off"}) {
		t.Fatalf("unexpected disable timers=%d effects=%v", len(fb.timers), fb.effects)
	}
}

func TestModerationRestoreWorkerLoopLifecycle(t *testing.T) {
	fb := newModerationFakeBackend()
	fb.jobs["j1"] = `{"jobId":"j1","channelID":"100","userID":"300","userLogin":"badmod","attempts":0,"executeAt":1}`
	fb.queue["j1"] = 1
	restored := make(chan string, 1)
	fb.onAddMod = func(userID string) {
		restored <- userID
	}

	worker := newModerationRestoreWorkerWithBackend(fb)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	worker.Start(ctx)
	// Calling Start a second time is a no-op
	worker.Start(ctx)

	select {
	case id := <-restored:
		if id != "300" {
			t.Fatalf("restored userID = %q, want 300", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for bootstrap moderator restore")
	}
	cancel()
	worker.Wait()

	fb.mu.Lock()
	isMod := fb.moderators["300"]
	jobCount := len(fb.jobs)
	fb.mu.Unlock()
	if !isMod || jobCount != 0 {
		t.Fatalf("bootstrap pass should have restored mod 300: isMod=%v jobs=%d", isMod, jobCount)
	}
}
