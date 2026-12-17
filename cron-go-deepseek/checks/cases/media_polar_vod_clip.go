package main

// INJECTED / supplemental in-process check for vod-clip-recommender billing.
// This is deliberately separate from the compiled /app/cron CLI cases above and
// does not call lab.Register. It drives the exported production call chain
// clips.NewRunner -> Runner.Run recovery retry-billing ->
// chargeCompletedRecommendation (stable clip-recommendation-charge:<queueJobID>
// key) -> clips.NewBillingService.ChargeCredits -> polar.New(env).SendAIUsage
// in immediate mode. Only the HTTP Doer is fake (no outbound sockets); the
// Polar client, billing service, runner recovery logic, Lua credit projection,
// receipt queue and event HTTP wire run for real over the lab Suite's
// disposable Redis/Mongo environment. The runner's store, user lookup and
// notifier boundaries are local test fakes because the worker store is
// unexported; the full clip analysis/ffmpeg/OpenRouter workflow is not started.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"dimacron/internal/clips"
	"dimacron/internal/integrations/polar"
)

const (
	mediaPolarClipChannel   = "media-polar-clip-ñandú😀-e\u0301"
	mediaPolarClipQueueJob  = "job-ñandú😀-e\u0301"
	mediaPolarClipCustomer  = "customer-clip-ñ😀"
	mediaPolarClipRecordID  = "64b7f0c2a1b2c3d4e5f60719"
	mediaPolarClipCredits   = 2750.0
	mediaPolarClipSeedUsed  = 100.0
	mediaPolarClipSeedMoney = 12000.0
)

type mediaPolarClipStore struct {
	rec               *clips.Recommendation
	updateLastCalls   int
	updateLastChannel string
	updateLastNow     time.Time
}

func newMediaPolarClipStore(rec *clips.Recommendation) *mediaPolarClipStore {
	var copied clips.Recommendation
	if rec != nil {
		copied = *rec
	}
	return &mediaPolarClipStore{rec: &copied}
}

func (s *mediaPolarClipStore) snapshot() *clips.Recommendation {
	if s == nil || s.rec == nil {
		return nil
	}
	copied := *s.rec
	return &copied
}

func (s *mediaPolarClipStore) FindRecommendationByQueueJobID(_ context.Context, queueJobID string) (*clips.Recommendation, error) {
	if s.rec == nil || s.rec.QueueJobID != queueJobID {
		return nil, nil
	}
	copied := *s.rec
	return &copied, nil
}

func (s *mediaPolarClipStore) CreateRecommendation(context.Context, *clips.Recommendation) error {
	return errors.New("injected clip store: unexpected CreateRecommendation")
}

func (s *mediaPolarClipStore) SaveRecommendation(_ context.Context, rec *clips.Recommendation) error {
	if rec == nil {
		return errors.New("injected clip store: nil recommendation")
	}
	copied := *rec
	s.rec = &copied
	return nil
}

func (s *mediaPolarClipStore) SetZeroCandidatesFailed(context.Context, string, string, time.Time) error {
	return errors.New("injected clip store: unexpected SetZeroCandidatesFailed")
}

func (s *mediaPolarClipStore) MarkNotificationFailedIfUnsent(context.Context, string, string, time.Time) error {
	return errors.New("injected clip store: unexpected MarkNotificationFailedIfUnsent")
}

func (s *mediaPolarClipStore) SetBillingFailed(context.Context, string, string, time.Time) error {
	return errors.New("injected clip store: unexpected SetBillingFailed")
}

func (s *mediaPolarClipStore) FindAndMarkPreAnalysisFailed(context.Context, string, string, time.Time, time.Time) (*clips.Recommendation, error) {
	return nil, errors.New("injected clip store: unexpected FindAndMarkPreAnalysisFailed")
}

func (s *mediaPolarClipStore) CreateFailedRecommendation(context.Context, *clips.Recommendation) error {
	return errors.New("injected clip store: unexpected CreateFailedRecommendation")
}

func (s *mediaPolarClipStore) UpdateLastAnalyzedAt(_ context.Context, channelID string, now time.Time) error {
	s.updateLastCalls++
	s.updateLastChannel = channelID
	s.updateLastNow = now
	return nil
}

type mediaPolarClipUsers struct {
	user  *clips.User
	calls int
}

func (u *mediaPolarClipUsers) FindUserByChannelID(_ context.Context, _ string) (*clips.User, error) {
	u.calls++
	if u.user == nil {
		return nil, nil
	}
	copied := *u.user
	return &copied, nil
}

type mediaPolarClipNotifier struct {
	calls         int
	lastRecID     string
	lastChannelID string
	lastChannel   string
}

func (n *mediaPolarClipNotifier) SendClipCompletionNotification(_ context.Context, rec *clips.Recommendation, _ *clips.User, channelID, channel string) error {
	n.calls++
	if rec != nil {
		n.lastRecID = rec.ID
	}
	n.lastChannelID = channelID
	n.lastChannel = channel
	return nil
}

type mediaPolarClipCreditsGetter struct {
	calls int
}

func (c *mediaPolarClipCreditsGetter) GetAiCredits(context.Context, *clips.User, string) (clips.AiCreditsData, error) {
	c.calls++
	return clips.AiCreditsData{}, errors.New("injected clip credits: GetAiCredits must not be called with verifyBalance=false")
}

func mediaPolarClipExpectedMetadata(channel, externalID string) map[string]any {
	// Independent values derived from bb6f4075 chargeCredits: cost passed as
	// credits/1000 = 2.75 cents, generic branch centsToUsd -> 0.0275 USD, credits
	// ceil(cost*1000) = 2750, and no _cost on the generic branch.
	return map[string]any{
		"cost":            0.0275,
		"currency":        "usd",
		"credits":         float64(2750),
		"reason":          "vod_clip_recommendation",
		"schema_version":  float64(1),
		"pricing_version": "legacy-polar-math-v1",
		"entry_id":        externalID,
		"request_id":      externalID,
		"entry_kind":      "usage",
		"category":        "clip_recommendation",
		"operation":       "analyze_vod",
		"usage_source":    "clip_recommendation",
		"provider":        "openrouter",
		"channel_id":      channel,
		"resource_type":   "vod_analysis",
		"resource_id":     externalID,
	}
}

func mediaPolarClipExpectedReceipt(channel, customerID, externalID string) map[string]any {
	return map[string]any{
		"channelID":      channel,
		"customerId":     customerID,
		"id":             externalID,
		"requestId":      externalID,
		"occurredAt":     mediaPolarNowText,
		"entryKind":      "usage",
		"category":       "clip_recommendation",
		"operation":      "analyze_vod",
		"source":         "clip_recommendation",
		"adjustmentType": nil,
		"provider":       "openrouter",
		"model":          nil,
		"quantity":       nil,
		"unit":           nil,
		"credits":        float64(2750),
		"resourceType":   "vod_analysis",
		"resourceId":     externalID,
		"itemized":       true,
		"enqueuedAt":     mediaPolarNowText,
	}
}

func mediaPolarVodClipInjected(m *mediaCase) {
	const label = "injected clips immediate Polar recovery billing"
	mediaPolarRememberSecrets(m.s)
	externalID := "clip-recommendation-charge:" + mediaPolarClipQueueJob
	mediaPolarResetState(m, mediaPolarClipChannel, externalID)
	mediaPolarSeedCredits(m, mediaPolarClipChannel, mediaPolarClipSeedUsed, mediaPolarClipSeedMoney)

	clock := newMediaPolarClock()
	logger := &mediaPolarLogger{}
	doer := newMediaPolarFakeDoer()
	env := mediaPolarEnv(m.s, "vod-clip-recommender", clock, doer, logger)
	polarClient := polar.New(env)
	creditsGetter := &mediaPolarClipCreditsGetter{}
	billing := clips.NewBillingService(creditsGetter, polarClient)

	analysisAt := mediaPolarNow.Add(-30 * time.Minute)
	createdAt := mediaPolarNow.Add(-time.Hour)
	store := newMediaPolarClipStore(&clips.Recommendation{
		ID:                    mediaPolarClipRecordID,
		ChannelID:             mediaPolarClipChannel,
		Channel:               "Streamer ñandú😀",
		SessionID:             "session-clip-ñ😀",
		StreamID:              "stream-clip-ñ😀",
		VodID:                 "vod-clip-ñ😀",
		VodURL:                "https://fixture.invalid/vod.mp4",
		Source:                "stream_offline",
		Status:                "completed",
		RequestedBy:           "injected-media",
		QueueJobID:            mediaPolarClipQueueJob,
		ModelID:               clips.ClipRecommendationModelID,
		VodDurationMinutes:    90,
		CostCredits:           mediaPolarClipCredits,
		BillingStatus:         "failed",
		ChargeError:           "earlier failure",
		AnalysisCompletedAt:   &analysisAt,
		CompletedAt:           &analysisAt,
		BillingAttemptCount:   0,
		NotificationStatus:    "pending",
		CandidateCount:        1,
		ApprovedCount:         1,
		Candidates:            []clips.Candidate{},
		CreatedAt:             createdAt,
		UpdatedAt:             createdAt,
		PreviewCleanupPending: false,
	})
	users := &mediaPolarClipUsers{user: &clips.User{
		Name:            "Streamer ñandú😀",
		Language:        "es",
		PolarCustomerID: mediaPolarClipCustomer,
		PlanTier:        "premium",
		Accounts: []clips.UserAccount{{
			Type: "twitch",
			ID:   mediaPolarClipChannel,
			Name: "Streamer ñandú😀",
		}},
	}}
	notifier := &mediaPolarClipNotifier{}
	runner := clips.NewRunner(clips.WorkflowDependencies{
		Store:    store,
		Users:    users,
		Billing:  billing,
		Notifier: notifier,
		Log:      logger,
	}, clips.WorkflowConfig{
		BillingRetryDelay:      6 * time.Hour,
		NotificationRetryDelay: time.Hour,
	})
	runner.Clock = clock
	input := clips.WorkflowInput{
		ChannelID:          mediaPolarClipChannel,
		Channel:            "Streamer ñandú😀",
		SessionID:          "session-clip-ñ😀",
		StreamID:           "stream-clip-ñ😀",
		VodID:              "vod-clip-ñ😀",
		VodURL:             "https://fixture.invalid/vod.mp4",
		Source:             "recovery",
		RequestedBy:        "injected-media",
		QueueJobID:         mediaPolarClipQueueJob,
		VodDurationMinutes: 90,
		RecoveryOnly:       true,
	}

	// First recovery attempt: Polar rejects the immediate event, so the runner
	// records a failed billing attempt and must not debit or enqueue a receipt.
	doer.Push(http.StatusServiceUnavailable, "polar down")
	first, err := runner.Run(m.ctx, input)
	m.noErr(err, "%s first run", label)
	m.require(first.Error && first.Status == "completed" && first.Phase == "billing" &&
		first.Retryable != nil && *first.Retryable, "%s first result=%+v", label, first)
	m.require(first.Message == "Clip analysis completed but billing failed: Polar API error 503",
		"%s first message=%q", label, first.Message)
	m.require(first.RecommendationID == mediaPolarClipRecordID, "%s first recommendationID=%q", label, first.RecommendationID)
	m.require(creditsGetter.calls == 0, "%s verifyBalance=false still read credits %d times", label, creditsGetter.calls)

	saved := store.snapshot()
	m.require(saved != nil && saved.BillingStatus == "failed", "%s first saved billingStatus=%+v", label, saved)
	m.require(saved.ChargeError == "Polar API error 503", "%s first chargeError=%q", label, saved.ChargeError)
	m.require(saved.BillingAttemptCount == 1, "%s first billingAttemptCount=%v want 1", label, saved.BillingAttemptCount)
	m.require(saved.ChargedAt == nil, "%s first chargedAt=%v want nil", label, saved.ChargedAt)
	m.require(saved.BillingLastAttemptAt != nil && saved.BillingLastAttemptAt.Equal(mediaPolarNow),
		"%s first billingLastAttemptAt=%v want %s", label, saved.BillingLastAttemptAt, mediaPolarNowText)
	m.require(saved.BillingNextRetryAt != nil && saved.BillingNextRetryAt.Equal(mediaPolarNow.Add(6*time.Hour)),
		"%s first billingNextRetryAt=%v want +6h", label, saved.BillingNextRetryAt)
	m.require(users.calls == 1 && store.updateLastCalls == 0 && notifier.calls == 0,
		"%s first side effects users=%d update=%d notify=%d", label, users.calls, store.updateLastCalls, notifier.calls)

	calls := doer.Calls()
	m.require(len(calls) == 1 && doer.Pending() == 0, "%s first HTTP calls=%d pending=%d want 1/0", label, len(calls), doer.Pending())
	mediaPolarRequirePolarCall(m, calls[0], label+" failed ingest")
	firstEvents := mediaPolarParseIngest(m, calls[0].Body, label+" failed ingest")
	m.require(len(firstEvents) == 1, "%s first events=%d want 1", label, len(firstEvents))
	m.require(firstEvents[0].Name == "ai_usage" && firstEvents[0].CustomerID == mediaPolarClipCustomer &&
		firstEvents[0].ExternalID == externalID, "%s first event envelope=%+v", label, firstEvents[0])
	mediaPolarRequireExactMap(m, firstEvents[0].Metadata, mediaPolarClipExpectedMetadata(mediaPolarClipChannel, externalID), label+" failed event metadata")
	m.require(strings.Contains(calls[0].Body, mediaPolarClipQueueJob), "%s first wire body escaped UTF-8 id: %q", label, calls[0].Body)

	mediaPolarRequireCreditState(m, mediaPolarClipChannel, mediaPolarClipSeedUsed, mediaPolarClipSeedMoney,
		mediaPolarSeedUpdatedAt, false, label+" failure")
	mediaPolarRequireMarker(m, mediaPolarClipChannel, externalID, false)
	m.require(len(mediaPolarReceiptList(m)) == 0, "%s failure enqueued a receipt", label)
	mediaPolarRequireNoIngestLock(m, mediaPolarClipChannel, label+" failure")
	mediaPolarRequireNoExhaust(m, mediaPolarClipChannel, label+" failure")
	mediaPolarRequireEventQueueAbsent(m, mediaPolarClipChannel, label+" failure")
	mediaPolarRequireListCount(m, mediaPolarReceiptQueue, 0, label+" failure receipt queue")

	// Second recovery attempt: Polar accepts the same stable external ID. The
	// local debit and receipt project once, and the notification/workflow
	// recovery completes.
	doer.Push(http.StatusOK, `{"inserted":1,"duplicates":0}`)
	second, err := runner.Run(m.ctx, input)
	m.noErr(err, "%s second run", label)
	m.require(!second.Error && second.Status == "completed" && second.Message == "Clip recommendation billing recovered",
		"%s second result=%+v", label, second)
	m.require(second.RecommendationID == mediaPolarClipRecordID && second.CandidateCount != nil && *second.CandidateCount == 1 &&
		second.ApprovedCount != nil && *second.ApprovedCount == 1, "%s second result counts=%+v", label, second)

	saved = store.snapshot()
	m.require(saved != nil && saved.BillingStatus == "charged" && saved.ChargeError == "",
		"%s second saved billing=%+v", label, saved)
	m.require(saved.BillingAttemptCount == 2, "%s second billingAttemptCount=%v want 2", label, saved.BillingAttemptCount)
	m.require(saved.ChargedAt != nil && saved.ChargedAt.Equal(mediaPolarNow), "%s second chargedAt=%v want %s", label, saved.ChargedAt, mediaPolarNowText)
	m.require(saved.BillingNextRetryAt == nil, "%s second billingNextRetryAt=%v want nil", label, saved.BillingNextRetryAt)
	m.require(saved.BillingLastAttemptAt != nil && saved.BillingLastAttemptAt.Equal(mediaPolarNow),
		"%s second billingLastAttemptAt=%v want %s", label, saved.BillingLastAttemptAt, mediaPolarNowText)
	m.require(users.calls == 2 && creditsGetter.calls == 0, "%s second calls users=%d creditsGetter=%d", label, users.calls, creditsGetter.calls)
	m.require(store.updateLastCalls == 1 && store.updateLastChannel == mediaPolarClipChannel && store.updateLastNow.Equal(mediaPolarNow),
		"%s second update last analyzed=%d channel=%q now=%s", label, store.updateLastCalls, store.updateLastChannel, store.updateLastNow)
	m.require(notifier.calls == 1 && notifier.lastRecID == mediaPolarClipRecordID && notifier.lastChannelID == mediaPolarClipChannel,
		"%s second notifier=%+v", label, notifier)

	calls = doer.Calls()
	m.require(len(calls) == 2 && doer.Pending() == 0, "%s second HTTP calls=%d pending=%d want 2/0", label, len(calls), doer.Pending())
	mediaPolarRequirePolarCall(m, calls[1], label+" retry success")
	secondEvents := mediaPolarParseIngest(m, calls[1].Body, label+" retry success")
	m.require(len(secondEvents) == 1, "%s second events=%d want 1", label, len(secondEvents))
	m.require(secondEvents[0].Name == "ai_usage" && secondEvents[0].CustomerID == mediaPolarClipCustomer &&
		secondEvents[0].ExternalID == externalID, "%s second event envelope=%+v", label, secondEvents[0])
	mediaPolarRequireExactMap(m, secondEvents[0].Metadata, mediaPolarClipExpectedMetadata(mediaPolarClipChannel, externalID), label+" retry event metadata")
	m.require(calls[0].Body == calls[1].Body, "%s retry ingest body changed across failure/success", label)

	mediaPolarRequireCreditState(m, mediaPolarClipChannel, mediaPolarClipSeedUsed+mediaPolarClipCredits, mediaPolarClipSeedMoney-mediaPolarClipCredits,
		mediaPolarNowText, true, label+" success")
	mediaPolarRequireMarker(m, mediaPolarClipChannel, externalID, true)
	receipts := mediaPolarReceiptList(m)
	m.require(len(receipts) == 1, "%s success receipts=%d want 1", label, len(receipts))
	mediaPolarRequireExactMap(m, receipts[0], mediaPolarClipExpectedReceipt(mediaPolarClipChannel, mediaPolarClipCustomer, externalID), label+" receipt")
	mediaPolarRequireNoIngestLock(m, mediaPolarClipChannel, label+" success")
	mediaPolarRequireNoExhaust(m, mediaPolarClipChannel, label+" success")
	mediaPolarRequireEventQueueAbsent(m, mediaPolarClipChannel, label+" success")

	mediaPolarInjectedPass("vod-clip-recommender", "immediate Polar failure no-debit, stable retry key, success event units/debit/receipt")
}
