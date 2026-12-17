package duels

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/platform"
	"dimacron/internal/widgetfeed"
)

type fixedDuelClock struct{ now time.Time }

func (c *fixedDuelClock) Now() time.Time { return c.now }

type phraseWrite struct {
	channel string
	runID   string
	index   int64
	dueAt   int64
}

type reportWrite struct {
	channel string
	runID   string
	field   string
	message string
}

type recordedResult struct {
	channel string
	run     DuelRun
}

type completeWrite struct {
	channel     string
	runID       string
	completedAt int64
	tracked     bool
}

type restoreDueWrite struct {
	id    string
	dueAt int64
}

type rescheduleWrite struct {
	id         string
	dueAt      int64
	leaseUntil int64
}

type fakeChannelStore struct {
	dueIDs []string
	docs   map[string]*DuelDocument

	findDueErr  error
	claimDueErr error
	claimSkip   map[string]bool
	claimCalls  []string

	clearedChallenges []struct{ channel, challengeID string }
	clearedDue        []string
	phraseWrites      []phraseWrite

	announcementFalse map[string]bool
	announcementErr   error
	timeoutFalse      map[string]bool
	timeoutErr        error

	reports        []reportWrite
	reportErr      error
	reportedFields map[string]bool

	recorded       []recordedResult
	recordErr      error
	recordErrRunID string

	completeWrites []completeWrite
	completeFalse  map[string]bool
	completeErr    error

	releases   []string
	releaseErr error

	ensureCalls int
	ensureFn    func(call int, channelID string) (*DuelDocument, error)
	ensureErr   error

	restores          []Restore
	findRestoresErr   error
	claimRestoreFalse map[string]bool
	claimRestoreErr   error
	claimRestoreCalls []string

	insertedRestores []Restore
	insertRestoreErr error

	restoreDueWrites []restoreDueWrite
	updateDueErr     error

	reschedules   []rescheduleWrite
	rescheduleErr error

	deleted   []string
	deleteErr error
}

func (s *fakeChannelStore) FindDueChannelIDs(context.Context, int64) ([]string, error) {
	if s.findDueErr != nil {
		return nil, s.findDueErr
	}
	return append([]string(nil), s.dueIDs...), nil
}

func (s *fakeChannelStore) ClaimDueChannel(_ context.Context, channelID string, _ int64, leaseUntil int64) (*DuelDocument, error) {
	s.claimCalls = append(s.claimCalls, channelID)
	if s.claimDueErr != nil {
		return nil, s.claimDueErr
	}
	if s.claimSkip[channelID] {
		return nil, nil
	}
	doc := s.docs[channelID]
	if doc == nil {
		return nil, nil
	}
	doc.LeaseUntil = leaseUntil
	return doc, nil
}

func (s *fakeChannelStore) ClearChallenge(_ context.Context, channelID, challengeID string) error {
	s.clearedChallenges = append(s.clearedChallenges, struct{ channel, challengeID string }{channelID, challengeID})
	return nil
}

func (s *fakeChannelStore) ClearDueAt(_ context.Context, channelID string) error {
	s.clearedDue = append(s.clearedDue, channelID)
	return nil
}

func (s *fakeChannelStore) SetPhraseIndex(_ context.Context, channelID, runID string, phraseIndex, dueAtMs int64) error {
	s.phraseWrites = append(s.phraseWrites, phraseWrite{channelID, runID, phraseIndex, dueAtMs})
	return nil
}

func (s *fakeChannelStore) ClaimAnnouncement(_ context.Context, _ string, runID string) (bool, error) {
	if s.announcementErr != nil {
		return false, s.announcementErr
	}
	return !s.announcementFalse[runID], nil
}

func (s *fakeChannelStore) ClaimTimeout(_ context.Context, _ string, runID string) (bool, error) {
	if s.timeoutErr != nil {
		return false, s.timeoutErr
	}
	return !s.timeoutFalse[runID], nil
}

func (s *fakeChannelStore) ReportRunField(_ context.Context, channelID, runID, field, message string) error {
	if s.reportErr != nil {
		return s.reportErr
	}
	s.reports = append(s.reports, reportWrite{channelID, runID, field, message})
	if s.reportedFields != nil {
		s.reportedFields[field] = true
	}
	return nil
}

func (s *fakeChannelStore) RecordResult(_ context.Context, channelID string, run DuelRun) error {
	if s.recordErr != nil && (s.recordErrRunID == "" || s.recordErrRunID == run.ID) {
		return s.recordErr
	}
	s.recorded = append(s.recorded, recordedResult{channelID, run})
	return nil
}

func (s *fakeChannelStore) CompleteRun(_ context.Context, channelID, runID string, completedAtMs int64, tracked bool) (bool, error) {
	s.completeWrites = append(s.completeWrites, completeWrite{channelID, runID, completedAtMs, tracked})
	if s.completeErr != nil {
		return false, s.completeErr
	}
	return !s.completeFalse[runID], nil
}

func (s *fakeChannelStore) ReleaseChannelLease(_ context.Context, channelID string) error {
	s.releases = append(s.releases, channelID)
	return s.releaseErr
}

func (s *fakeChannelStore) EnsureDuel(_ context.Context, channelID string) (*DuelDocument, error) {
	s.ensureCalls++
	if s.ensureFn != nil {
		return s.ensureFn(s.ensureCalls, channelID)
	}
	if s.ensureErr != nil {
		return nil, s.ensureErr
	}
	if doc := s.docs[channelID]; doc != nil {
		return doc, nil
	}
	return &DuelDocument{ID: channelID, Settings: DefaultSettings()}, nil
}

func (s *fakeChannelStore) FindDueRestores(context.Context, int64, int64) ([]Restore, error) {
	if s.findRestoresErr != nil {
		return nil, s.findRestoresErr
	}
	return append([]Restore(nil), s.restores...), nil
}

func (s *fakeChannelStore) ClaimRestore(_ context.Context, restoreID string, _ int64, _ int64) (bool, error) {
	s.claimRestoreCalls = append(s.claimRestoreCalls, restoreID)
	if s.claimRestoreErr != nil {
		return false, s.claimRestoreErr
	}
	return !s.claimRestoreFalse[restoreID], nil
}

func (s *fakeChannelStore) InsertRestore(_ context.Context, restore Restore) error {
	if s.insertRestoreErr != nil {
		return s.insertRestoreErr
	}
	s.insertedRestores = append(s.insertedRestores, restore)
	return nil
}

func (s *fakeChannelStore) UpdateRestoreDue(_ context.Context, restoreID string, dueAtMs int64) error {
	if s.updateDueErr != nil {
		return s.updateDueErr
	}
	s.restoreDueWrites = append(s.restoreDueWrites, restoreDueWrite{restoreID, dueAtMs})
	return nil
}

func (s *fakeChannelStore) RescheduleRestore(_ context.Context, restoreID string, dueAtMs, leaseUntilMs int64) error {
	if s.rescheduleErr != nil {
		return s.rescheduleErr
	}
	s.reschedules = append(s.reschedules, rescheduleWrite{restoreID, dueAtMs, leaseUntilMs})
	return nil
}

func (s *fakeChannelStore) DeleteRestore(_ context.Context, restoreID string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	s.deleted = append(s.deleted, restoreID)
	return nil
}

type userLoginCall struct {
	login string
}

type moderatorsCall struct {
	channel string
	userIDs []string
}

type banCall struct {
	channel     string
	userID      string
	duration    int64
	reason      string
	hasDeadline bool
}

type removeCall struct {
	channel     string
	userID      string
	hasDeadline bool
}

type addCall struct {
	channel string
	userID  string
}

type fakeDuelTwitch struct {
	userFn         func(login string) UserResponse
	userCalls      []userLoginCall
	moderatorsFn   func(channelID string, userIDs []string) ModeratorsResponse
	moderatorCalls []moderatorsCall
	banFn          func(channelID, userID string, duration int64, reason string, ctx context.Context) OperationResponse
	banCalls       []banCall
	removeFn       func(channelID, userID string, ctx context.Context) OperationResponse
	removeCalls    []removeCall
	addFn          func(channelID, userID string) OperationResponse
	addCalls       []addCall
}

func (f *fakeDuelTwitch) GetUserByLogin(_ context.Context, login string) UserResponse {
	f.userCalls = append(f.userCalls, userLoginCall{login})
	if f.userFn != nil {
		return f.userFn(login)
	}
	return UserResponse{Error: true, Message: "User not found"}
}

func (f *fakeDuelTwitch) GetChannelModerators(_ context.Context, channelID string, userIDs []string) ModeratorsResponse {
	f.moderatorCalls = append(f.moderatorCalls, moderatorsCall{channelID, append([]string(nil), userIDs...)})
	if f.moderatorsFn != nil {
		return f.moderatorsFn(channelID, userIDs)
	}
	return ModeratorsResponse{Error: false, Message: "Success"}
}

func (f *fakeDuelTwitch) Ban(ctx context.Context, channelID, userID string, durationSeconds int64, reason string) OperationResponse {
	_, hasDeadline := ctx.Deadline()
	f.banCalls = append(f.banCalls, banCall{channelID, userID, durationSeconds, reason, hasDeadline})
	if f.banFn != nil {
		return f.banFn(channelID, userID, durationSeconds, reason, ctx)
	}
	return OperationResponse{Error: false, Message: "Success"}
}

func (f *fakeDuelTwitch) RemoveModerator(ctx context.Context, channelID, userID string) OperationResponse {
	_, hasDeadline := ctx.Deadline()
	f.removeCalls = append(f.removeCalls, removeCall{channelID, userID, hasDeadline})
	if f.removeFn != nil {
		return f.removeFn(channelID, userID, ctx)
	}
	return OperationResponse{Error: false, Message: "Moderator removed"}
}

func (f *fakeDuelTwitch) AddModerator(_ context.Context, channelID, userID string) OperationResponse {
	f.addCalls = append(f.addCalls, addCall{channelID, userID})
	if f.addFn != nil {
		return f.addFn(channelID, userID)
	}
	return OperationResponse{Error: false, Message: "Success"}
}

type chatCall struct {
	channel string
	message string
}

type fakeChat struct {
	fn    func(channelID, message string) ChatResponse
	calls []chatCall
}

func (f *fakeChat) SendChat(_ context.Context, channelID, message string) ChatResponse {
	f.calls = append(f.calls, chatCall{channelID, message})
	if f.fn != nil {
		return f.fn(channelID, message)
	}
	return ChatResponse{Error: false, Message: "Message sent", Status: 200, Type: "success"}
}

type editorCall struct {
	channel string
	login   string
}

type fakeEditor struct {
	isEditor bool
	err      error
	calls    []editorCall
}

func (f *fakeEditor) IsEditorLogin(_ context.Context, channelID, login string) (bool, error) {
	f.calls = append(f.calls, editorCall{channelID, login})
	return f.isEditor, f.err
}

type fakeWidgets struct {
	events []widgetfeed.DuelEvent
}

func (f *fakeWidgets) PublishDuel(_ string, event widgetfeed.DuelEvent) {
	f.events = append(f.events, event)
}

type duelLogEntry struct {
	level     string
	worker    string
	message   string
	fields    map[string]any
	channelID string
}

type fakeDuelLogger struct {
	entries []duelLogEntry
}

func (l *fakeDuelLogger) Log(_ context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	copied := make(map[string]any, len(fields))
	for key, value := range fields {
		copied[key] = value
	}
	l.entries = append(l.entries, duelLogEntry{level, worker, message, copied, opt.ChannelID})
	return nil
}

type completionHarness struct {
	store   *fakeChannelStore
	twitch  *fakeDuelTwitch
	chat    *fakeChat
	editor  *fakeEditor
	widgets *fakeWidgets
	logger  *fakeDuelLogger
	clock   *fixedDuelClock
	service *CompletionService
}

func newCompletionHarness(now int64) *completionHarness {
	h := &completionHarness{
		store:   &fakeChannelStore{docs: map[string]*DuelDocument{}},
		twitch:  &fakeDuelTwitch{},
		chat:    &fakeChat{},
		editor:  &fakeEditor{},
		widgets: &fakeWidgets{},
		logger:  &fakeDuelLogger{},
		clock:   &fixedDuelClock{now: time.UnixMilli(now).UTC()},
	}
	h.service = NewCompletionService(h.store, h.twitch, h.chat, h.editor, h.widgets, h.clock, h.logger)
	return h
}

func openRun(id string, endsAt int64) *DuelRun {
	return &DuelRun{
		ID:                 id,
		Challenger:         "alice",
		Opponent:           "bob",
		Winner:             "left",
		Mode:               "overlay",
		EndsAt:             endsAt,
		TimeoutSeconds:     60,
		Language:           "en",
		CompletedAtPresent: true,
		CompletedAtNull:    true,
	}
}

func TestSettlePhraseAdvancesDeadlineAndSendsChat(t *testing.T) {
	const now = int64(1_000_000)
	h := newCompletionHarness(now)
	run := openRun("run-1", now+10000)
	run.Phrases = []DuelPhrase{{At: now - 10, Text: "¡Golpe 😀!"}, {At: now + 1000, Text: "next"}}
	run.PhraseIndex = 0
	h.store.dueIDs = []string{"123"}
	h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: run}

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.phraseWrites) != 1 {
		t.Fatalf("phrase writes = %+v", h.store.phraseWrites)
	}
	wantWrite := phraseWrite{"123", "run-1", 1, now + 1000}
	if h.store.phraseWrites[0] != wantWrite {
		t.Fatalf("phrase write = %+v want %+v", h.store.phraseWrites[0], wantWrite)
	}
	if len(h.chat.calls) != 1 || h.chat.calls[0] != (chatCall{"123", "¡Golpe 😀!"}) {
		t.Fatalf("chat calls = %+v", h.chat.calls)
	}
	if len(h.store.completeWrites) != 0 || len(h.store.reports) != 0 || len(h.widgets.events) != 0 {
		t.Fatalf("unexpected completion state: %+v %+v %+v", h.store.completeWrites, h.store.reports, h.widgets.events)
	}
	if len(h.store.releases) != 1 || h.store.releases[0] != "123" {
		t.Fatalf("releases = %v", h.store.releases)
	}
}

func TestSettlePhraseChatErrorReportsTruncatedMultibyte(t *testing.T) {
	const now = int64(1_000_000)
	h := newCompletionHarness(now)
	run := openRun("run-1", now+10000)
	run.Phrases = []DuelPhrase{{At: now, Text: "line"}}
	h.store.dueIDs = []string{"123"}
	h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: run}
	longError := strings.Repeat("😀", 350) + "tail"
	h.chat.fn = func(string, string) ChatResponse {
		return ChatResponse{Error: true, Message: longError, Status: 500, Type: "error"}
	}

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.reports) != 1 {
		t.Fatalf("reports = %+v", h.store.reports)
	}
	report := h.store.reports[0]
	if report.field != "announcementError" {
		t.Fatalf("field = %q", report.field)
	}
	if utf8.RuneCountInString(report.message) != MaxReportedErrorRunes || !utf8.ValidString(report.message) {
		t.Fatalf("stored message runes=%d valid=%v", utf8.RuneCountInString(report.message), utf8.ValidString(report.message))
	}
	if !strings.HasPrefix(longError, report.message) {
		t.Fatal("stored message must be a rune-safe prefix of the error")
	}
	if len(h.logger.entries) != 1 {
		t.Fatalf("logs = %+v", h.logger.entries)
	}
	entry := h.logger.entries[0]
	if entry.level != platform.LogLevelError || entry.message != "duel-completion" || entry.channelID != "123" {
		t.Fatalf("log entry = %+v", entry)
	}
	if entry.fields["function"] != "duel-completion" || entry.fields["runId"] != "run-1" ||
		entry.fields["field"] != "announcementError" || entry.fields["error"] != longError {
		t.Fatalf("log fields = %+v", entry.fields)
	}
	if len(h.store.releases) != 1 {
		t.Fatalf("releases = %v", h.store.releases)
	}
}

func TestSettleCompletionAnnouncesTimesOutRecordsAndPublishesWidget(t *testing.T) {
	const now = int64(2_000_000)
	h := newCompletionHarness(now)
	run := openRun("run-1", now-1)
	h.store.dueIDs = []string{"123"}
	h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: run}

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.chat.calls) != 1 || h.chat.calls[0].message != "@alice has won the duel against @bob." {
		t.Fatalf("chat calls = %+v", h.chat.calls)
	}
	if h.store.ensureCalls != 1 {
		t.Fatalf("ensure calls = %d", h.store.ensureCalls)
	}
	if len(h.twitch.userCalls) != 0 || len(h.twitch.banCalls) != 0 {
		t.Fatalf("timeout should be disabled: %+v %+v", h.twitch.userCalls, h.twitch.banCalls)
	}
	if len(h.store.recorded) != 1 || h.store.recorded[0].channel != "123" || h.store.recorded[0].run.ID != "run-1" {
		t.Fatalf("recorded = %+v", h.store.recorded)
	}
	if len(h.store.completeWrites) != 1 {
		t.Fatalf("complete writes = %+v", h.store.completeWrites)
	}
	complete := h.store.completeWrites[0]
	if complete.channel != "123" || complete.runID != "run-1" || complete.completedAt != now || !complete.tracked {
		t.Fatalf("complete write = %+v", complete)
	}
	if len(h.widgets.events) != 1 {
		t.Fatalf("widget events = %+v", h.widgets.events)
	}
	event := h.widgets.events[0]
	if event.ID != "run-1" || event.Phase != "ended" || event.Winner != "alice" || event.Loser != "bob" ||
		event.Challenger != "alice" || event.Opponent != "bob" || event.Mode != "overlay" || event.EndsAt != now-1 {
		t.Fatalf("widget event = %+v", event)
	}
	if len(h.store.releases) != 1 {
		t.Fatalf("releases = %v", h.store.releases)
	}
}

func TestSettleTrackedLegacyAndExplicitValues(t *testing.T) {
	cases := []struct {
		name    string
		mode    string
		tracked *bool
		want    bool
	}{
		{"legacy overlay", "overlay", nil, true},
		{"explicit false overlay", "overlay", boolPointer(false), false},
		{"chat missing tracked", "chat", nil, false},
		{"explicit true chat", "chat", boolPointer(true), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const now = int64(3_000_000)
			h := newCompletionHarness(now)
			run := openRun("run-1", now-1)
			run.Mode = tc.mode
			run.Tracked = tc.tracked
			h.store.dueIDs = []string{"123"}
			h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: run}
			if err := h.service.Settle(context.Background()); err != nil {
				t.Fatal(err)
			}
			recorded := len(h.store.recorded) == 1
			if recorded != tc.want {
				t.Fatalf("recorded = %v want %v", recorded, tc.want)
			}
			if len(h.store.completeWrites) != 1 || h.store.completeWrites[0].tracked != tc.want {
				t.Fatalf("complete = %+v", h.store.completeWrites)
			}
		})
	}
}

func TestSettleRecordResultErrorLeavesRunOpenAndLogs(t *testing.T) {
	const now = int64(4_000_000)
	h := newCompletionHarness(now)
	h.store.dueIDs = []string{"123"}
	h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: openRun("run-1", now-1)}
	h.store.recordErr = errors.New("result write failed")

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.completeWrites) != 0 || len(h.widgets.events) != 0 {
		t.Fatalf("run must stay open: %+v %+v", h.store.completeWrites, h.widgets.events)
	}
	if len(h.store.releases) != 1 {
		t.Fatalf("releases = %v", h.store.releases)
	}
	if len(h.logger.entries) != 1 {
		t.Fatalf("logs = %+v", h.logger.entries)
	}
	entry := h.logger.entries[0]
	if entry.message != "duel-record-result" || entry.channelID != "123" ||
		entry.fields["function"] != "duel-record-result" || entry.fields["runId"] != "run-1" ||
		entry.fields["error"] != "result write failed" {
		t.Fatalf("log = %+v", entry)
	}
}

func TestSettleFatalErrorsAndLeaseRelease(t *testing.T) {
	now := int64(5_000_000)
	boom := errors.New("boom")

	t.Run("find due", func(t *testing.T) {
		h := newCompletionHarness(now)
		h.store.findDueErr = boom
		if err := h.service.Settle(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("claim due", func(t *testing.T) {
		h := newCompletionHarness(now)
		h.store.dueIDs = []string{"123"}
		h.store.claimDueErr = boom
		if err := h.service.Settle(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("complete error still releases lease", func(t *testing.T) {
		h := newCompletionHarness(now)
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: openRun("run-1", now-1)}
		h.store.completeErr = boom
		if err := h.service.Settle(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		if len(h.store.releases) != 1 {
			t.Fatalf("releases = %v", h.store.releases)
		}
	})
	t.Run("release error overrides original error", func(t *testing.T) {
		h := newCompletionHarness(now)
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: openRun("run-1", now-1)}
		h.store.completeErr = boom
		h.store.releaseErr = errors.New("release failed")
		err := h.service.Settle(context.Background())
		if err == nil || err.Error() != "release failed" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("report error propagates", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DefaultSettings(), Run: run}
		h.chat.fn = func(string, string) ChatResponse { return ChatResponse{Error: true, Message: "chat down"} }
		h.store.reportErr = boom
		if err := h.service.Settle(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
		if len(h.store.releases) != 1 {
			t.Fatalf("releases = %v", h.store.releases)
		}
	})
	t.Run("restores find error", func(t *testing.T) {
		h := newCompletionHarness(now)
		h.store.findRestoresErr = boom
		if err := h.service.Settle(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("restore claim error", func(t *testing.T) {
		h := newCompletionHarness(now)
		h.store.restores = []Restore{{ID: "r", Channel: "1", UserID: "2"}}
		h.store.claimRestoreErr = boom
		if err := h.service.Settle(context.Background()); !errors.Is(err, boom) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestSettleClearsExpiredChallengeAndFinishedRuns(t *testing.T) {
	const now = int64(6_000_000)
	h := newCompletionHarness(now)
	h.store.dueIDs = []string{"c1", "c2", "c3"}
	h.store.docs["c1"] = &DuelDocument{
		ID: "c1", Challenge: &DuelChallenge{ID: "ch-1", ExpiresAt: now}, Run: openRun("expired", now+1),
	}
	finished := openRun("done", now-100)
	finished.CompletedAtNull = false
	finished.CompletedAt = now - 100
	h.store.docs["c2"] = &DuelDocument{ID: "c2", Run: finished}
	h.store.docs["c3"] = &DuelDocument{
		ID: "c3", Challenge: &DuelChallenge{ID: "ch-3", ExpiresAt: now + 1}, Run: nil,
	}

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.clearedChallenges) != 1 || h.store.clearedChallenges[0].channel != "c1" || h.store.clearedChallenges[0].challengeID != "ch-1" {
		t.Fatalf("cleared challenges = %+v", h.store.clearedChallenges)
	}
	if len(h.store.clearedDue) != 2 || h.store.clearedDue[0] != "c2" || h.store.clearedDue[1] != "c3" {
		t.Fatalf("cleared due = %v", h.store.clearedDue)
	}
	if len(h.chat.calls) != 0 || len(h.store.completeWrites) != 0 || len(h.widgets.events) != 0 {
		t.Fatalf("unexpected side effects: %+v %+v %+v", h.chat.calls, h.store.completeWrites, h.widgets.events)
	}
	if len(h.store.releases) != 3 {
		t.Fatalf("releases = %v", h.store.releases)
	}
}

func TestTimeoutLoserRespectsSwitchesAndSkipsProtectedUsers(t *testing.T) {
	const now = int64(7_000_000)
	boom := errors.New("provider down")

	t.Run("settings timeout disabled", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		run.TimeoutEnabled = true
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: false}, Run: run}
		if err := h.service.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.twitch.userCalls) != 0 || len(h.twitch.moderatorCalls) != 0 || len(h.twitch.banCalls) != 0 {
			t.Fatalf("twitch should not be called")
		}
		if len(h.store.completeWrites) != 1 {
			t.Fatalf("run should complete: %+v", h.store.completeWrites)
		}
	})

	t.Run("run timeout disabled", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		run.TimeoutEnabled = false
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
		if err := h.service.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if h.store.ensureCalls != 1 || len(h.twitch.userCalls) != 0 || len(h.store.completeWrites) != 1 {
			t.Fatalf("ensure=%d twitch=%d complete=%d", h.store.ensureCalls, len(h.twitch.userCalls), len(h.store.completeWrites))
		}
	})

	t.Run("enraged loser never timed out", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		run.TimeoutEnabled = true
		run.Enraged = "right"
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
		if err := h.service.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.editor.calls) != 0 || len(h.twitch.userCalls) != 0 || len(h.store.reports) != 0 {
			t.Fatalf("enraged loser must skip: editor=%v twitch=%v reports=%v", h.editor.calls, h.twitch.userCalls, h.store.reports)
		}
	})

	t.Run("editor skipped", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		run.TimeoutEnabled = true
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
		h.editor.isEditor = true
		if err := h.service.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.editor.calls) != 1 || h.editor.calls[0].login != "bob" || len(h.twitch.userCalls) != 0 {
			t.Fatalf("editor=%v users=%v", h.editor.calls, h.twitch.userCalls)
		}
	})

	t.Run("user lookup provider error reports timeout error", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		run.TimeoutEnabled = true
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
		h.twitch.userFn = func(string) UserResponse {
			return UserResponse{Error: true, Message: "User not found"}
		}
		if err := h.service.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.store.reports) != 1 || h.store.reports[0].field != "timeoutError" || h.store.reports[0].message != "User not found" {
			t.Fatalf("reports = %+v", h.store.reports)
		}
		if len(h.twitch.moderatorCalls) != 0 || len(h.twitch.banCalls) != 0 {
			t.Fatalf("provider lookups must stop")
		}
		if len(h.store.completeWrites) != 1 {
			t.Fatalf("run still completes after timeout failure")
		}
	})

	for _, idCase := range []struct {
		name string
		id   string
	}{
		{"channel owner", "123"},
		{"bot account", TwitchBotAccountID},
	} {
		t.Run(idCase.name, func(t *testing.T) {
			h := newCompletionHarness(now)
			run := openRun("run-1", now-1)
			run.TimeoutEnabled = true
			h.store.dueIDs = []string{"123"}
			h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
			h.twitch.userFn = func(login string) UserResponse {
				return UserResponse{User: &User{ID: idCase.id, Login: login}}
			}
			if err := h.service.Settle(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(h.twitch.moderatorCalls) != 0 || len(h.twitch.banCalls) != 0 || len(h.store.reports) != 0 {
				t.Fatalf("protected user must skip moderation")
			}
		})
	}

	t.Run("moderator lookup provider error", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		run.TimeoutEnabled = true
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
		h.twitch.userFn = func(login string) UserResponse {
			return UserResponse{User: &User{ID: "999", Login: login}}
		}
		h.twitch.moderatorsFn = func(string, []string) ModeratorsResponse {
			return ModeratorsResponse{Error: true, Message: "moderators down"}
		}
		if err := h.service.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.store.reports) != 1 || h.store.reports[0].field != "timeoutError" || h.store.reports[0].message != "moderators down" {
			t.Fatalf("reports = %+v", h.store.reports)
		}
		if len(h.twitch.banCalls) != 0 || len(h.twitch.removeCalls) != 0 {
			t.Fatalf("lookup error must not ban")
		}
	})

	t.Run("editor cache error reports timeout error", func(t *testing.T) {
		h := newCompletionHarness(now)
		run := openRun("run-1", now-1)
		run.TimeoutEnabled = true
		h.store.dueIDs = []string{"123"}
		h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
		h.editor.err = boom
		if err := h.service.Settle(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(h.store.reports) != 1 || h.store.reports[0].field != "timeoutError" || h.store.reports[0].message != "provider down" {
			t.Fatalf("reports = %+v", h.store.reports)
		}
	})
}

func TestTimeoutLoserModeratorRestoreSuccessUsesBotAuditIdentity(t *testing.T) {
	const now = int64(1_000_000)
	h := newCompletionHarness(now)
	run := openRun("run-1", now-1)
	run.TimeoutEnabled = true
	run.TimeoutSeconds = 120
	h.store.dueIDs = []string{"123"}
	h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
	h.twitch.userFn = func(login string) UserResponse {
		return UserResponse{User: &User{ID: "999", Login: login, DisplayName: "Mod 😀"}}
	}
	h.twitch.moderatorsFn = func(string, []string) ModeratorsResponse {
		return ModeratorsResponse{Data: []Moderator{{UserID: "999", UserLogin: "bob"}}}
	}
	h.twitch.removeFn = func(channelID, userID string, _ context.Context) OperationResponse {
		if len(h.store.insertedRestores) != 1 {
			t.Errorf("restore must be persisted before removal")
		}
		return OperationResponse{Error: false, Message: "Moderator removed"}
	}

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.insertedRestores) != 1 {
		t.Fatalf("inserted restores = %+v", h.store.insertedRestores)
	}
	restore := h.store.insertedRestores[0]
	if restore.ID != "run-1" || restore.Channel != "123" || restore.UserID != "999" || restore.LeaseUntil != 0 {
		t.Fatalf("restore = %+v", restore)
	}
	if restore.DueAt != now+120*1000+RestoreBeforeTimeoutMs {
		t.Fatalf("restore dueAt = %d want %d", restore.DueAt, now+120*1000+RestoreBeforeTimeoutMs)
	}
	if len(h.twitch.removeCalls) != 1 || h.twitch.removeCalls[0].channel != "123" || h.twitch.removeCalls[0].userID != "999" || !h.twitch.removeCalls[0].hasDeadline {
		t.Fatalf("remove calls = %+v", h.twitch.removeCalls)
	}
	if len(h.twitch.banCalls) != 1 {
		t.Fatalf("ban calls = %+v", h.twitch.banCalls)
	}
	ban := h.twitch.banCalls[0]
	if ban.channel != "123" || ban.userID != "999" || ban.duration != 120 || ban.reason != "Duel" || !ban.hasDeadline {
		t.Fatalf("ban call = %+v", ban)
	}
	if len(h.store.restoreDueWrites) != 1 || h.store.restoreDueWrites[0].id != "run-1" || h.store.restoreDueWrites[0].dueAt != now+120*1000+RestoreAfterTimeoutMs {
		t.Fatalf("restore due updates = %+v", h.store.restoreDueWrites)
	}
	if len(h.store.reports) != 0 || len(h.store.completeWrites) != 1 {
		t.Fatalf("unexpected state reports=%+v complete=%+v", h.store.reports, h.store.completeWrites)
	}
}

func TestTimeoutLoserModeratorProviderErrorsRescheduleRestore(t *testing.T) {
	const now = int64(2_000_000)
	cases := []struct {
		name   string
		remove OperationResponse
		ban    OperationResponse
	}{
		{"remove fails", OperationResponse{Error: true, Message: "remove failed"}, OperationResponse{}},
		{"ban fails", OperationResponse{}, OperationResponse{Error: true, Message: "ban failed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newCompletionHarness(now)
			run := openRun("run-1", now-1)
			run.TimeoutEnabled = true
			h.store.dueIDs = []string{"123"}
			h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
			h.twitch.userFn = func(login string) UserResponse {
				return UserResponse{User: &User{ID: "999", Login: login}}
			}
			h.twitch.moderatorsFn = func(string, []string) ModeratorsResponse {
				return ModeratorsResponse{Data: []Moderator{{UserID: "999"}}}
			}
			h.twitch.removeFn = func(string, string, context.Context) OperationResponse { return tc.remove }
			h.twitch.banFn = func(string, string, int64, string, context.Context) OperationResponse { return tc.ban }

			if err := h.service.Settle(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(h.store.insertedRestores) != 1 {
				t.Fatalf("restore not inserted")
			}
			if len(h.store.restoreDueWrites) != 1 || h.store.restoreDueWrites[0].dueAt != now {
				t.Fatalf("restore due writes = %+v", h.store.restoreDueWrites)
			}
			if len(h.store.reports) != 1 || h.store.reports[0].field != "timeoutError" {
				t.Fatalf("reports = %+v", h.store.reports)
			}
			wantError := tc.remove.Message
			if tc.remove.Error == false {
				wantError = tc.ban.Message
				if len(h.twitch.banCalls) != 1 {
					t.Fatalf("expected ban attempt")
				}
			} else if len(h.twitch.banCalls) != 0 {
				t.Fatalf("ban must not run after removal error")
			}
			if h.store.reports[0].message != wantError {
				t.Fatalf("report message = %q want %q", h.store.reports[0].message, wantError)
			}
			if len(h.store.completeWrites) != 1 {
				t.Fatalf("run still completes after timeout error")
			}
		})
	}
}

func TestTimeoutLoserRecheckSwitchOffReschedulesAndDoesNotBan(t *testing.T) {
	const now = int64(3_000_000)
	h := newCompletionHarness(now)
	run := openRun("run-1", now-1)
	run.TimeoutEnabled = true
	h.store.dueIDs = []string{"123"}
	h.store.docs["123"] = &DuelDocument{ID: "123", Settings: DuelSettings{TimeoutEnabled: true}, Run: run}
	h.store.ensureFn = func(call int, channelID string) (*DuelDocument, error) {
		enabled := call == 1
		return &DuelDocument{ID: channelID, Settings: DuelSettings{TimeoutEnabled: enabled}, Run: run}, nil
	}
	h.twitch.userFn = func(login string) UserResponse {
		return UserResponse{User: &User{ID: "999", Login: login}}
	}
	h.twitch.moderatorsFn = func(string, []string) ModeratorsResponse {
		return ModeratorsResponse{Data: []Moderator{{UserID: "999"}}}
	}

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.twitch.removeCalls) != 1 {
		t.Fatalf("expected removal")
	}
	if len(h.twitch.banCalls) != 0 {
		t.Fatalf("ban must be skipped after switch reset")
	}
	if len(h.store.restoreDueWrites) != 1 || h.store.restoreDueWrites[0].dueAt != now {
		t.Fatalf("restore due writes = %+v", h.store.restoreDueWrites)
	}
	if len(h.store.reports) != 0 || len(h.store.completeWrites) != 1 {
		t.Fatalf("reports=%+v complete=%+v", h.store.reports, h.store.completeWrites)
	}
}

func TestSettleRestoresModeratorsAndRetriesFailures(t *testing.T) {
	const now = int64(4_000_000)
	h := newCompletionHarness(now)
	h.store.restores = []Restore{
		{ID: "r1", Channel: "111", UserID: "u1", DueAt: now},
		{ID: "r2", Channel: "222", UserID: "u2", DueAt: now},
		{ID: "r3", Channel: "333", UserID: "u3", DueAt: now},
		{ID: "r4", Channel: "444", UserID: "u4", DueAt: now},
		{ID: "r5", Channel: "555", UserID: "u5", DueAt: now},
	}
	h.store.claimRestoreFalse = map[string]bool{"r5": true}
	h.twitch.moderatorsFn = func(channelID string, userIDs []string) ModeratorsResponse {
		switch channelID {
		case "111":
			return ModeratorsResponse{Data: []Moderator{{UserID: "u1"}}}
		case "222":
			return ModeratorsResponse{Data: []Moderator{}}
		case "333":
			return ModeratorsResponse{Error: true, Message: "moderators unavailable"}
		default:
			return ModeratorsResponse{Data: []Moderator{}}
		}
	}
	h.twitch.addFn = func(channelID, userID string) OperationResponse {
		if channelID == "444" {
			return OperationResponse{Error: true, Message: "add failed 😀"}
		}
		return OperationResponse{Error: false, Message: "Success"}
	}

	if err := h.service.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.store.deleted) != 2 || h.store.deleted[0] != "r1" || h.store.deleted[1] != "r2" {
		t.Fatalf("deleted = %v", h.store.deleted)
	}
	if len(h.twitch.addCalls) != 2 {
		t.Fatalf("add calls = %+v", h.twitch.addCalls)
	}
	if h.twitch.addCalls[0] != (addCall{"222", "u2"}) || h.twitch.addCalls[1] != (addCall{"444", "u4"}) {
		t.Fatalf("add calls = %+v", h.twitch.addCalls)
	}
	if len(h.store.reschedules) != 2 {
		t.Fatalf("reschedules = %+v", h.store.reschedules)
	}
	for _, write := range h.store.reschedules {
		if write.dueAt != now+RestoreRetryMs || write.leaseUntil != 0 {
			t.Fatalf("reschedule = %+v", write)
		}
	}
	if h.store.reschedules[0].id != "r3" || h.store.reschedules[1].id != "r4" {
		t.Fatalf("reschedule ids = %+v", h.store.reschedules)
	}
	if len(h.logger.entries) != 2 {
		t.Fatalf("logs = %+v", h.logger.entries)
	}
	first := h.logger.entries[0]
	if first.message != "duel-restore-moderator" || first.channelID != "333" ||
		first.fields["function"] != "duel-restore-moderator" || first.fields["userId"] != "u3" ||
		first.fields["error"] != "moderators unavailable" {
		t.Fatalf("log = %+v", first)
	}
	if strings.Join(h.store.claimRestoreCalls, ",") != "r1,r2,r3,r4,r5" {
		t.Fatalf("claim calls = %v", h.store.claimRestoreCalls)
	}
}

func TestSettleRestoreUpdateFailureIsFatal(t *testing.T) {
	const now = int64(5_000_000)
	h := newCompletionHarness(now)
	h.store.restores = []Restore{{ID: "r1", Channel: "111", UserID: "u1", DueAt: now}}
	h.twitch.moderatorsFn = func(string, []string) ModeratorsResponse {
		return ModeratorsResponse{Error: true, Message: "nope"}
	}
	boom := errors.New("reschedule failed")
	h.store.rescheduleErr = boom
	if err := h.service.Settle(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}
