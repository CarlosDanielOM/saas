package clips

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type runnerTestStore struct {
	rec                 *Recommendation
	findCalls           int
	createCalls         int
	saveCalls           int
	zeroCalls           int
	markNotifCalls      int
	setBillingCalls     int
	findMarkCalls       int
	createFailedCalls   int
	updateLastCalls     int
	lastUpdateLastNow   time.Time
	findMarkFn          func(ctx context.Context, id, message string, completedAt, next time.Time) (*Recommendation, error)
	createErr           error
	saveErr             error
	findErr             error
	updateLastErr       error
	markNotifMessage    string
	setBillingMessage   string
	setBillingNextRetry *time.Time
	markNotifNextRetry  *time.Time
	createFailedRecord  *Recommendation
	findMarkCompletedAt *time.Time
	findMarkNextRetry   *time.Time
}

func (s *runnerTestStore) FindRecommendationByQueueJobID(ctx context.Context, queueJobID string) (*Recommendation, error) {
	s.findCalls++
	if s.findErr != nil {
		return nil, s.findErr
	}
	return s.rec, nil
}

func (s *runnerTestStore) CreateRecommendation(ctx context.Context, rec *Recommendation) error {
	s.createCalls++
	if s.createErr != nil {
		return s.createErr
	}
	if rec.ID == "" {
		rec.ID = "aaaaaaaaaaaaaaaaaaaaaaaa"
	}
	s.rec = rec
	return nil
}

func (s *runnerTestStore) SaveRecommendation(ctx context.Context, rec *Recommendation) error {
	s.saveCalls++
	if s.saveErr != nil {
		return s.saveErr
	}
	s.rec = rec
	return nil
}

func (s *runnerTestStore) SetZeroCandidatesFailed(ctx context.Context, recommendationID, message string, completedAt time.Time) error {
	s.zeroCalls++
	if s.rec != nil {
		s.rec.Status = "failed"
		s.rec.ErrorMessage = message
		s.rec.CompletedAt = TimePointer(completedAt)
	}
	return nil
}

func (s *runnerTestStore) MarkNotificationFailedIfUnsent(ctx context.Context, recommendationID, message string, nextRetryAt time.Time) error {
	s.markNotifCalls++
	s.markNotifMessage = message
	s.markNotifNextRetry = TimePointer(nextRetryAt)
	if s.rec != nil && s.rec.NotificationStatus != "sent" && s.rec.NotificationStatus != "not_required" {
		s.rec.NotificationStatus = "failed"
		s.rec.NotificationError = message
		s.rec.NotificationNextRetryAt = TimePointer(nextRetryAt)
	}
	return nil
}

func (s *runnerTestStore) SetBillingFailed(ctx context.Context, recommendationID, message string, nextRetryAt time.Time) error {
	s.setBillingCalls++
	s.setBillingMessage = message
	s.setBillingNextRetry = TimePointer(nextRetryAt)
	if s.rec != nil {
		s.rec.BillingStatus = "failed"
		s.rec.ChargeError = message
		s.rec.BillingNextRetryAt = TimePointer(nextRetryAt)
	}
	return nil
}

func (s *runnerTestStore) FindAndMarkPreAnalysisFailed(ctx context.Context, recommendationID, message string, completedAt, nextRetryAt time.Time) (*Recommendation, error) {
	s.findMarkCalls++
	s.findMarkCompletedAt = TimePointer(completedAt)
	s.findMarkNextRetry = TimePointer(nextRetryAt)
	if s.findMarkFn != nil {
		return s.findMarkFn(ctx, recommendationID, message, completedAt, nextRetryAt)
	}
	if s.rec == nil || s.rec.AnalysisCompletedAt != nil || s.rec.BillingStatus == "charged" {
		return nil, nil
	}
	s.rec.Status = "failed"
	s.rec.ErrorMessage = message
	s.rec.CompletedAt = TimePointer(completedAt)
	s.rec.PreviewCleanupPending = true
	s.rec.PreviewCleanupNextRetryAt = TimePointer(nextRetryAt)
	return s.rec, nil
}

func (s *runnerTestStore) CreateFailedRecommendation(ctx context.Context, rec *Recommendation) error {
	s.createFailedCalls++
	s.createFailedRecord = rec
	return nil
}

func (s *runnerTestStore) UpdateLastAnalyzedAt(ctx context.Context, channelID string, now time.Time) error {
	s.updateLastCalls++
	s.lastUpdateLastNow = now
	return s.updateLastErr
}

type runnerTestUsers struct {
	user  *User
	err   error
	calls int
}

func (u *runnerTestUsers) FindUserByChannelID(ctx context.Context, channelID string) (*User, error) {
	u.calls++
	return u.user, u.err
}

type runnerTestBilling struct {
	ensureCalls       int
	chargeCalls       int
	ensureErr         error
	chargeErr         error
	lastCredits       float64
	lastReason        string
	lastExternalID    string
	lastVerifyBalance bool
	lastChannelID     string
	lastUser          *User
	onCharge          func(ctx context.Context, user *User, channelID string, credits float64, reason, externalID string, verifyBalance bool) error
}

func (b *runnerTestBilling) EnsureCreditsAvailable(ctx context.Context, user *User, channelID string, credits float64) error {
	b.ensureCalls++
	return b.ensureErr
}

func (b *runnerTestBilling) ChargeCredits(ctx context.Context, user *User, channelID string, credits float64, reason, externalID string, verifyBalance bool) error {
	b.chargeCalls++
	b.lastCredits = credits
	b.lastReason = reason
	b.lastExternalID = externalID
	b.lastVerifyBalance = verifyBalance
	b.lastChannelID = channelID
	b.lastUser = user
	if b.onCharge != nil {
		if err := b.onCharge(ctx, user, channelID, credits, reason, externalID, verifyBalance); err != nil {
			return err
		}
	}
	return b.chargeErr
}

type runnerTestAI struct {
	analyzeCalls int
	verifyCalls  int
	analyzeFn    func(ctx context.Context, input AudioAnalysisInput) ([]AudioCandidate, error)
	verifyFn     func(ctx context.Context, input VideoVerificationInput) (VideoVerificationResult, error)
}

func (a *runnerTestAI) AnalyzeVodAudioForClipMoments(ctx context.Context, input AudioAnalysisInput) ([]AudioCandidate, error) {
	a.analyzeCalls++
	if a.analyzeFn != nil {
		return a.analyzeFn(ctx, input)
	}
	return nil, nil
}

func (a *runnerTestAI) VerifyCandidateVideo(ctx context.Context, input VideoVerificationInput) (VideoVerificationResult, error) {
	a.verifyCalls++
	if a.verifyFn != nil {
		return a.verifyFn(ctx, input)
	}
	return VideoVerificationResult{}, errors.New("unexpected verify call")
}

type runnerTestMedia struct {
	calls       []string
	duration    float64
	downloadErr error
	durationErr error
	extractErr  error
	renderErr   error
	cutErr      error
	cutStart    float64
	cutEnd      float64
}

func (m *runnerTestMedia) DownloadVod(ctx context.Context, vodURL, outputPath string) error {
	m.calls = append(m.calls, "download")
	return m.downloadErr
}

func (m *runnerTestMedia) MediaDuration(ctx context.Context, file string) (float64, error) {
	m.calls = append(m.calls, "duration")
	return m.duration, m.durationErr
}

func (m *runnerTestMedia) ExtractAudioSegment(ctx context.Context, videoPath, audioPath string, start, duration float64) error {
	m.calls = append(m.calls, "extract")
	return m.extractErr
}

func (m *runnerTestMedia) RenderReviewWindow(ctx context.Context, videoPath, outputPath string, start, duration float64) error {
	m.calls = append(m.calls, "render")
	return m.renderErr
}

func (m *runnerTestMedia) CutVideoSegment(ctx context.Context, videoPath, outputPath string, start, end float64) error {
	m.calls = append(m.calls, "cut")
	m.cutStart = start
	m.cutEnd = end
	return m.cutErr
}

type runnerTestPreviews struct {
	uploadCalls int
	deleteCalls int
	deleteErr   error
	uploadKey   string
	uploadURL   string
}

func (p *runnerTestPreviews) UploadPreviewClip(ctx context.Context, channelID, recommendationID, candidateID, filePath string) (PreviewUpload, error) {
	p.uploadCalls++
	key := p.uploadKey
	if key == "" {
		key = "clip-recommendations/" + channelID + "/" + recommendationID + "/" + candidateID + ".mp4"
	}
	url := p.uploadURL
	if url == "" {
		url = "https://previews.example.com/" + candidateID + ".mp4"
	}
	return PreviewUpload{Key: key, URL: url}, nil
}

func (p *runnerTestPreviews) DeleteClipRecommendationPreviews(ctx context.Context, rec *Recommendation) error {
	p.deleteCalls++
	return p.deleteErr
}

type runnerTestNotifier struct {
	calls     int
	channel   string
	channelID string
	err       error
	onNotify  func(rec *Recommendation, user *User, channelID, channel string) error
}

func (n *runnerTestNotifier) SendClipCompletionNotification(ctx context.Context, rec *Recommendation, user *User, channelID, channel string) error {
	n.calls++
	n.channel = channel
	n.channelID = channelID
	if n.onNotify != nil {
		if err := n.onNotify(rec, user, channelID, channel); err != nil {
			return err
		}
	}
	return n.err
}

type runnerTestHarness struct {
	store     *runnerTestStore
	users     *runnerTestUsers
	billing   *runnerTestBilling
	ai        *runnerTestAI
	media     *runnerTestMedia
	previews  *runnerTestPreviews
	notifier  *runnerTestNotifier
	clock     *fakeClock
	logger    *testLogger
	runner    *Runner
	reportErr int
	reportMsg string
	now       time.Time
}

func newRunnerHarness(t *testing.T, rec *Recommendation, user *User) *runnerTestHarness {
	t.Helper()
	now := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	harness := &runnerTestHarness{
		store:    &runnerTestStore{rec: rec},
		users:    &runnerTestUsers{user: user},
		billing:  &runnerTestBilling{},
		ai:       &runnerTestAI{},
		media:    &runnerTestMedia{duration: 100},
		previews: &runnerTestPreviews{},
		notifier: &runnerTestNotifier{},
		clock:    newFakeClock(now),
		logger:   &testLogger{},
		now:      now,
	}
	harness.runner = NewRunner(WorkflowDependencies{
		Store:    harness.store,
		Users:    harness.users,
		Billing:  harness.billing,
		AI:       harness.ai,
		Media:    harness.media,
		Previews: harness.previews,
		Notifier: harness.notifier,
		Log:      harness.logger,
	}, WorkflowConfig{
		DownloadTimeout:        time.Hour,
		CommandTimeout:         time.Hour,
		BillingRetryDelay:      6 * time.Hour,
		NotificationRetryDelay: time.Hour,
	})
	harness.runner.TempRoot = t.TempDir()
	harness.runner.Clock = harness.clock
	harness.runner.ReportError = func(ctx context.Context, message string, fields map[string]any, opt platform.LogOptions) {
		harness.reportErr++
		harness.reportMsg = message
	}
	return harness
}

func recoveryInput() WorkflowInput {
	return WorkflowInput{
		ChannelID:    "channel-123",
		Channel:      " streamer ",
		VodURL:       "https://www.twitch.tv/videos/123",
		QueueJobID:   "queue-job-123",
		Source:       "manual",
		RecoveryOnly: true,
	}
}

func recoveryRecommendation(overrides func(*Recommendation)) *Recommendation {
	completed := time.Date(2026, 12, 17, 1, 1, 3, 0, time.UTC)
	rec := &Recommendation{
		ID:                  "0123456789abcdef01234567",
		ChannelID:           "channel-123",
		VodURL:              "https://www.twitch.tv/videos/123",
		QueueJobID:          "queue-job-123",
		Source:              "manual",
		Status:              "completed",
		AnalysisCompletedAt: &completed,
		CompletedAt:         &completed,
		BillingStatus:       "pending",
		CostCredits:         2750,
		CandidateCount:      1,
		ApprovedCount:       1,
		NotificationStatus:  "pending",
		NotificationPayload: &NotificationPayload{
			From: "clips@example.com", To: []string{"streamer@example.com"}, Subject: "Clips ready", HTML: "<p>Ready</p>", Text: "Ready",
		},
		Candidates: []Candidate{{
			ID: "abcdef0123456789abcdef01", StartSeconds: 10, EndSeconds: 30, Reason: "Saved moment",
			Status: "approved", VideoApproved: true,
			S3Key:      "clip-recommendations/channel-123/0123456789abcdef01234567/abcdef0123456789abcdef01.mp4",
			PreviewURL: "https://previews.example.com/saved.mp4",
		}},
	}
	if overrides != nil {
		overrides(rec)
	}
	return rec
}

func TestClipCreditsAndTwitchDuration(t *testing.T) {
	for _, tc := range []struct {
		minutes float64
		want    float64
	}{{1, 2750}, {60, 2750}, {61, 2800}, {61.1, 2850}, {0, 2750}} {
		if got := CalculateClipRecommendationCredits(tc.minutes); got != tc.want {
			t.Fatalf("credits(%v) = %v, want %v", tc.minutes, got, tc.want)
		}
	}
	if got := ParseTwitchDurationMinutes("1h2m3s"); got != 63 {
		t.Fatalf("duration 1h2m3s = %v", got)
	}
	if got := ParseTwitchDurationMinutes("90s"); got != 2 {
		t.Fatalf("duration 90s = %v", got)
	}
	if got := ParseTwitchDurationMinutes(""); got != 0 {
		t.Fatalf("empty duration = %v", got)
	}
	if got := ParseTwitchDurationMinutes("abc"); got != 1 {
		t.Fatalf("invalid duration fallback = %v", got)
	}
}

func TestRunnerRecoveryRetriesBillingOnSameRecordThenNotifies(t *testing.T) {
	harness := newRunnerHarness(t, recoveryRecommendation(nil), &User{Name: "Streamer", Email: "streamer@example.com", Language: "en", Accounts: []UserAccount{{Type: "twitch", ID: "channel-123"}}})
	before := *harness.store.rec
	harness.billing.onCharge = func(ctx context.Context, user *User, channelID string, credits float64, reason, externalID string, verifyBalance bool) error {
		if verifyBalance {
			t.Fatal("recovery billing must not verify balance")
		}
		harness.store.rec.BillingStatus = "charged"
		return nil
	}
	result, err := harness.runner.Run(context.Background(), recoveryInput())
	if err != nil {
		t.Fatal(err)
	}
	if result.Error || result.Status != "completed" || result.Message != "Clip recommendation billing recovered" ||
		result.RecommendationID != harness.store.rec.ID || result.CandidateCount == nil || *result.CandidateCount != 1 ||
		result.ApprovedCount == nil || *result.ApprovedCount != 1 {
		t.Fatalf("result = %#v", result)
	}
	if harness.billing.chargeCalls != 1 || harness.billing.lastCredits != 2750 ||
		harness.billing.lastReason != "vod_clip_recommendation" || harness.billing.lastExternalID != "clip-recommendation-charge:queue-job-123" {
		t.Fatalf("billing call = %#v", harness.billing)
	}
	if harness.store.updateLastCalls != 1 || !harness.store.lastUpdateLastNow.Equal(harness.now) {
		t.Fatalf("update last = %d %s", harness.store.updateLastCalls, harness.store.lastUpdateLastNow)
	}
	if harness.notifier.calls != 1 || harness.notifier.channel != "streamer" || harness.store.rec.BillingStatus != "charged" {
		t.Fatalf("notify = %d channel=%q billing=%q", harness.notifier.calls, harness.notifier.channel, harness.store.rec.BillingStatus)
	}
	if harness.previews.deleteCalls != 0 || harness.reportErr != 0 || harness.store.rec.ID != before.ID ||
		harness.store.findCalls != 1 || harness.store.createCalls != 0 || harness.store.rec.QueueJobID != before.QueueJobID {
		t.Fatalf("unexpected effects delete=%d report=%d find=%d create=%d id=%s queueJobID=%s",
			harness.previews.deleteCalls, harness.reportErr, harness.store.findCalls, harness.store.createCalls,
			harness.store.rec.ID, harness.store.rec.QueueJobID)
	}
}

func TestRunnerRecoveryChargedFailedNotificationOnlyRetriesNotification(t *testing.T) {
	rec := recoveryRecommendation(func(rec *Recommendation) {
		rec.BillingStatus = "charged"
		rec.NotificationStatus = "failed"
	})
	harness := newRunnerHarness(t, rec, &User{Email: "streamer@example.com", Accounts: []UserAccount{{Type: "twitch", ID: "channel-123"}}})
	result, err := harness.runner.Run(context.Background(), recoveryInput())
	if err != nil {
		t.Fatal(err)
	}
	if result.Error || result.Status != "completed" || result.Message != "Clip recommendation completion notification reconciled" ||
		result.RecommendationID != rec.ID || result.CandidateCount == nil || *result.CandidateCount != 1 ||
		result.ApprovedCount == nil || *result.ApprovedCount != 1 {
		t.Fatalf("result = %#v", result)
	}
	if harness.notifier.calls != 1 || harness.billing.chargeCalls != 0 || harness.store.updateLastCalls != 0 ||
		harness.store.saveCalls != 0 || harness.previews.deleteCalls != 0 || harness.reportErr != 0 {
		t.Fatalf("unexpected effects: notify=%d charge=%d update=%d save=%d delete=%d report=%d",
			harness.notifier.calls, harness.billing.chargeCalls, harness.store.updateLastCalls, harness.store.saveCalls, harness.previews.deleteCalls, harness.reportErr)
	}
}

func TestRunnerRecoveryRefusalsAndNoOpsAreSideEffectFree(t *testing.T) {
	cases := []struct {
		name       string
		input      WorkflowInput
		rec        *Recommendation
		findNil    bool
		wantError  bool
		wantStatus string
		message    string
		expectFind int
	}{
		{name: "already-sent", rec: recoveryRecommendation(func(rec *Recommendation) {
			rec.BillingStatus = "charged"
			rec.NotificationStatus = "sent"
		}), expectFind: 1, wantStatus: "completed", message: "Clip recommendation job was already completed"},
		{name: "missing", findNil: true, expectFind: 1, wantError: true, wantStatus: "failed", message: "Recovery recommendation no longer exists"},
		{name: "incomplete", rec: recoveryRecommendation(func(rec *Recommendation) {
			rec.Status = "processing"
			rec.AnalysisCompletedAt = nil
			rec.BillingStatus = "pending"
		}), expectFind: 1, wantError: true, wantStatus: "failed", message: "Recovery cannot restart an incomplete analysis"},
		{name: "unkeyed", input: func() WorkflowInput {
			input := recoveryInput()
			input.QueueJobID = ""
			return input
		}(), rec: recoveryRecommendation(nil), expectFind: 0, wantError: true, wantStatus: "failed", message: "Recovery requires a completed keyed recommendation"},
		{name: "foreign-channel", rec: recoveryRecommendation(func(rec *Recommendation) { rec.ChannelID = "another-channel" }),
			expectFind: 1, wantError: true, wantStatus: "failed", message: "Recommendation belongs to another channel"},
		{name: "refuse-charged", rec: recoveryRecommendation(func(rec *Recommendation) {
			rec.Status = "processing"
			rec.AnalysisCompletedAt = nil
			rec.BillingStatus = "charged"
		}), input: WorkflowInput{ChannelID: "channel-123", VodURL: "v", QueueJobID: "queue-job-123"},
			expectFind: 1, wantError: true, wantStatus: "failed", message: "refusing to repeat the charge"},
		{name: "legacy-completed", rec: recoveryRecommendation(func(rec *Recommendation) {
			rec.Status = "completed"
			rec.AnalysisCompletedAt = nil
			rec.BillingStatus = "pending"
			rec.QueueJobID = "queue-job-123"
		}), expectFind: 1, wantError: true, wantStatus: "failed", message: "Recovery cannot restart an incomplete analysis"},
		{name: "missing-owner", rec: recoveryRecommendation(nil), findNil: false, expectFind: 1, wantError: true, wantStatus: "failed", message: "User not found for channel"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := tc.rec
			harness := newRunnerHarness(t, rec, &User{Email: "streamer@example.com", Accounts: []UserAccount{{Type: "twitch", ID: "channel-123"}}})
			if tc.findNil {
				harness.store.rec = nil
			}
			if tc.name == "missing-owner" {
				harness.users.user = nil
				harness.store.rec = recoveryRecommendation(func(rec *Recommendation) {
					rec.BillingStatus = "charged"
					rec.NotificationStatus = "failed"
				})
			}
			input := recoveryInput()
			if tc.input.ChannelID != "" {
				input = tc.input
			}
			result, err := harness.runner.Run(context.Background(), input)
			if tc.name == "missing-owner" {
				if err != nil || !result.Error || result.Status != "completed" || result.Phase != "notification" ||
					!strings.Contains(result.Message, "User not found for channel") {
					t.Fatalf("missing-owner result = %#v, %v", result, err)
				}
				if harness.store.findCalls != 1 || harness.store.markNotifCalls != 1 || harness.notifier.calls != 0 || harness.reportErr != 1 {
					t.Fatalf("missing-owner calls find=%d mark=%d notify=%d report=%d",
						harness.store.findCalls, harness.store.markNotifCalls, harness.notifier.calls, harness.reportErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result.Error != tc.wantError || result.Status != tc.wantStatus || !strings.Contains(result.Message, tc.message) {
				t.Fatalf("result = %#v", result)
			}
			if tc.wantError && (result.Retryable == nil || *result.Retryable) {
				t.Fatalf("refusal must be nonretryable: %#v", result)
			}
			if harness.store.findCalls != tc.expectFind || harness.users.calls != 0 || harness.store.saveCalls != 0 ||
				harness.billing.chargeCalls != 0 || harness.notifier.calls != 0 || harness.previews.deleteCalls != 0 ||
				harness.store.updateLastCalls != 0 || harness.reportErr != 0 {
				t.Fatalf("side effects find=%d users=%d save=%d charge=%d notify=%d delete=%d update=%d report=%d",
					harness.store.findCalls, harness.users.calls, harness.store.saveCalls, harness.billing.chargeCalls, harness.notifier.calls,
					harness.previews.deleteCalls, harness.store.updateLastCalls, harness.reportErr)
			}
		})
	}
}

func TestRunnerCleanupOnlySuccessSkipAndFailure(t *testing.T) {
	harness := newRunnerHarness(t, recoveryRecommendation(func(rec *Recommendation) {
		rec.Status = "failed"
		rec.AnalysisCompletedAt = nil
		rec.BillingStatus = "pending"
		rec.PreviewCleanupPending = true
		rec.PreviewCleanupError = "Previous deletion failed"
		rec.PreviewCleanupNextRetryAt = TimePointer(harnessNow().Add(-time.Minute))
	}), &User{})
	input := recoveryInput()
	input.CleanupOnly = true
	result, err := harness.runner.Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Error || result.Status != "failed" || result.Message != "Failed analysis previews cleaned" || result.RecommendationID != harness.store.rec.ID {
		t.Fatalf("cleanup result = %#v", result)
	}
	if harness.previews.deleteCalls != 1 || harness.store.saveCalls != 1 || harness.users.calls != 0 ||
		harness.billing.chargeCalls != 0 || harness.notifier.calls != 0 || harness.store.updateLastCalls != 0 || harness.reportErr != 0 {
		t.Fatalf("cleanup effects delete=%d save=%d users=%d charge=%d notify=%d update=%d report=%d",
			harness.previews.deleteCalls, harness.store.saveCalls, harness.users.calls, harness.billing.chargeCalls,
			harness.notifier.calls, harness.store.updateLastCalls, harness.reportErr)
	}
	if harness.store.rec.PreviewCleanupPending || harness.store.rec.PreviewCleanupError != "" || harness.store.rec.PreviewCleanupNextRetryAt != nil {
		t.Fatalf("cleanup flags = %#v", harness.store.rec)
	}

	for _, name := range []string{"completed", "charged", "persisted-analysis"} {
		t.Run("skip-"+name, func(t *testing.T) {
			rec := recoveryRecommendation(func(rec *Recommendation) {
				rec.Status = "failed"
				rec.AnalysisCompletedAt = nil
				rec.BillingStatus = "pending"
				rec.PreviewCleanupPending = true
				if name == "completed" {
					rec.Status = "completed"
				}
				if name == "charged" {
					rec.BillingStatus = "charged"
				}
				if name == "persisted-analysis" {
					rec.AnalysisCompletedAt = TimePointer(harnessNow().Add(-time.Minute))
				}
			})
			h := newRunnerHarness(t, rec, &User{})
			in := recoveryInput()
			in.CleanupOnly = true
			res, err := h.runner.Run(context.Background(), in)
			if err != nil || res.Error || res.Status != "completed" || res.Message != "Preview cleanup is no longer required" {
				t.Fatalf("skip result = %#v, %v", res, err)
			}
			if h.previews.deleteCalls != 0 || h.store.saveCalls != 0 || h.billing.chargeCalls != 0 || h.notifier.calls != 0 || h.reportErr != 0 {
				t.Fatal("skip cleanup had side effects")
			}
		})
	}

	t.Run("failure-retains-cleanup", func(t *testing.T) {
		rec := recoveryRecommendation(func(rec *Recommendation) {
			rec.Status = "failed"
			rec.AnalysisCompletedAt = nil
			rec.BillingStatus = "pending"
			rec.PreviewCleanupPending = true
		})
		rec.PreviewCleanupNextRetryAt = nil
		h := newRunnerHarness(t, rec, &User{})
		h.previews.deleteErr = errors.New("Preview deletion unavailable")
		in := recoveryInput()
		in.CleanupOnly = true
		res, err := h.runner.Run(context.Background(), in)
		if err != nil || !res.Error || res.Status != "failed" || res.Phase != "analysis" || res.Retryable == nil || !*res.Retryable ||
			!strings.Contains(res.Message, "Preview deletion unavailable") {
			t.Fatalf("failure result = %#v, %v", res, err)
		}
		if h.store.findMarkCalls != 1 || h.previews.deleteCalls != 2 || h.store.saveCalls != 1 || h.reportErr != 1 ||
			h.billing.chargeCalls != 0 || h.notifier.calls != 0 || h.store.updateLastCalls != 0 || h.users.calls != 0 {
			t.Fatalf("failure effects findMark=%d delete=%d save=%d report=%d", h.store.findMarkCalls, h.previews.deleteCalls, h.store.saveCalls, h.reportErr)
		}
		if !h.store.rec.PreviewCleanupPending || h.store.rec.PreviewCleanupError != "Preview deletion unavailable" ||
			h.store.rec.PreviewCleanupNextRetryAt == nil || !h.store.rec.PreviewCleanupNextRetryAt.Equal(harnessNow().Add(time.Hour)) {
			t.Fatalf("cleanup failure state = %#v", h.store.rec)
		}
	})

	t.Run("conditional-completion-guard", func(t *testing.T) {
		rec := recoveryRecommendation(func(rec *Recommendation) {
			rec.Status = "failed"
			rec.AnalysisCompletedAt = nil
			rec.BillingStatus = "pending"
			rec.PreviewCleanupPending = true
		})
		h := newRunnerHarness(t, rec, &User{})
		h.previews.deleteErr = errors.New("Pre-analysis cleanup failed")
		h.store.findMarkFn = func(ctx context.Context, id, message string, completedAt, next time.Time) (*Recommendation, error) {
			return nil, nil
		}
		before := *rec
		in := recoveryInput()
		in.CleanupOnly = true
		res, err := h.runner.Run(context.Background(), in)
		if err != nil || !res.Error || !strings.Contains(res.Message, "Pre-analysis cleanup failed") {
			t.Fatalf("guard result = %#v, %v", res, err)
		}
		if h.store.findMarkCalls != 1 || h.previews.deleteCalls != 1 || h.store.saveCalls != 0 || h.reportErr != 1 ||
			!reflect.DeepEqual(*h.store.rec, before) {
			t.Fatalf("guard effects findMark=%d delete=%d save=%d report=%d rec=%#v", h.store.findMarkCalls, h.previews.deleteCalls, h.store.saveCalls, h.reportErr, h.store.rec)
		}
	})
}

func harnessNow() time.Time {
	return time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
}

func TestRunnerBillingRecoveryFailuresAndThrownCharge(t *testing.T) {
	t.Run("returned-billing-error", func(t *testing.T) {
		rec := recoveryRecommendation(nil)
		h := newRunnerHarness(t, rec, &User{Email: "streamer@example.com", Accounts: []UserAccount{{Type: "twitch", ID: "channel-123"}}})
		h.billing.chargeErr = errors.New("Charge needs retry")
		res, err := h.runner.Run(context.Background(), recoveryInput())
		if err != nil || !res.Error || res.Status != "completed" || res.Phase != "billing" || res.Retryable == nil || !*res.Retryable ||
			!strings.Contains(res.Message, "Charge needs retry") || res.RecommendationID != rec.ID {
			t.Fatalf("result = %#v, %v", res, err)
		}
		if h.billing.chargeCalls != 1 || h.notifier.calls != 0 || h.previews.deleteCalls != 0 || h.reportErr != 0 ||
			h.store.updateLastCalls != 0 || h.users.calls != 1 {
			t.Fatalf("effects charge=%d notify=%d report=%d", h.billing.chargeCalls, h.notifier.calls, h.reportErr)
		}
		if h.store.rec.BillingStatus != "failed" || h.store.rec.ChargeError != "Charge needs retry" ||
			h.store.rec.BillingNextRetryAt == nil || !h.store.rec.BillingNextRetryAt.Equal(harnessNow().Add(6*time.Hour)) {
			t.Fatalf("billing failure state = %#v", h.store.rec)
		}
	})

	t.Run("thrown-charge-schedules-six-hours", func(t *testing.T) {
		rec := recoveryRecommendation(nil)
		h := newRunnerHarness(t, rec, &User{Email: "streamer@example.com", Accounts: []UserAccount{{Type: "twitch", ID: "channel-123"}}})
		h.runner.Charge = func(ctx context.Context, rec *Recommendation, user *User, channelID string, verifyBalance bool) (string, error) {
			if verifyBalance {
				t.Fatal("recovery charge must not verify balance")
			}
			return "", errors.New("Billing provider unavailable")
		}
		res, err := h.runner.Run(context.Background(), recoveryInput())
		if err != nil || !res.Error || res.Status != "completed" || res.Phase != "billing" || res.Retryable == nil || !*res.Retryable ||
			res.Message != "Clip analysis completed but billing recovery failed: Billing provider unavailable" || res.RecommendationID != rec.ID {
			t.Fatalf("result = %#v, %v", res, err)
		}
		if h.store.setBillingCalls != 1 || h.store.setBillingMessage != "Billing provider unavailable" ||
			h.store.setBillingNextRetry == nil || !h.store.setBillingNextRetry.Equal(harnessNow().Add(6*time.Hour)) {
			t.Fatalf("set billing call = %d %q %#v", h.store.setBillingCalls, h.store.setBillingMessage, h.store.setBillingNextRetry)
		}
		if h.store.saveCalls != 0 || h.notifier.calls != 0 || h.previews.deleteCalls != 0 || h.store.updateLastCalls != 0 || h.reportErr != 1 {
			t.Fatalf("unexpected effects save=%d notify=%d report=%d", h.store.saveCalls, h.notifier.calls, h.reportErr)
		}
	})
}

func TestRunnerLeaseAssertionFailureRejectsWithoutEffects(t *testing.T) {
	rec := recoveryRecommendation(func(rec *Recommendation) {
		rec.BillingStatus = "charged"
		rec.NotificationStatus = "failed"
	})
	h := newRunnerHarness(t, rec, &User{Email: "streamer@example.com", Accounts: []UserAccount{{Type: "twitch", ID: "channel-123"}}})
	leaseErr := errors.New("Lease no longer owned")
	checks := 0
	input := recoveryInput()
	input.AssertActive = func(context.Context) error {
		checks++
		if checks >= 2 {
			return leaseErr
		}
		return nil
	}
	if _, err := h.runner.Run(context.Background(), input); !errors.Is(err, leaseErr) {
		t.Fatalf("lease error = %v", err)
	}
	if checks != 3 || h.store.findCalls != 1 || h.store.saveCalls != 0 || h.billing.chargeCalls != 0 ||
		h.notifier.calls != 0 || h.previews.deleteCalls != 0 || h.reportErr != 0 {
		t.Fatalf("lease failure checks=%d find=%d effects reject", checks, h.store.findCalls)
	}
	// Entry assertion failure is reasserted by the catch and propagates.
	h2 := newRunnerHarness(t, recoveryRecommendation(nil), &User{})
	entryChecks := 0
	entryInput := recoveryInput()
	entryInput.AssertActive = func(context.Context) error {
		entryChecks++
		return leaseErr
	}
	if _, err := h2.runner.Run(context.Background(), entryInput); !errors.Is(err, leaseErr) {
		t.Fatalf("entry lease error = %v", err)
	}
	if entryChecks != 2 || h2.store.findCalls != 0 || h2.store.saveCalls != 0 {
		t.Fatalf("entry lease checks=%d find=%d", entryChecks, h2.store.findCalls)
	}
}

func TestRunnerHappyWorkflowPersistsCandidateBillingAndNotification(t *testing.T) {
	user := &User{Name: "Streamer", Email: "streamer@example.com", Language: "en", PolarCustomerID: "cust", Accounts: []UserAccount{{Type: "twitch", ID: "channel-123"}}}
	h := newRunnerHarness(t, nil, user)
	h.store.rec = nil
	h.runner.NewRecordID = func() string { return "0123456789abcdef01234567" }
	h.ai.analyzeFn = func(ctx context.Context, input AudioAnalysisInput) ([]AudioCandidate, error) {
		if input.ChannelID != "channel-123" || input.RecommendationID != "0123456789abcdef01234567" || input.Language != LanguageEnglish ||
			input.CoreStartSeconds != 0 || input.CoreEndSeconds != 100 {
			t.Fatalf("audio input = %#v", input)
		}
		return []AudioCandidate{{StartSeconds: 20, PayoffSeconds: 25, EndSeconds: 30, Reason: "Audio reason", Confidence: 0.9}}, nil
	}
	h.ai.verifyFn = func(ctx context.Context, input VideoVerificationInput) (VideoVerificationResult, error) {
		if input.DurationSeconds != 26 || input.Candidate.StartSeconds != 8 || input.Candidate.PayoffSeconds != 13 || input.Candidate.EndSeconds != 18 {
			t.Fatalf("video input = %#v", input)
		}
		return VideoVerificationResult{Approved: true, Why: "Complete punchline and reaction.", Title: "Better title", StartSeconds: 8, EndSeconds: 22}, nil
	}
	h.notifier.onNotify = func(rec *Recommendation, user *User, channelID, channel string) error {
		if rec.BillingStatus != "charged" || channelID != "channel-123" || channel != "streamer" {
			t.Fatalf("notify state = %q %q %q", rec.BillingStatus, channelID, channel)
		}
		rec.NotificationStatus = "sent"
		return nil
	}
	input := WorkflowInput{
		ChannelID: "channel-123", Channel: " streamer ", VodURL: "https://www.twitch.tv/videos/123",
		Source: "manual", RequestedBy: "viewer", QueueJobID: "job-1", VodDurationMinutes: 6,
	}
	result, err := h.runner.Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Error || result.Status != "completed" || result.Message != "Clip recommendation workflow completed" ||
		result.RecommendationID != "0123456789abcdef01234567" || *result.CandidateCount != 1 || *result.ApprovedCount != 1 {
		t.Fatalf("happy result = %#v", result)
	}
	saved := h.store.rec
	if saved == nil || saved.ID != "0123456789abcdef01234567" || saved.Status != "completed" ||
		saved.AnalysisCompletedAt == nil || saved.CompletedAt == nil || saved.BillingStatus != "charged" ||
		saved.ChargeError != "" || saved.ChargedAt == nil || saved.BillingAttemptCount != 1 ||
		saved.NotificationStatus != "sent" || saved.CostCredits != 2750 || saved.ModelID != ClipRecommendationModelID ||
		saved.VodDurationMinutes != 6 || saved.Source != "manual" || saved.RequestedBy != "viewer" ||
		saved.Channel != "streamer" || saved.ChannelID != "channel-123" || saved.QueueJobID != "job-1" ||
		saved.CandidateCount != 1 || saved.ApprovedCount != 1 || len(saved.Candidates) != 1 {
		t.Fatalf("saved recommendation = %#v", saved)
	}
	candidate := saved.Candidates[0]
	if candidate.ID != "0123456789abcdef01234567" || candidate.Status != "approved" || !candidate.VideoApproved ||
		candidate.StartSeconds != 20 || candidate.EndSeconds != 34 || candidate.Reason != "Better title" ||
		candidate.VideoWhy != "Complete punchline and reaction." || candidate.AudioConfidence != 0.9 ||
		candidate.S3Key != "clip-recommendations/channel-123/0123456789abcdef01234567/0123456789abcdef01234567.mp4" ||
		candidate.PreviewURL == "" {
		t.Fatalf("candidate = %#v", candidate)
	}
	if h.billing.ensureCalls != 1 || h.billing.chargeCalls != 1 || !h.billing.lastVerifyBalance ||
		h.billing.lastCredits != 2750 || h.billing.lastReason != "vod_clip_recommendation" ||
		h.billing.lastExternalID != "clip-recommendation-charge:job-1" || h.billing.lastChannelID != "channel-123" {
		t.Fatalf("billing interactions = %#v", h.billing)
	}
	if h.media.cutStart != 20 || h.media.cutEnd != 34 || strings.Join(h.media.calls, ",") != "download,duration,extract,render,cut" {
		t.Fatalf("media calls = %#v cut=%v-%v", h.media.calls, h.media.cutStart, h.media.cutEnd)
	}
	if h.ai.analyzeCalls != 1 || h.ai.verifyCalls != 1 || h.previews.uploadCalls != 1 || h.notifier.calls != 1 ||
		h.store.updateLastCalls != 1 || h.store.createCalls != 1 || h.reportErr != 0 || h.previews.deleteCalls != 0 {
		t.Fatalf("workflow side effects analyze=%d verify=%d upload=%d notify=%d update=%d create=%d report=%d delete=%d",
			h.ai.analyzeCalls, h.ai.verifyCalls, h.previews.uploadCalls, h.notifier.calls, h.store.updateLastCalls,
			h.store.createCalls, h.reportErr, h.previews.deleteCalls)
	}
	// Work directory is removed on completion.
	entries, err := os.ReadDir(h.runner.TempRoot)
	if err != nil || len(entries) != 0 {
		t.Fatalf("temp root entries=%v err=%v", entries, err)
	}
}
