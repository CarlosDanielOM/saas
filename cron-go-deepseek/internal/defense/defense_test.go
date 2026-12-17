package defense

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/platform"
)

var testNow = time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)

func newTestService(t *testing.T, backend *fakeBackend, actions *fakeActions, baseline BaselineProvider, logger *captureLogger) (*Service, *testClock) {
	t.Helper()
	clock := &testClock{now: testNow}
	if backend != nil {
		backend.clock = clock
	}
	if actions == nil {
		actions = newFakeActions()
	}
	if baseline == nil {
		baseline = staticBaseline(nil)
	}
	var serviceLogger platform.Logger
	if logger != nil {
		serviceLogger = logger
	}
	return NewService(backend, actions, baseline, serviceLogger, clock, DefaultProcessingConfig()), clock
}

type staticBaselineFunc func(channelID string) (*float64, error)

func (f staticBaselineFunc) DefenseAttackThreshold(_ context.Context, channelID string) (*float64, error) {
	return f(channelID)
}

func staticBaseline(value *float64) BaselineProvider {
	return staticBaselineFunc(func(string) (*float64, error) { return value, nil })
}

func ptrFloat(value float64) *float64 { return &value }

func TestFollowSummaryMessageEnglishSpanishAndAttack(t *testing.T) {
	if got := FollowSummaryMessage(1, "en", nil); got != "1 additional follow was received while announcements were paused. Thanks for following!" {
		t.Fatalf("singular en = %q", got)
	}
	if got := FollowSummaryMessage(10, "en", nil); got != "10 additional follows were received while announcements were paused. Thanks for following!" {
		t.Fatalf("plural en = %q", got)
	}
	if got := FollowSummaryMessage(4900, "en", nil); !strings.HasPrefix(got, "4,900 additional follows") {
		t.Fatalf("grouped en = %q", got)
	}
	if got := FollowSummaryMessage(1, "es", nil); got != "Recibimos 1 follow adicional mientras los anuncios estaban en pausa. ¡Gracias por seguir el canal!" {
		t.Fatalf("singular es = %q", got)
	}
	if got := FollowSummaryMessage(10, "es", nil); !strings.HasPrefix(got, "Recibimos 10 follows adicionales") || !utf8.ValidString(got) {
		t.Fatalf("plural es = %q", got)
	}
	if got := FollowSummaryMessage(4900, "en", &SummaryOutcome{Banned: 125, Pending: 4775}); got != "Attack: 4,900 follow announcements blocked; 125 accounts banned so far. 4,775 bans queued." {
		t.Fatalf("attack en = %q", got)
	}
	if got := FollowSummaryMessage(20, "es", &SummaryOutcome{Banned: 4, Pending: 16}); !strings.Contains(got, "4 cuentas baneadas hasta ahora. 16 bans en cola.") || !utf8.ValidString(got) {
		t.Fatalf("attack es = %q", got)
	}
	if got := formatSummaryCount(4900, LanguageSpanish); got != "4900" {
		t.Fatalf("es 4 digits = %q", got)
	}
	if got := formatSummaryCount(12345, LanguageSpanish); got != "12.345" {
		t.Fatalf("es 5 digits = %q", got)
	}
	if got := formatSummaryCount(4900, LanguageEnglish); got != "4,900" {
		t.Fatalf("en 4 digits = %q", got)
	}
}

func TestNormalizeSettingsAndCachedDisabled(t *testing.T) {
	raw := map[string]any{
		"channel":                "Canal Ñandú 😀",
		"enabled":                false,
		"silentThresholdX":       2.6,
		"silentWindowYSeconds":   "5",
		"protectionThresholdB":   0,
		"attackThreshold":        nil,
		"silentDurationSeconds":  nil,
		"baselineFollowsPerHour": 12.5,
		"language":               "es",
		"settingsVersion":        3,
	}
	settings := NormalizeSettings("ch-ñ", "fallback", raw)
	if settings.ChannelID != "ch-ñ" || settings.Channel != "Canal Ñandú 😀" {
		t.Fatalf("channel fields = %+v", settings)
	}
	if settings.Enabled || !settings.SilentModeEnabled || !settings.ProtectionModeEnabled || !settings.AttackModeEnabled {
		t.Fatalf("boolean defaults = %+v", settings)
	}
	if settings.SilentThresholdX != 3 || settings.SilentWindowYSeconds != 5 || settings.ProtectionThresholdB != 100 {
		t.Fatalf("numeric normalization = %+v", settings)
	}
	if settings.AttackThreshold != nil || settings.SilentDurationSeconds != 60 {
		t.Fatalf("nullable/default fields = %+v", settings)
	}
	if settings.BaselineFollowsPerHour == nil || *settings.BaselineFollowsPerHour != 12.5 {
		t.Fatalf("baseline = %+v", settings.BaselineFollowsPerHour)
	}
	if settings.Language != "es" || settings.SettingsVersion != 3 {
		t.Fatalf("language/version = %+v", settings)
	}
	defaults := NormalizeSettings("ch", "Fallback", nil)
	if defaults.Channel != "Fallback" || defaults.Language != "en" || defaults.SilentThresholdX != 10 ||
		defaults.ProtectionThresholdB != 100 || defaults.SilentDurationSeconds != 60 || !defaults.Enabled {
		t.Fatalf("defaults = %+v", defaults)
	}
	threshold := NormalizeSettings("ch", "", map[string]any{"attackThreshold": 10.4})
	if threshold.AttackThreshold == nil || *threshold.AttackThreshold != 10 {
		t.Fatalf("threshold rounding = %+v", threshold.AttackThreshold)
	}
	if !IsDisabledInCachedSettings(`{"enabled":false}`) ||
		IsDisabledInCachedSettings(`{"enabled":true}`) ||
		IsDisabledInCachedSettings(`{"enabled":"false"}`) ||
		IsDisabledInCachedSettings(`not-json`) {
		t.Fatalf("cached disabled parsing mismatch")
	}
}

func TestProcessFollowDefenseQueueDiscardRetryAndLogging(t *testing.T) {
	backend := newFakeBackend(nil)
	actions := newFakeActions()
	logger := &captureLogger{}
	service, _ := newTestService(t, backend, actions, nil, logger)
	backend.settingsFn = func(channelID, _ string) (RuntimeSettings, error) {
		if channelID == "ch-fail-ñ" {
			return RuntimeSettings{}, errors.New("settings database unavailable")
		}
		return RuntimeSettings{ChannelID: channelID, Enabled: false}, nil
	}
	backend.queueDue = []string{"missing", "invalid", "unknown", "follow-ok", "follow-fail"}
	backend.queueData = map[string]string{
		"invalid":     "{not-json",
		"unknown":     `{"type":"mystery","payload":{"channelID":"Canal"}}`,
		"follow-ok":   `{"type":"follow","payload":{"eventID":"e1","channelID":"ch-ok","channelLogin":"ok","channelName":"Canal","followerID":"1","followerLogin":"viewer","followerName":"Viewer","followedAt":"2026-09-14T11:59:59.000Z","receivedAt":1}}`,
		"follow-fail": `{"type":"follow","payload":{"eventID":"e2","channelID":"ch-fail-ñ","followerID":"2","followerLogin":"v","followerName":"V","followedAt":"2026-09-14T11:59:59.000Z","receivedAt":1}}`,
	}
	processed, err := service.ProcessFollowDefenseQueue(context.Background())
	if err != nil {
		t.Fatalf("queue error: %v", err)
	}
	if processed != 2 {
		t.Fatalf("processed = %d, want 2", processed)
	}
	if len(backend.queueRemoves) != 1 || backend.queueRemoves[0] != "missing" {
		t.Fatalf("removes = %v", backend.queueRemoves)
	}
	if len(backend.queueAcks) != 3 {
		t.Fatalf("acks = %v", backend.queueAcks)
	}
	retryAt, ok := backend.queueRetry["follow-fail"]
	if !ok || retryAt != testNow.UnixMilli()+5000 {
		t.Fatalf("retry = %v", backend.queueRetry)
	}
	var errorLog *logEntry
	for i := range logger.logs {
		if logger.logs[i].level == platform.LogLevelError {
			errorLog = &logger.logs[i]
		}
	}
	if errorLog == nil {
		t.Fatalf("missing error log: %+v", logger.logs)
	}
	if errorLog.fields["function"] != "processFollowDefenseQueue.event" ||
		errorLog.fields["eventID"] != "follow-fail" ||
		errorLog.fields["eventType"] != "follow" ||
		!strings.Contains(errorLog.fields["error"].(string), "settings database unavailable") {
		t.Fatalf("error fields = %+v", errorLog.fields)
	}
	if errorLog.opt.ChannelID != "ch-fail-ñ" || !utf8.ValidString(errorLog.opt.ChannelID) {
		t.Fatalf("error channel = %q", errorLog.opt.ChannelID)
	}
}

func TestProcessDurableFollowReceiptsExpiryAndMultibyte(t *testing.T) {
	backend := newFakeBackend(nil)
	actions := newFakeActions()
	service, clock := newTestService(t, backend, actions, nil, nil)
	backend.settings["ch-ñ"] = RuntimeSettings{
		ChannelID: "ch-ñ", Channel: "Canal Ñandú 😀", Enabled: true,
		SilentModeEnabled: false, ProtectionModeEnabled: false, AttackModeEnabled: false,
		SilentThresholdX: 10, SilentWindowYSeconds: 5, ProtectionThresholdB: 100,
		SilentDurationSeconds: 60, Language: "es", SettingsVersion: 1,
	}
	follow := FollowPayload{
		EventID: "evt-ñ-😀", ChannelID: "ch-ñ", ChannelLogin: "canal", ChannelName: "Canal Ñandú 😀",
		FollowerID: "user-ñ", FollowerLogin: "login-ñ", FollowerName: "Ñandú 😀",
		FollowedAt: testNow.Add(-1500 * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z"),
		ReceivedAt: testNow.Add(-1000 * time.Millisecond).UnixMilli(),
	}
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), follow); err != nil {
		t.Fatalf("process durable: %v", err)
	}
	if len(backend.recordRaidFollowCalls) != 1 || backend.recordRaidFollowCalls[0].FollowerName != "Ñandú 😀" {
		t.Fatalf("raid follow calls = %+v", backend.recordRaidFollowCalls)
	}
	saved := backend.payloads["ch-ñ"][follow.EventID]
	if saved.FollowerName != "Ñandú 😀" || saved.ModerationExpiresAt == nil {
		t.Fatalf("saved payload = %+v", saved)
	}
	wantExpiry := testNow.Add(-1500*time.Millisecond).UnixMilli() + MaxEventAgeMs
	if *saved.ModerationExpiresAt != wantExpiry {
		t.Fatalf("moderation expiry = %d, want %d", *saved.ModerationExpiresAt, wantExpiry)
	}
	if score := backend.recent["ch-ñ"][follow.EventID]; score != testNow.Add(-1500*time.Millisecond).UnixMilli() {
		t.Fatalf("recent score = %d", score)
	}
	if len(backend.marks) != 1 || backend.marks[0] != "ch-ñ|"+follow.EventID {
		t.Fatalf("marks = %v", backend.marks)
	}

	// Replaying the same stable event does not process or rewrite state.
	before := len(backend.recordRaidFollowCalls)
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), follow); err != nil {
		t.Fatalf("replay durable: %v", err)
	}
	if len(backend.recordRaidFollowCalls) != before+1 {
		t.Fatalf("recordRaidFollow replay calls = %d", len(backend.recordRaidFollowCalls))
	}
	if len(backend.marks) != 1 {
		t.Fatalf("replay marked again: %v", backend.marks)
	}

	// Future occurrences return before any cache or raid writes.
	backend.recordRaidFollowCalls = nil
	future := follow
	future.EventID = "future"
	future.FollowedAt = testNow.Add(2 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z")
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), future); err != nil {
		t.Fatalf("future: %v", err)
	}
	if len(backend.recordRaidFollowCalls) != 0 {
		t.Fatalf("future touched raid storage")
	}

	// A stale occurrence records raid membership but performs no detection or receipt.
	backend.recordRaidFollowCalls = nil
	stale := follow
	stale.EventID = "stale"
	stale.FollowedAt = testNow.Add(-MaxEventAgeMs * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), stale); err != nil {
		t.Fatalf("stale: %v", err)
	}
	if len(backend.recordRaidFollowCalls) != 1 {
		t.Fatalf("stale raid call count = %d", len(backend.recordRaidFollowCalls))
	}
	if _, ok := backend.payloads["ch-ñ"]["stale"]; ok {
		t.Fatalf("stale payload was saved")
	}

	// Invalid identity/date is rejected before any I/O.
	backend.recordRaidFollowCalls = nil
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), FollowPayload{FollowedAt: "bad"}); err == nil || !strings.Contains(err.Error(), "Invalid durable follow identity") {
		t.Fatalf("invalid identity error = %v", err)
	}
	if len(backend.recordRaidFollowCalls) != 0 {
		t.Fatalf("invalid identity touched raid storage")
	}

	// Receipt and save errors propagate without a completion mark.
	backend.completedErr = errors.New("cache unavailable")
	clock.now = testNow
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), future); err != nil {
		t.Fatalf("future error = %v", err)
	}
	valid := follow
	valid.EventID = "error-case"
	valid.FollowedAt = testNow.Add(-1000 * time.Millisecond).UTC().Format("2006-01-02T15:04:05.000Z")
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), valid); err == nil || !strings.Contains(err.Error(), "cache unavailable") {
		t.Fatalf("receipt error = %v", err)
	}
	backend.completedErr = nil
	if _, ok := backend.payloads["ch-ñ"]["error-case"]; ok {
		t.Fatalf("receipt error still saved payload")
	}
}

func TestFollowEscalationSilentProtectionAttackAndFreshFollow(t *testing.T) {
	backend := newFakeBackend(nil)
	actions := newFakeActions()
	logger := &captureLogger{}
	service, _ := newTestService(t, backend, actions, staticBaseline(nil), logger)
	channel := "ch-ñ"
	backend.settings[channel] = RuntimeSettings{
		ChannelID: channel, Channel: "Canal Ñandú 😀", Enabled: true,
		SilentModeEnabled: true, ProtectionModeEnabled: true, AttackModeEnabled: true,
		SilentThresholdX: 2, SilentWindowYSeconds: 5, ProtectionThresholdB: 4,
		AttackThreshold: ptrInt64(6), SilentDurationSeconds: 3, Language: "en", SettingsVersion: 1,
	}
	clockNow := testNow
	follow := func(i int) FollowPayload {
		id := "evt-" + string(rune('0'+i))
		return FollowPayload{
			EventID: id, ChannelID: channel, ChannelLogin: "canal", ChannelName: "Canal Ñandú 😀",
			FollowerID: "user-" + id, FollowerLogin: "login-" + id, FollowerName: "Ñandú 😀 " + id,
			FollowedAt: clockNow.UTC().Format("2006-01-02T15:04:05.000Z"),
			ReceivedAt: clockNow.UnixMilli(),
		}
	}
	for i := 1; i <= 6; i++ {
		if err := service.ProcessDurableFollowDefenseFollow(context.Background(), follow(i)); err != nil {
			t.Fatalf("follow %d: %v", i, err)
		}
		if i == 2 {
			state := backend.stateForChannel(channel)
			if state == nil || state.Mode != "silent" || state.ExpiresAt != testNow.Add(3*time.Second).UnixMilli() {
				t.Fatalf("silent state = %+v", state)
			}
		}
		if i == 4 {
			state := backend.stateForChannel(channel)
			if state == nil || state.Mode != "protection" {
				t.Fatalf("protection state = %+v", state)
			}
		}
	}
	state := backend.stateForChannel(channel)
	if state == nil || state.Mode != "attack" || state.TriggerEventID != "evt-6" {
		t.Fatalf("attack state = %+v", state)
	}
	if len(actions.announcementLog) != 2 {
		t.Fatalf("announcements = %v", actions.announcementLog)
	}
	if actions.announcementLog[0] != defenseMessages["en"]["protection"] || actions.announcementLog[1] != defenseMessages["en"]["attack"] {
		t.Fatalf("announcement messages = %v", actions.announcementLog)
	}
	if len(actions.bans) != 6 {
		t.Fatalf("attack bans = %d, want 6", len(actions.bans))
	}
	// A fresh follow during attack is banned directly and does not repeat the announcement.
	if err := service.ProcessDurableFollowDefenseFollow(context.Background(), follow(7)); err != nil {
		t.Fatalf("follow 7: %v", err)
	}
	if len(actions.bans) != 7 {
		t.Fatalf("bans after fresh follow = %d, want 7", len(actions.bans))
	}
	if len(actions.announcementLog) != 2 {
		t.Fatalf("announcements after follow = %v", actions.announcementLog)
	}
}

func TestExpireFollowDefenseModesPersistsResetsAndRetainsOnError(t *testing.T) {
	backend := newFakeBackend(nil)
	actions := newFakeActions()
	logger := &captureLogger{}
	service, _ := newTestService(t, backend, actions, nil, logger)
	channel := "ch-expire"
	expired := &FollowDefenseState{
		Mode: "attack", ChannelID: channel, ChannelLogin: "canal", ChannelName: "Canal",
		ModeStartedAt:  testNow.Add(-10 * time.Second).UnixMilli(),
		BurstStartedAt: testNow.Add(-10 * time.Second).UnixMilli(),
		ExpiresAt:      testNow.Add(-1 * time.Second).UnixMilli(),
		TriggeredBy:    "threshold", LastTransitionReason: "test",
		LastUpdatedAt: testNow.UnixMilli(), Version: "v1",
	}
	backend.storeState(channel, expired)
	expiredCount, err := service.ExpireFollowDefenseModes(context.Background())
	if err != nil || expiredCount != 1 {
		t.Fatalf("expire = %d, %v", expiredCount, err)
	}
	if backend.stateForChannel(channel) != nil || len(backend.active) != 0 {
		t.Fatalf("expired state retained")
	}

	// Reset failure logs a warning and retains the state/index for the next tick.
	backend.storeState(channel, expired)
	backend.projectErr = func(mutation StateMutation) error {
		if mutation.Type == "reset" {
			return errors.New("reset write failed")
		}
		return nil
	}
	expiredCount, err = service.ExpireFollowDefenseModes(context.Background())
	if err != nil || expiredCount != 0 {
		t.Fatalf("reset error expire = %d, %v", expiredCount, err)
	}
	if backend.stateForChannel(channel) == nil {
		t.Fatalf("reset error lost state")
	}
	foundWarn := false
	for _, entry := range logger.logs {
		if entry.level == platform.LogLevelWarn && entry.fields["function"] == "expireFollowDefenseModes" &&
			entry.fields["channelID"] == channel && strings.Contains(entry.fields["error"].(string), "reset write failed") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("missing expiry warning: %+v", logger.logs)
	}
}

func TestExpireFollowDefenseModesCreatesHateRaidLogOnce(t *testing.T) {
	backend := newFakeBackend(nil)
	actions := newFakeActions()
	service, _ := newTestService(t, backend, actions, nil, nil)
	channel := "ch-raid"
	expired := &FollowDefenseState{
		Mode: "attack", ChannelID: channel, ChannelLogin: "canal", ChannelName: "Canal",
		ModeStartedAt:  testNow.Add(-10 * time.Second).UnixMilli(),
		BurstStartedAt: testNow.Add(-10 * time.Second).UnixMilli(),
		ExpiresAt:      testNow.Add(-1 * time.Second).UnixMilli(),
		TriggeredBy:    "manual", LastTransitionReason: "manual_attack_command",
		LastUpdatedAt: testNow.UnixMilli(), Version: "raid-v1",
	}
	backend.storeState(channel, expired)
	backend.raidMarkers[channel] = &RaidMarker{
		ChannelID: channel, RaiderChannelID: "raider-ñ", RaiderChannelLogin: "raider",
		RaiderChannelName: "Raider 😀", RaidViewers: 10,
		CreatedAt: testNow.Add(-120 * time.Second).UnixMilli(),
		ExpiresAt: testNow.Add(300 * time.Second).UnixMilli(),
	}
	follow := FollowPayload{
		EventID: "tracked-ñ", ChannelID: channel, FollowerID: "user-ñ",
		FollowerLogin: "login", FollowerName: "Ñandú 😀",
		FollowedAt: testNow.Add(-2 * time.Second).UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	backend.payloads[channel] = map[string]FollowPayload{follow.EventID: follow}
	backend.tracked[channel] = map[string]int64{follow.EventID: testNow.Add(-2 * time.Second).UnixMilli()}
	if _, err := service.ExpireFollowDefenseModes(context.Background()); err != nil {
		t.Fatalf("expire: %v", err)
	}
	if len(backend.attackLogs) != 1 {
		t.Fatalf("attack logs = %d", len(backend.attackLogs))
	}
	var saved *AttackLog
	for _, log := range backend.attackLogs {
		saved = log
	}
	if saved == nil || !saved.IsHateRaid || !saved.IsRaid || saved.RaidInfo == nil || saved.RaidInfo.RaiderChannelID != "raider-ñ" {
		t.Fatalf("saved log = %+v", saved)
	}
	if len(saved.TrackedFollows) != 1 || saved.TrackedFollows[0].FollowerName != "Ñandú 😀" {
		t.Fatalf("tracked follows = %+v", saved.TrackedFollows)
	}
	if len(backend.sourceCalls) != 1 || backend.sourceCalls[0] != channel {
		t.Fatalf("source calls = %v", backend.sourceCalls)
	}
	// Replaying the same state reuses the saved log and source receipt; one source call per retry until reset succeeds.
	backend.storeState(channel, expired)
	backend.projectErr = func(mutation StateMutation) error {
		if mutation.Type == "reset" {
			return errors.New("temporary reset failure")
		}
		return nil
	}
	if _, err := service.ExpireFollowDefenseModes(context.Background()); err != nil {
		t.Fatalf("expire retry: %v", err)
	}
	if len(backend.attackLogs) != 1 || len(backend.sourceCalls) != 2 {
		t.Fatalf("retry logs=%d sourceCalls=%d", len(backend.attackLogs), len(backend.sourceCalls))
	}
}

func TestPendingSummariesSpanishOutcomeErrorsAndCleanup(t *testing.T) {
	backend := newFakeBackend(nil)
	actions := newFakeActions()
	logger := &captureLogger{}
	service, _ := newTestService(t, backend, actions, nil, logger)
	channel := "Canal-Ñ"
	backend.summaryDue = []string{channel}
	backend.summaries[channel] = &StoredSummary{ID: "sum-ñ", Count: 1, NotBefore: testNow.Add(-time.Second).UnixMilli()}
	backend.preferences[channel] = SummaryPreferences{Enabled: true, Language: "es"}
	sent, err := service.SendPendingFollowDefenseSummaries(context.Background())
	if err != nil || sent != 1 {
		t.Fatalf("send summary = %d, %v", sent, err)
	}
	if len(backend.sentMessages) != 1 || backend.sentMessages[0] != "Recibimos 1 follow adicional mientras los anuncios estaban en pausa. ¡Gracias por seguir el canal!" {
		t.Fatalf("sent messages = %v", backend.sentMessages)
	}
	if len(backend.finalized) != 1 || !backend.finalized[0].acked || backend.finalized[0].token == "" || backend.finalized[0].summaryID != "sum-ñ" {
		t.Fatalf("finalized = %+v", backend.finalized)
	}
	if backend.summaryLocks[channel] != "" {
		t.Fatalf("summary lock not released")
	}

	// Provider failure records a failed batch outcome in service tests and cleans up the lease with backoff.
	backend.summaryDue = []string{channel}
	backend.summaries[channel] = &StoredSummary{ID: "sum-err", Count: 2, NotBefore: testNow.Add(-time.Second).UnixMilli()}
	backend.sendResult = ChatResult{Error: true}
	backend.finalized = nil
	backend.sentMessages = nil
	sent, err = service.SendPendingFollowDefenseSummaries(context.Background())
	if err != nil || sent != 0 {
		t.Fatalf("failed send summary = %d, %v", sent, err)
	}
	if len(backend.finalized) != 1 || backend.finalized[0].acked {
		t.Fatalf("failed finalize = %+v", backend.finalized)
	}
	if backend.summaries[channel].Count != 2 {
		t.Fatalf("failed summary count = %+v", backend.summaries[channel])
	}

	// A send error still runs the finalize cleanup and propagates the error.
	backend.sendErr = errors.New("twitch provider down")
	backend.finalized = nil
	sent, err = service.SendPendingFollowDefenseSummaries(context.Background())
	if err == nil || !strings.Contains(err.Error(), "twitch provider down") || sent != 0 {
		t.Fatalf("send error = %d, %v", sent, err)
	}
	if len(backend.finalized) != 1 || backend.finalized[0].acked {
		t.Fatalf("send error finalize = %+v", backend.finalized)
	}
	backend.sendErr = nil
	backend.sendResult = ChatResult{}

	// Preferences failure never claims the summary.
	backend.preferencesErr = errors.New("preferences unavailable")
	backend.finalized = nil
	if _, err := service.SendPendingFollowDefenseSummaries(context.Background()); err == nil || !strings.Contains(err.Error(), "preferences unavailable") {
		t.Fatalf("preferences error = %v", err)
	}
	if len(backend.finalized) != 0 {
		t.Fatalf("preferences error finalized = %+v", backend.finalized)
	}
	backend.preferencesErr = nil

	// Disabled preferences subtract the snapshot without sending chat.
	backend.preferences[channel] = SummaryPreferences{Enabled: false, Language: "en"}
	backend.finalized = nil
	backend.sentMessages = nil
	sent, err = service.SendPendingFollowDefenseSummaries(context.Background())
	if err != nil || sent != 0 || len(backend.sentMessages) != 0 {
		t.Fatalf("disabled summary = %d, %q, %v", sent, backend.sentMessages, err)
	}
	if len(backend.finalized) != 1 || !backend.finalized[0].acked {
		t.Fatalf("disabled finalize = %+v", backend.finalized)
	}

	// Attack summaries include durable outcome counts and fallback start/end bounds.
	channelAttack := "Canal-Ataque-😀"
	backend.summaryDue = []string{channelAttack}
	startTime := testNow.Add(-30 * time.Second).UnixMilli()
	endTime := testNow.Add(-time.Second).UnixMilli()
	backend.summaries[channelAttack] = &StoredSummary{
		ID: "attack-1", Count: 4900, NotBefore: endTime, Attack: true,
		StartedAt: &startTime, LastAt: &endTime,
	}
	backend.preferences[channelAttack] = SummaryPreferences{Enabled: true, Language: "en"}
	backend.outcomes[channelAttack] = SummaryOutcome{Banned: 125, Pending: 4775}
	backend.sentMessages = nil
	sent, err = service.SendPendingFollowDefenseSummaries(context.Background())
	if err != nil || sent != 1 {
		t.Fatalf("attack summary = %d, %v", sent, err)
	}
	if len(backend.sentMessages) != 1 || backend.sentMessages[0] != "Attack: 4,900 follow announcements blocked; 125 accounts banned so far. 4,775 bans queued." {
		t.Fatalf("attack message = %v", backend.sentMessages)
	}

	// Outcomes errors still finalize with backoff and propagate.
	backend.outcomesErr = errors.New("aggregate timeout")
	backend.summaries[channelAttack] = &StoredSummary{
		ID: "attack-2", Count: 4900, NotBefore: endTime, Attack: true,
		StartedAt: &startTime, LastAt: &endTime,
	}
	backend.summaryDue = []string{channelAttack}
	backend.summaries[channelAttack].NotBefore = testNow.Add(-time.Second).UnixMilli()
	backend.finalized = nil
	if _, err := service.SendPendingFollowDefenseSummaries(context.Background()); err == nil || !strings.Contains(err.Error(), "aggregate timeout") {
		t.Fatalf("outcome error = %v", err)
	}
	if len(backend.finalized) != 1 || backend.finalized[0].acked {
		t.Fatalf("outcome error finalize = %+v", backend.finalized)
	}
}

func TestSuppressionAndLegacyStateCheck(t *testing.T) {
	backend := newFakeBackend(nil)
	actions := newFakeActions()
	service, _ := newTestService(t, backend, actions, nil, nil)
	channel := "Canal-ñ"
	backend.cachedState[channel] = &FollowDefenseState{Mode: "silent", ExpiresAt: testNow.Add(time.Minute).UnixMilli()}
	suppressed, err := service.ShouldSuppressFollowAlerts(context.Background(), channel, "event-😀")
	if err != nil || !suppressed {
		t.Fatalf("suppress with receipt = %v, %v", suppressed, err)
	}
	suppressed, err = service.ShouldSuppressFollowAlerts(context.Background(), channel, "event-😀")
	if err != nil || !suppressed || backend.summaries[channel].Count != 1 {
		t.Fatalf("replay suppression = %v, %v count=%+v", suppressed, err, backend.summaries[channel])
	}
	active, err := service.ShouldSuppressFollowAlerts(context.Background(), channel, "")
	if err != nil || !active {
		t.Fatalf("active no-event suppression = %v, %v", active, err)
	}
	backend.cachedState[channel] = &FollowDefenseState{Mode: "normal", ExpiresAt: testNow.Add(time.Minute).UnixMilli()}
	active, _ = service.ShouldSuppressFollowAlerts(context.Background(), channel, "")
	if active {
		t.Fatalf("normal mode suppressed")
	}
	backend.cachedState[channel] = &FollowDefenseState{Mode: "protection", ExpiresAt: testNow.Add(-time.Second).UnixMilli()}
	active, _ = service.ShouldSuppressFollowAlerts(context.Background(), channel, "")
	if active {
		t.Fatalf("expired mode suppressed")
	}
	backend.cachedState[channel] = &FollowDefenseState{Mode: "attack", ExpiresAt: testNow.Add(time.Minute).UnixMilli()}
	backend.cachedDisabled[channel] = true
	active, _ = service.ShouldSuppressFollowAlerts(context.Background(), channel, "")
	if active {
		t.Fatalf("disabled settings suppressed")
	}
}

type fakeEventDeps struct {
	streamer      bool
	streamerErr   error
	streamerCalls int
	follows       []FollowPayload
	followErr     error
	markers       []RaidMarker
	markerErr     error
}

func (d *fakeEventDeps) GetStreamer(_ context.Context, _ string) (bool, error) {
	d.streamerCalls++
	return d.streamer, d.streamerErr
}
func (d *fakeEventDeps) ProcessFollow(_ context.Context, follow FollowPayload) error {
	d.follows = append(d.follows, follow)
	return d.followErr
}
func (d *fakeEventDeps) SetRaidMarker(_ context.Context, marker RaidMarker) error {
	d.markers = append(d.markers, marker)
	return d.markerErr
}

func TestApplyFollowDefenseDomainEventGuardsFollowAndRaid(t *testing.T) {
	occurredAt := time.Date(2026, 9, 5, 10, 0, 0, 123000000, time.UTC)
	journaledAt := occurredAt.Add(time.Second)
	payload := map[string]any{"event": map[string]any{
		"user_id": "follower-ñ", "user_login": "viewer-ñ", "user_name": "Ñandú 😀",
		"broadcaster_user_login": "canal-ñ", "broadcaster_user_name": "Canal Ñandú 😀",
		"from_broadcaster_user_id": "raider-😀", "from_broadcaster_user_login": "raider",
		"from_broadcaster_user_name": "Raider 😀", "to_broadcaster_user_login": "canal",
		"to_broadcaster_user_name": "Canal", "viewers": 20,
	}}
	event := DomainEventInput{
		Source: "twitch-eventsub", Topic: "channel", Type: "channel.follow.received",
		ChannelID: "channel-ñ", EventKey: "event-key-ñ", SchemaVersion: 1,
		OccurredAt: occurredAt, JournaledAt: journaledAt,
		Metadata: map[string]any{"durableDefenseHandled": true}, Payload: payload,
	}
	deps := &fakeEventDeps{streamer: true}
	if err := ApplyFollowDefenseDomainEvent(context.Background(), event, deps); err != nil {
		t.Fatalf("apply follow: %v", err)
	}
	if len(deps.follows) != 1 {
		t.Fatalf("follow effects = %+v", deps.follows)
	}
	follow := deps.follows[0]
	if follow.EventID != "event-key-ñ" || follow.ChannelID != "channel-ñ" ||
		follow.FollowerID != "follower-ñ" || follow.FollowerName != "Ñandú 😀" ||
		follow.ChannelName != "Canal Ñandú 😀" || follow.FollowedAt != "2026-09-05T10:00:00.123Z" ||
		follow.ReceivedAt != journaledAt.UnixMilli() {
		t.Fatalf("mapped follow = %+v", follow)
	}

	raid := event
	raid.Type = "channel.raid.received"
	deps = &fakeEventDeps{streamer: true}
	if err := ApplyFollowDefenseDomainEvent(context.Background(), raid, deps); err != nil {
		t.Fatalf("apply raid: %v", err)
	}
	if len(deps.markers) != 1 {
		t.Fatalf("marker effects = %+v", deps.markers)
	}
	marker := deps.markers[0]
	if marker.EventID != "event-key-ñ" || marker.RaiderChannelID != "raider-😀" ||
		marker.RaiderChannelName != "Raider 😀" || marker.RaidViewers != 20 ||
		marker.CreatedAt != occurredAt.UnixMilli() || marker.ExpiresAt != occurredAt.UnixMilli()+300000 {
		t.Fatalf("mapped marker = %+v", marker)
	}

	// Guards return nil without touching dependencies.
	guards := []DomainEventInput{
		func() DomainEventInput { v := event; v.Metadata = nil; return v }(),
		func() DomainEventInput {
			v := event
			v.Metadata = map[string]any{"durableDefenseHandled": "true"}
			return v
		}(),
		func() DomainEventInput { v := event; v.Source = "twitch-eventsub-test"; return v }(),
		func() DomainEventInput { v := event; v.Type = "channel.bits.received"; return v }(),
		func() DomainEventInput { v := event; v.Topic = "domain"; return v }(),
		func() DomainEventInput { v := event; v.SchemaVersion = 2; return v }(),
	}
	for _, guarded := range guards {
		deps := &fakeEventDeps{streamer: true}
		if err := ApplyFollowDefenseDomainEvent(context.Background(), guarded, deps); err != nil {
			t.Fatalf("guard error = %v", err)
		}
		if deps.streamerCalls != 0 || len(deps.follows) != 0 || len(deps.markers) != 0 {
			t.Fatalf("guard loaded dependencies: %+v", deps)
		}
	}

	// Missing streamer does not process; dependency failures propagate; invalid identities fail.
	missingDeps := &fakeEventDeps{streamer: false}
	if err := ApplyFollowDefenseDomainEvent(context.Background(), event, missingDeps); err != nil {
		t.Fatalf("missing streamer: %v", err)
	}
	if len(missingDeps.follows) != 0 {
		t.Fatalf("missing streamer processed follow")
	}
	errorDeps := &fakeEventDeps{streamer: true, streamerErr: errors.New("mongo unavailable")}
	if err := ApplyFollowDefenseDomainEvent(context.Background(), event, errorDeps); err == nil || !strings.Contains(err.Error(), "mongo unavailable") {
		t.Fatalf("streamer error = %v", err)
	}
	followErrorDeps := &fakeEventDeps{streamer: true, followErr: errors.New("follow write failed")}
	if err := ApplyFollowDefenseDomainEvent(context.Background(), event, followErrorDeps); err == nil || !strings.Contains(err.Error(), "follow write failed") {
		t.Fatalf("follow error = %v", err)
	}
	markerErrorDeps := &fakeEventDeps{streamer: true, markerErr: errors.New("marker write failed")}
	if err := ApplyFollowDefenseDomainEvent(context.Background(), raid, markerErrorDeps); err == nil || !strings.Contains(err.Error(), "marker write failed") {
		t.Fatalf("marker error = %v", err)
	}
	emptyPayload := event
	emptyPayload.Payload = map[string]any{}
	if err := ApplyFollowDefenseDomainEvent(context.Background(), emptyPayload, &fakeEventDeps{streamer: true}); err == nil || !strings.Contains(err.Error(), "requires a follower or raider identity") {
		t.Fatalf("missing subject error = %v", err)
	}
	badIdentity := event
	badIdentity.EventKey = ""
	if err := ApplyFollowDefenseDomainEvent(context.Background(), badIdentity, &fakeEventDeps{streamer: true}); err == nil || !strings.Contains(err.Error(), "requires channel, event identity") {
		t.Fatalf("bad identity error = %v", err)
	}
}

func (b *fakeBackend) stateForChannel(channelID string) *FollowDefenseState {
	state, _ := b.stateFor(channelID)
	return state
}

func ptrInt64(value int64) *int64 { return &value }
