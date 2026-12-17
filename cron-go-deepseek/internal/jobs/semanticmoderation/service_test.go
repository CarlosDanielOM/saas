package semanticmoderation

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/moderation"
	"dimacron/internal/platform"
)

type testClock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *testClock) Now() time.Time { return c.now }

func (c *testClock) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	ch <- c.now.Add(d)
	return ch
}

func (c *testClock) Sleep(_ context.Context, d time.Duration) error {
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

type completeCall struct {
	decision     string
	result       moderation.SemanticResult
	price        moderation.SemanticPriceResult
	chargeStatus string
	externalID   string
	customerID   string
	started      time.Time
	now          time.Time
}

type lateCall struct {
	decision string
	result   moderation.SemanticResult
	started  time.Time
	now      time.Time
}

type unavailableCall struct {
	decisionID string
	started    time.Time
	now        time.Time
}

type evalCall struct {
	decision    *moderation.ModerationDecision
	model       string
	broadcaster string
}

type genCall struct {
	terms     []string
	channelID string
	timeout   time.Duration
}

type pushCall struct {
	jobID string
	model string
	usage map[string]any
}

type saveCacheCall struct {
	channelID string
	entry     moderation.GeneratedVariation
	model     string
	expiresAt time.Time
}

type completeJobCall struct {
	job     *moderation.VariationJob
	entries []moderation.GeneratedVariation
	now     time.Time
}

type failJobCall struct {
	id        string
	fromState string
	code      string
}

type quotaCall struct {
	channelID    string
	missingWords int
}

type fakeDeps struct {
	claimDecision *moderation.ModerationDecision
	claimErr      error
	claimCalls    int

	owner    *moderation.Owner
	ownerErr error
	settings *moderation.ChannelModerationSettings
	setErr   error

	exhausted      bool
	exhaustedErr   error
	exhaustedCalls int

	credits       moderation.AICredits
	creditsErr    error
	creditsCalls  int
	creditTimeout time.Duration

	evalResult moderation.SemanticResult
	evalCalls  []evalCall

	completeModified *bool
	completeErr      error
	completeCalls    []completeCall

	lateErr   error
	lateCalls []lateCall

	markUnavailableErr   error
	markUnavailableCalls []unavailableCall

	maintainExpireErr   error
	maintainExpireCalls []time.Time
	charges             []*moderation.ModerationDecision
	chargesErr          error

	sendDelivery platform.Delivery
	sendErr      error
	sent         []platform.AIUsage

	markRecordedErr error
	recordedIDs     []string

	expireErr     error
	expireCalls   []time.Time
	claimJob      *moderation.VariationJob
	claimJobErr   error
	claimJobCalls int

	planTier      string
	planTierErr   error
	planTierCalls []string

	saved      map[string]moderation.GeneratedVariation
	savedErr   error
	savedCalls []string

	generateFn    func(context.Context, []string, string, time.Duration) (moderation.GeneratedVariationsResult, error)
	generateCalls []genCall

	pushErr   error
	pushCalls []pushCall
	saveErr   error
	saveCalls []saveCacheCall

	completeJobErr   error
	completeJobCalls []completeJobCall
	failErr          error
	failCalls        []failJobCall

	jobs       map[string]*moderation.VariationJob
	findErr    error
	reserveErr error
	createDup  bool
	createErr  error
	created    []moderation.VariationJob

	quotaDeny   bool
	quotaErr    error
	quotaCalls  []quotaCall
	seedErr     error
	seedCalls   []moderation.GeneratedVariation
	seedJobID   string
	seedRewrote []moderation.GeneratedVariation
}

func newFakeDeps() *fakeDeps {
	return &fakeDeps{jobs: map[string]*moderation.VariationJob{}}
}

func (d *fakeDeps) ClaimPendingDecision(context.Context, time.Time) (*moderation.ModerationDecision, error) {
	d.claimCalls++
	return d.claimDecision, d.claimErr
}

func (d *fakeDeps) LoadOwner(context.Context, string) (*moderation.Owner, error) {
	return d.owner, d.ownerErr
}

func (d *fakeDeps) LoadSettings(context.Context, string) (*moderation.ChannelModerationSettings, error) {
	return d.settings, d.setErr
}

func (d *fakeDeps) IsAICreditsExhausted(context.Context, string) (bool, error) {
	d.exhaustedCalls++
	return d.exhausted, d.exhaustedErr
}

func (d *fakeDeps) GetAICredits(_ context.Context, _ *moderation.Owner, _ string, timeout time.Duration) (moderation.AICredits, error) {
	d.creditsCalls++
	d.creditTimeout = timeout
	return d.credits, d.creditsErr
}

func (d *fakeDeps) EvaluateSemantic(_ context.Context, decision *moderation.ModerationDecision, model, broadcaster string) moderation.SemanticResult {
	d.evalCalls = append(d.evalCalls, evalCall{decision: decision, model: model, broadcaster: broadcaster})
	return d.evalResult
}

func (d *fakeDeps) CompleteDecision(_ context.Context, decision *moderation.ModerationDecision, result moderation.SemanticResult, price moderation.SemanticPriceResult, chargeStatus, externalID, customerID string, started, now time.Time) (bool, error) {
	d.completeCalls = append(d.completeCalls, completeCall{
		decision: decision.ID, result: result, price: price, chargeStatus: chargeStatus,
		externalID: externalID, customerID: customerID, started: started, now: now,
	})
	if d.completeErr != nil {
		return false, d.completeErr
	}
	if d.completeModified != nil {
		return *d.completeModified, nil
	}
	return true, nil
}

func (d *fakeDeps) RecordLateScores(_ context.Context, decision *moderation.ModerationDecision, result moderation.SemanticResult, started, now time.Time) error {
	d.lateCalls = append(d.lateCalls, lateCall{decision: decision.ID, result: result, started: started, now: now})
	return d.lateErr
}

func (d *fakeDeps) MarkDecisionUnavailable(_ context.Context, decisionID string, started, now time.Time) error {
	d.markUnavailableCalls = append(d.markUnavailableCalls, unavailableCall{decisionID: decisionID, started: started, now: now})
	return d.markUnavailableErr
}

func (d *fakeDeps) MaintainExpire(_ context.Context, now time.Time) error {
	d.maintainExpireCalls = append(d.maintainExpireCalls, now)
	return d.maintainExpireErr
}

func (d *fakeDeps) ListPendingCharges(context.Context) ([]*moderation.ModerationDecision, error) {
	return d.charges, d.chargesErr
}

func (d *fakeDeps) SendUsage(_ context.Context, usage platform.AIUsage) (platform.Delivery, error) {
	d.sent = append(d.sent, usage)
	return d.sendDelivery, d.sendErr
}

func (d *fakeDeps) MarkChargeRecorded(_ context.Context, decisionID string) error {
	d.recordedIDs = append(d.recordedIDs, decisionID)
	return d.markRecordedErr
}

func (d *fakeDeps) ExpireVariationJobs(_ context.Context, now time.Time) error {
	d.expireCalls = append(d.expireCalls, now)
	return d.expireErr
}

func (d *fakeDeps) ClaimVariationJob(_ context.Context, _ time.Time) (*moderation.VariationJob, error) {
	d.claimJobCalls++
	return d.claimJob, d.claimJobErr
}

func (d *fakeDeps) LoadVariationPlanTier(_ context.Context, channelID string) (string, error) {
	d.planTierCalls = append(d.planTierCalls, channelID)
	return d.planTier, d.planTierErr
}

func (d *fakeDeps) SavedVariations(_ context.Context, channelID string, _ []string, _ []moderation.ModerationRule) (map[string]moderation.GeneratedVariation, error) {
	d.savedCalls = append(d.savedCalls, channelID)
	if d.savedErr != nil {
		return nil, d.savedErr
	}
	out := make(map[string]moderation.GeneratedVariation, len(d.saved))
	for key, value := range d.saved {
		out[key] = value
	}
	return out, nil
}

func (d *fakeDeps) GenerateVariations(ctx context.Context, terms []string, channelID string, timeout time.Duration) (moderation.GeneratedVariationsResult, error) {
	d.generateCalls = append(d.generateCalls, genCall{terms: append([]string{}, terms...), channelID: channelID, timeout: timeout})
	if d.generateFn != nil {
		return d.generateFn(ctx, terms, channelID, timeout)
	}
	return moderation.GeneratedVariationsResult{}, nil
}

func (d *fakeDeps) PushProviderUsage(_ context.Context, jobID, model string, usage map[string]any) error {
	d.pushCalls = append(d.pushCalls, pushCall{jobID: jobID, model: model, usage: usage})
	return d.pushErr
}

func (d *fakeDeps) SaveVariationCache(_ context.Context, channelID string, entry moderation.GeneratedVariation, model string, expiresAt time.Time) error {
	d.saveCalls = append(d.saveCalls, saveCacheCall{channelID: channelID, entry: entry, model: model, expiresAt: expiresAt})
	return d.saveErr
}

func (d *fakeDeps) CompleteVariationJob(_ context.Context, job *moderation.VariationJob, entries []moderation.GeneratedVariation, now time.Time) error {
	d.completeJobCalls = append(d.completeJobCalls, completeJobCall{job: job, entries: entries, now: now})
	return d.completeJobErr
}

func (d *fakeDeps) FailVariationJob(_ context.Context, id, fromState, code string) error {
	d.failCalls = append(d.failCalls, failJobCall{id: id, fromState: fromState, code: code})
	if d.failErr != nil {
		return d.failErr
	}
	if job := d.jobs[id]; job != nil && job.State == fromState {
		job.State = "failed"
		job.Error = code
	}
	return nil
}

func (d *fakeDeps) FindVariationJob(_ context.Context, id string) (*moderation.VariationJob, error) {
	if d.findErr != nil {
		return nil, d.findErr
	}
	job := d.jobs[id]
	if job == nil {
		return nil, nil
	}
	copied := *job
	return &copied, nil
}

func (d *fakeDeps) ReserveFailedVariationJob(_ context.Context, id string, deadline time.Time) (*moderation.VariationJob, error) {
	if d.reserveErr != nil {
		return nil, d.reserveErr
	}
	job := d.jobs[id]
	if job == nil || job.State != "failed" {
		return nil, nil
	}
	job.State = "reserved"
	job.Error = ""
	job.Deadline = deadline
	job.Attempts++
	copied := *job
	return &copied, nil
}

func (d *fakeDeps) CreateVariationJob(_ context.Context, job moderation.VariationJob) (bool, error) {
	if d.createErr != nil {
		return false, d.createErr
	}
	d.created = append(d.created, job)
	if d.createDup {
		return true, nil
	}
	copied := job
	d.jobs[job.ID] = &copied
	return false, nil
}

func (d *fakeDeps) ClaimVariationQuota(_ context.Context, channelID string, missingWords int) (bool, error) {
	d.quotaCalls = append(d.quotaCalls, quotaCall{channelID: channelID, missingWords: missingWords})
	if d.quotaErr != nil {
		return false, d.quotaErr
	}
	if d.quotaDeny {
		return false, nil
	}
	return true, nil
}

func (d *fakeDeps) SeedVariationJob(_ context.Context, id string, entries []moderation.GeneratedVariation) error {
	d.seedJobID = id
	d.seedCalls = entries
	if d.seedErr != nil {
		return d.seedErr
	}
	if job := d.jobs[id]; job != nil && job.State == "reserved" {
		job.State = "pending"
		job.Entries = append([]moderation.GeneratedVariation{}, entries...)
	}
	return nil
}

var testNow = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

func testService(deps *fakeDeps, clock *testClock) *Service {
	return NewService(deps, clock, loadConfig(nil))
}

func spamDecision(reviewSource string, settingsVersion int64, now time.Time) *moderation.ModerationDecision {
	return &moderation.ModerationDecision{
		ID:              "dec-id",
		ChannelID:       "ch-é",
		UserID:          "user-1",
		Username:        "viewer",
		MessageID:       "msg-1",
		MessageText:     "Café 🎉 世界",
		RuleID:          moderation.SpamRuleID,
		Rule:            moderation.SpamRuleForContext(nil, nil, ""),
		SettingsVersion: settingsVersion,
		ReviewSource:    reviewSource,
		Deadline:        now.Add(4 * time.Second),
		Context:         []moderation.ModerationContextMessage{},
		Matches:         []moderation.ModerationMatch{},
	}
}

func customDecision(now time.Time) *moderation.ModerationDecision {
	return &moderation.ModerationDecision{
		ID:          "dec-id",
		ChannelID:   "ch-é",
		Username:    "viewer",
		MessageText: "Café 🎉 世界",
		RuleID:      "custom",
		Rule: moderation.ModerationRule{
			ID:       "custom",
			Semantic: &moderation.SemanticPolicy{Enabled: true, Policy: "Prohibit negative behavior.", Examples: []moderation.SemanticExample{}},
		},
		SettingsVersion: 1,
		ReviewSource:    "rule",
		Deadline:        now.Add(4 * time.Second),
		Context:         []moderation.ModerationContextMessage{},
		Matches:         []moderation.ModerationMatch{},
	}
}

func TestProcessNextSemanticDecisionBranches(t *testing.T) {
	t.Run("no decision", func(t *testing.T) {
		deps := newFakeDeps()
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil || processed || deps.claimCalls != 1 {
			t.Fatalf("no decision: processed=%v err=%v calls=%d", processed, err, deps.claimCalls)
		}
	})
	t.Run("claim error propagates", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimErr = errors.New("mongo down")
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err == nil || processed {
			t.Fatalf("claim error: processed=%v err=%v", processed, err)
		}
	})
	t.Run("policy changed", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.settings = &moderation.ChannelModerationSettings{Enabled: true, SettingsVersion: 2, Rules: []moderation.ModerationRule{{ID: "custom", Enabled: true}}}
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil || !processed || len(deps.completeCalls) != 1 || len(deps.evalCalls) != 0 {
			t.Fatalf("policy changed: processed=%v err=%v complete=%+v eval=%+v", processed, err, deps.completeCalls, deps.evalCalls)
		}
		call := deps.completeCalls[0]
		if call.result.Status != "policy_changed" || call.result.Verdict != "uncertain" || call.price.Credits != 0 || call.chargeStatus != "none" || call.customerID != "" || call.externalID != "moderation:dec-id" {
			t.Fatalf("complete call = %+v", call)
		}
	})
	t.Run("spam first message included tracked cost", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = spamDecision("first_message", 0, testNow)
		deps.owner = &moderation.Owner{PlanTier: "free", PolarSHCustomerID: "cust-é", Accounts: []moderation.OwnerAccount{{Type: "twitch", ID: "ch-é", Name: "Stored_É"}}}
		deps.evalResult = moderation.SemanticResult{Verdict: "allow", Status: "completed", Scores: map[string]any{"violation": 0.01}, Model: moderation.SpamClassifierModel, Provider: "openrouter", ProviderRequestID: "id", InputTokens: 150, Cost: 0.000155}
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil || !processed || len(deps.evalCalls) != 1 || len(deps.completeCalls) != 1 {
			t.Fatalf("included: processed=%v err=%v eval=%+v complete=%+v", processed, err, deps.evalCalls, deps.completeCalls)
		}
		if deps.exhaustedCalls != 0 || deps.creditsCalls != 0 {
			t.Fatal("included review must not read credits")
		}
		eval := deps.evalCalls[0]
		if eval.model != moderation.SpamClassifierModel || eval.broadcaster != "Stored_É" {
			t.Fatalf("eval call = %+v", eval)
		}
		complete := deps.completeCalls[0]
		if complete.chargeStatus != "pending" || complete.customerID != "cust-é" || complete.price.Credits != 0 || complete.price.BillableCostUSD != 0 {
			t.Fatalf("included complete = %+v", complete)
		}
	})
	t.Run("spam continuous paid without credits uses Lite", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = spamDecision("spam_continuous", 1, testNow)
		deps.settings = &moderation.ChannelModerationSettings{SettingsVersion: 1, SpamProtection: &moderation.SpamProtection{Enabled: true, ReviewAllMessages: true}}
		deps.owner = &moderation.Owner{PlanTier: "premium", PolarSHCustomerID: "cust", Accounts: []moderation.OwnerAccount{{Type: "twitch", ID: "ch-é", Name: "Name"}}}
		deps.credits = moderation.AICredits{Available: false, Status: "unavailable"}
		deps.evalResult = moderation.SemanticResult{Verdict: "allow", Status: "completed", InputTokens: 150, Cost: 0.000155}
		clock := &testClock{now: testNow}
		if processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background()); err != nil || !processed {
			t.Fatalf("spam lite: %v %v", processed, err)
		}
		if deps.exhaustedCalls != 1 || deps.creditsCalls != 1 || deps.creditTimeout != creditReadTimeout {
			t.Fatalf("credit reads = %d %d %s", deps.exhaustedCalls, deps.creditsCalls, deps.creditTimeout)
		}
		if len(deps.evalCalls) != 1 || deps.evalCalls[0].model != moderation.SemanticModel {
			t.Fatalf("eval calls = %+v", deps.evalCalls)
		}
		complete := deps.completeCalls[0]
		if complete.chargeStatus != "none" || complete.price.Credits != 0 || complete.customerID != "" {
			t.Fatalf("spam lite complete = %+v", complete)
		}
	})
	t.Run("spam continuous paid with credits uses classifier and charges", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = spamDecision("spam_continuous", 1, testNow)
		deps.settings = &moderation.ChannelModerationSettings{SettingsVersion: 1, SpamProtection: &moderation.SpamProtection{Enabled: true, ReviewAllMessages: true}}
		deps.owner = &moderation.Owner{PlanTier: "premium", PolarSHCustomerID: "cust", Accounts: []moderation.OwnerAccount{{Type: "twitch", ID: "ch-é", Name: "Name"}}}
		deps.credits = moderation.AICredits{Available: true, Status: "available", Balance: 100}
		deps.evalResult = moderation.SemanticResult{Verdict: "violation", Status: "completed", InputTokens: 150, Cost: 0.0000063}
		clock := &testClock{now: testNow}
		_, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if deps.evalCalls[0].model != moderation.SpamClassifierModel {
			t.Fatalf("model = %q", deps.evalCalls[0].model)
		}
		complete := deps.completeCalls[0]
		if complete.chargeStatus != "pending" || complete.price.Credits != 1 || complete.customerID != "cust" {
			t.Fatalf("charged spam = %+v", complete)
		}
	})
	t.Run("custom semantic success and billable", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.settings = &moderation.ChannelModerationSettings{Enabled: true, SettingsVersion: 1, Rules: []moderation.ModerationRule{{ID: "custom", Enabled: true}}}
		deps.owner = &moderation.Owner{PlanTier: "pro", PolarSHCustomerID: "cust", Accounts: []moderation.OwnerAccount{{Type: "twitch", ID: "ch-é", Name: "Owner_Name"}}}
		deps.credits = moderation.AICredits{Available: true, Status: "available", Balance: 50}
		deps.evalResult = moderation.SemanticResult{Verdict: "uncertain", Status: "uncertain", InputTokens: 150, Cost: 0.0000063}
		clock := &testClock{now: testNow}
		_, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if deps.evalCalls[0].model != moderation.SemanticModel || deps.evalCalls[0].broadcaster != "Owner_Name" {
			t.Fatalf("eval = %+v", deps.evalCalls)
		}
		complete := deps.completeCalls[0]
		if complete.chargeStatus != "pending" || complete.price.Credits != 1 || complete.customerID != "cust" {
			t.Fatalf("custom complete = %+v", complete)
		}
	})
	t.Run("custom semantic free plan requires paid plan", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.settings = &moderation.ChannelModerationSettings{Enabled: true, SettingsVersion: 1, Rules: []moderation.ModerationRule{{ID: "custom", Enabled: true}}}
		deps.owner = &moderation.Owner{PlanTier: "free", PolarSHCustomerID: "cust"}
		clock := &testClock{now: testNow}
		_, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(deps.evalCalls) != 0 || deps.completeCalls[0].result.Status != "plan_required" || deps.completeCalls[0].chargeStatus != "none" {
			t.Fatalf("free plan = %+v / %+v", deps.evalCalls, deps.completeCalls)
		}
	})
	t.Run("custom semantic quota exhausted", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.settings = &moderation.ChannelModerationSettings{Enabled: true, SettingsVersion: 1, Rules: []moderation.ModerationRule{{ID: "custom", Enabled: true}}}
		deps.owner = &moderation.Owner{PlanTier: "premium", PolarSHCustomerID: "cust"}
		deps.exhausted = true
		clock := &testClock{now: testNow}
		_, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(deps.evalCalls) != 0 || deps.creditsCalls != 0 || deps.completeCalls[0].result.Status != "quota_exhausted" {
			t.Fatalf("quota = %+v / %+v", deps.evalCalls, deps.completeCalls)
		}
	})
	t.Run("custom semantic credits error falls back unavailable", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.settings = &moderation.ChannelModerationSettings{Enabled: true, SettingsVersion: 1, Rules: []moderation.ModerationRule{{ID: "custom", Enabled: true}}}
		deps.owner = &moderation.Owner{PlanTier: "premium", PolarSHCustomerID: "cust"}
		deps.creditsErr = errors.New("redis down")
		clock := &testClock{now: testNow}
		_, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(deps.evalCalls) != 0 || deps.completeCalls[0].result.Status != "credits_unavailable" {
			t.Fatalf("credits error = %+v / %+v", deps.evalCalls, deps.completeCalls)
		}
	})
	t.Run("late result keeps scores without charge", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.settings = &moderation.ChannelModerationSettings{Enabled: true, SettingsVersion: 1, Rules: []moderation.ModerationRule{{ID: "custom", Enabled: true}}}
		deps.owner = &moderation.Owner{PlanTier: "pro", PolarSHCustomerID: "cust"}
		deps.credits = moderation.AICredits{Available: true, Status: "available", Balance: 100}
		deps.evalResult = moderation.SemanticResult{Verdict: "violation", Status: "completed", InputTokens: 150, Cost: 0.0000063}
		modified := false
		deps.completeModified = &modified
		clock := &testClock{now: testNow}
		if processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background()); err != nil || !processed {
			t.Fatalf("late: %v %v", processed, err)
		}
		if len(deps.lateCalls) != 1 || deps.lateCalls[0].decision != "dec-id" || deps.lateCalls[0].result.Verdict != "violation" {
			t.Fatalf("late calls = %+v", deps.lateCalls)
		}
	})
	t.Run("owner failure marks unavailable", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.ownerErr = errors.New("mongo down")
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err != nil || !processed || len(deps.markUnavailableCalls) != 1 || deps.markUnavailableCalls[0].decisionID != "dec-id" {
			t.Fatalf("owner failure = %v %v %+v", processed, err, deps.markUnavailableCalls)
		}
		if len(deps.completeCalls) != 0 {
			t.Fatal("must not complete after failure")
		}
	})
	t.Run("mark unavailable failure surfaces", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimDecision = customDecision(testNow)
		deps.ownerErr = errors.New("mongo down")
		deps.markUnavailableErr = errors.New("update failed")
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextSemanticDecision(context.Background())
		if err == nil || !processed {
			t.Fatalf("mark failure = %v %v", processed, err)
		}
	})
}

func TestMaintainSemanticDecisionsBilling(t *testing.T) {
	charged := &moderation.ModerationDecision{
		ID: "dec-charged", ChannelID: "ch", UserID: "u", Username: "name", UserLogin: "login", UserLoginPresent: true,
		MessageID: "msg", Model: "respan/span-01-lite", InputTokens: 150, Cost: 0.000155,
		Charge: moderation.Charge{Status: "pending", Credits: 1, BillableCostUSD: moderation.FloatPtr(0.0000063), ExternalID: "moderation:dec-charged", CustomerID: "cust"},
	}
	included := &moderation.ModerationDecision{
		ID: "dec-included", ChannelID: "ch2", UserID: "u2", Username: "name2", MessageID: "msg2", Model: "openai/gpt-6-luna-decisions", InputTokens: 0, Cost: 0.000155,
		Charge: moderation.Charge{Status: "pending", Credits: 0, ExternalID: "moderation:dec-included", CustomerID: "cust2"},
	}
	deps := newFakeDeps()
	deps.charges = []*moderation.ModerationDecision{charged, included}
	deps.sendDelivery = platform.Delivery{Recorded: true}
	clock := &testClock{now: testNow}
	if err := testService(deps, clock).MaintainSemanticDecisions(context.Background()); err != nil {
		t.Fatalf("MaintainSemanticDecisions: %v", err)
	}
	if len(deps.maintainExpireCalls) != 1 || !deps.maintainExpireCalls[0].Equal(testNow) {
		t.Fatalf("expire calls = %+v", deps.maintainExpireCalls)
	}
	if len(deps.sent) != 2 || len(deps.recordedIDs) != 2 || deps.recordedIDs[0] != "dec-charged" || deps.recordedIDs[1] != "dec-included" {
		t.Fatalf("sent=%d recorded=%v", len(deps.sent), deps.recordedIDs)
	}
	chargedUsage := deps.sent[0]
	if chargedUsage.CustomerID != "cust" || chargedUsage.ChannelID != "ch" || chargedUsage.EntryID != "moderation:dec-charged" ||
		chargedUsage.Reason != "contextual_moderation" || chargedUsage.Credits != 1 || chargedUsage.ProviderCostUSD == nil || math.Abs(*chargedUsage.ProviderCostUSD-0.0000063) > 1e-15 {
		t.Fatalf("charged usage = %+v", chargedUsage)
	}
	if chargedUsage.LLM == nil || chargedUsage.LLM.Model != "respan/span-01-lite" || chargedUsage.LLM.PromptTokens != 150 || chargedUsage.LLM.CompletionTokens != 0 || chargedUsage.LLM.TotalTokens != 150 {
		t.Fatalf("charged llm = %+v", chargedUsage.LLM)
	}
	if chargedUsage.Mode != "cache" || chargedUsage.ChargeCredits == nil || !*chargedUsage.ChargeCredits {
		t.Fatalf("charged mode/chargeCredits = %+v", chargedUsage)
	}
	if chargedUsage.Usage["requestId"] != "dec-charged" || chargedUsage.Usage["operation"] != "contextual_moderation" ||
		chargedUsage.Usage["category"] != "other" || chargedUsage.Usage["source"] != "moderation" || chargedUsage.Usage["provider"] != "openrouter" ||
		chargedUsage.Usage["resourceType"] != "llm_generation" || chargedUsage.Usage["resourceId"] != "msg" {
		t.Fatalf("charged usage metadata = %#v", chargedUsage.Usage)
	}
	receipt := chargedUsage.Usage["receipt"].(map[string]any)
	actor := receipt["actor"].(map[string]any)
	if receipt["costUsd"] != 0.000155 || actor["id"] != "u" || actor["login"] != "login" || actor["name"] != "name" {
		t.Fatalf("charged receipt = %#v", receipt)
	}
	includedUsage := deps.sent[1]
	if includedUsage.Credits != 0 || includedUsage.ProviderCostUSD == nil || *includedUsage.ProviderCostUSD != 0.000155 || includedUsage.LLM.Model != "openai/gpt-6-luna-decisions" ||
		includedUsage.Mode != "cache" || includedUsage.ChargeCredits == nil || *includedUsage.ChargeCredits {
		t.Fatalf("included usage = %+v", includedUsage)
	}
	includedReceipt := includedUsage.Usage["receipt"].(map[string]any)
	if includedReceipt["costUsd"] != 0.000155 {
		t.Fatalf("included receipt = %#v", includedReceipt)
	}
	actorWithoutLogin := includedReceipt["actor"].(map[string]any)
	if _, present := actorWithoutLogin["login"]; present {
		t.Fatalf("missing login should be omitted: %#v", actorWithoutLogin)
	}

	failing := newFakeDeps()
	failing.charges = []*moderation.ModerationDecision{charged}
	failing.sendDelivery = platform.Delivery{Recorded: false, Queued: false}
	if err := testService(failing, clock).MaintainSemanticDecisions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(failing.recordedIDs) != 0 {
		t.Fatal("failed send must not mark recorded")
	}
	queued := newFakeDeps()
	queued.charges = []*moderation.ModerationDecision{charged}
	queued.sendDelivery = platform.Delivery{Queued: true}
	if err := testService(queued, clock).MaintainSemanticDecisions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(queued.recordedIDs) != 1 {
		t.Fatal("durably queued event should mark recorded")
	}
	expireFailure := newFakeDeps()
	expireFailure.maintainExpireErr = errors.New("expire failed")
	if err := testService(expireFailure, clock).MaintainSemanticDecisions(context.Background()); err == nil {
		t.Fatal("expire failure was swallowed")
	}
	markFailure := newFakeDeps()
	markFailure.charges = []*moderation.ModerationDecision{charged}
	markFailure.sendDelivery = platform.Delivery{Recorded: true}
	markFailure.markRecordedErr = errors.New("update failed")
	if err := testService(markFailure, clock).MaintainSemanticDecisions(context.Background()); err == nil {
		t.Fatal("mark failure was swallowed")
	}
}

func TestProcessNextVariationJob(t *testing.T) {
	t.Run("no job", func(t *testing.T) {
		deps := newFakeDeps()
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextVariationJob(context.Background())
		if err != nil || processed || len(deps.expireCalls) != 1 || deps.claimJobCalls != 1 {
			t.Fatalf("no job = %v %v", processed, err)
		}
	})
	t.Run("plan required", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimJob = &moderation.VariationJob{ID: "job1", ChannelID: "ch", Terms: []string{"fuck"}, Deadline: testNow.Add(time.Minute)}
		deps.planTier = "free"
		clock := &testClock{now: testNow}
		_, err := testService(deps, clock).ProcessNextVariationJob(context.Background())
		if err != nil || len(deps.failCalls) != 1 || deps.failCalls[0].code != "plan_required" || deps.failCalls[0].fromState != "processing" {
			t.Fatalf("plan required = %+v %v", deps.failCalls, err)
		}
	})
	t.Run("generation fills missing and caches entries", func(t *testing.T) {
		cached, buildErr := moderation.BuildVariation("fuck", nil)
		if buildErr != nil {
			t.Fatal(buildErr)
		}
		job := &moderation.VariationJob{ID: "job1", ChannelID: "ch", Terms: []string{"fuck", "rinn"}, Deadline: testNow.Add(5 * time.Minute), Entries: []moderation.GeneratedVariation{}}
		deps := newFakeDeps()
		deps.claimJob = job
		deps.planTier = "premium"
		deps.saved = map[string]moderation.GeneratedVariation{"fuck": cached}
		deps.generateFn = func(_ context.Context, terms []string, channelID string, timeout time.Duration) (moderation.GeneratedVariationsResult, error) {
			if !reflect.DeepEqual(terms, []string{"rinn"}) || channelID != "ch" || timeout != variationMaxCallTime {
				t.Fatalf("generate args = %v %s %s", terms, channelID, timeout)
			}
			entry, err := moderation.BuildVariation("rinn", []any{"rin"})
			if err != nil {
				t.Fatal(err)
			}
			return moderation.GeneratedVariationsResult{Model: variationModelTest(), Usage: map[string]any{"prompt_tokens": 200, "cost": 0.00004}, Entries: []moderation.GeneratedVariation{entry}}, nil
		}
		clock := &testClock{now: testNow}
		processed, err := testService(deps, clock).ProcessNextVariationJob(context.Background())
		if err != nil || !processed || len(deps.generateCalls) != 1 || len(deps.failCalls) != 0 {
			t.Fatalf("generate: processed=%v err=%v gen=%+v fail=%+v", processed, err, deps.generateCalls, deps.failCalls)
		}
		if len(deps.pushCalls) != 1 || deps.pushCalls[0].jobID != "job1" || deps.pushCalls[0].model != variationModelTest() {
			t.Fatalf("push calls = %+v", deps.pushCalls)
		}
		if cost, ok := deps.pushCalls[0].usage["cost"].(float64); !ok || math.Abs(cost-0.00004) > 1e-12 {
			t.Fatalf("pushed usage = %#v", deps.pushCalls[0].usage)
		}
		if len(deps.saveCalls) != 1 || deps.saveCalls[0].channelID != "ch" || deps.saveCalls[0].entry.Term != "rinn" || deps.saveCalls[0].model != variationModelTest() ||
			!deps.saveCalls[0].expiresAt.Equal(testNow.Add(180*24*time.Hour)) {
			t.Fatalf("save calls = %+v", deps.saveCalls)
		}
		if len(deps.completeJobCalls) != 1 || len(deps.completeJobCalls[0].entries) != 2 || deps.completeJobCalls[0].entries[0].Term != "fuck" || deps.completeJobCalls[0].entries[1].Term != "rinn" {
			t.Fatalf("complete job = %+v", deps.completeJobCalls)
		}
	})
	t.Run("chunks over twenty and records provider usage per chunk", func(t *testing.T) {
		terms := make([]string, 21)
		for i := range terms {
			terms[i] = "word" + itoa(i)
		}
		job := &moderation.VariationJob{ID: "job2", ChannelID: "ch", Terms: terms, Deadline: testNow.Add(5 * time.Minute)}
		deps := newFakeDeps()
		deps.claimJob = job
		deps.planTier = "pro"
		var calls [][]string
		deps.generateFn = func(_ context.Context, chunk []string, _ string, _ time.Duration) (moderation.GeneratedVariationsResult, error) {
			calls = append(calls, append([]string{}, chunk...))
			entries := make([]moderation.GeneratedVariation, 0, len(chunk))
			for _, term := range chunk {
				entry, err := moderation.BuildVariation(term, nil)
				if err != nil {
					t.Fatal(err)
				}
				entries = append(entries, entry)
			}
			return moderation.GeneratedVariationsResult{Model: variationModelTest(), Usage: map[string]any{"cost": 0.00004}, Entries: entries}, nil
		}
		clock := &testClock{now: testNow}
		if processed, err := testService(deps, clock).ProcessNextVariationJob(context.Background()); err != nil || !processed {
			t.Fatalf("chunks: %v %v", processed, err)
		}
		if len(calls) != 2 || len(calls[0]) != 20 || len(calls[1]) != 1 {
			t.Fatalf("chunks = %v", calls)
		}
		if len(deps.pushCalls) != 2 || len(deps.saveCalls) != 21 || len(deps.completeJobCalls[0].entries) != 21 {
			t.Fatalf("chunks side effects push=%d save=%d complete=%d", len(deps.pushCalls), len(deps.saveCalls), len(deps.completeJobCalls[0].entries))
		}
	})
	t.Run("generation errors map to job failure codes", func(t *testing.T) {
		cases := []struct {
			message string
			code    string
		}{
			{"generation_unavailable", "generation_unavailable"},
			{"Generation spelling invalid", "invalid_generation"},
		}
		for _, tc := range cases {
			deps := newFakeDeps()
			deps.claimJob = &moderation.VariationJob{ID: "job3", ChannelID: "ch", Terms: []string{"fuck"}, Deadline: testNow.Add(time.Minute)}
			deps.planTier = "premium"
			deps.generateFn = func(context.Context, []string, string, time.Duration) (moderation.GeneratedVariationsResult, error) {
				return moderation.GeneratedVariationsResult{}, errors.New(tc.message)
			}
			clock := &testClock{now: testNow}
			if _, err := testService(deps, clock).ProcessNextVariationJob(context.Background()); err != nil {
				t.Fatalf("case %s error: %v", tc.message, err)
			}
			if len(deps.failCalls) != 1 || deps.failCalls[0].code != tc.code {
				t.Fatalf("case %s fail = %+v", tc.message, deps.failCalls)
			}
		}
	})
	t.Run("deadline timeout before and after generation", func(t *testing.T) {
		deps := newFakeDeps()
		deps.claimJob = &moderation.VariationJob{ID: "job4", ChannelID: "ch", Terms: []string{"fuck"}, Deadline: testNow}
		deps.planTier = "premium"
		clock := &testClock{now: testNow}
		if _, err := testService(deps, clock).ProcessNextVariationJob(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(deps.generateCalls) != 0 || deps.failCalls[0].code != "generation_timeout" {
			t.Fatalf("pre timeout = %+v %+v", deps.generateCalls, deps.failCalls)
		}
		deps = newFakeDeps()
		deps.claimJob = &moderation.VariationJob{ID: "job5", ChannelID: "ch", Terms: []string{"fuck"}, Deadline: testNow.Add(time.Minute)}
		deps.planTier = "premium"
		deps.generateFn = func(context.Context, []string, string, time.Duration) (moderation.GeneratedVariationsResult, error) {
			clock.now = testNow.Add(2 * time.Minute)
			entry, _ := moderation.BuildVariation("fuck", nil)
			return moderation.GeneratedVariationsResult{Model: variationModelTest(), Usage: map[string]any{}, Entries: []moderation.GeneratedVariation{entry}}, nil
		}
		clock = &testClock{now: testNow}
		if _, err := testService(deps, clock).ProcessNextVariationJob(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(deps.pushCalls) != 1 || len(deps.saveCalls) != 0 || deps.failCalls[0].code != "generation_timeout" {
			t.Fatalf("post timeout push=%d save=%d fail=%+v", len(deps.pushCalls), len(deps.saveCalls), deps.failCalls)
		}
	})
}

func variationModelTest() string { return moderation.VariationModel }

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for value > 0 {
		pos--
		buf[pos] = byte('0' + value%10)
		value /= 10
	}
	return string(buf[pos:])
}

func TestRequestAndResolveVariations(t *testing.T) {
	cached, err := moderation.BuildVariation("fuck", nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := newFakeDeps()
	clock := &testClock{now: testNow}
	deps.saved = map[string]moderation.GeneratedVariation{"fuck": cached}
	view, err := testService(deps, clock).RequestVariationJob(context.Background(), "ch", []string{"fuck"}, nil)
	if err != nil || view.ID != "" || view.State != "completed" || len(view.Entries) != 1 || view.Error != "" {
		t.Fatalf("all saved view = %+v %v", view, err)
	}

	pending := &moderation.VariationJob{ID: moderation.VariationJobID("ch", []string{"rinn"}), ChannelID: "ch", Terms: []string{"rinn"}, State: "reserved", Error: ""}
	deps = newFakeDeps()
	deps.jobs[pending.ID] = pending
	view, err = testService(deps, clock).RequestVariationJob(context.Background(), "ch", []string{"rinn"}, nil)
	if err != nil || view.ID != pending.ID || view.State != "pending" || len(view.Entries) != 0 {
		t.Fatalf("pending view = %+v %v", view, err)
	}
	if len(deps.quotaCalls) != 0 || len(deps.created) != 0 {
		t.Fatal("existing pending job should not create or consume quota")
	}

	failedID := moderation.VariationJobID("ch", []string{"rinn"})
	failed := &moderation.VariationJob{ID: failedID, ChannelID: "ch", Terms: []string{"rinn"}, State: "failed", Error: "generation_unavailable", Attempts: 1, Entries: []moderation.GeneratedVariation{}}
	deps = newFakeDeps()
	deps.jobs[failedID] = failed
	view, err = testService(deps, clock).RequestVariationJob(context.Background(), "ch", []string{"rinn"}, nil)
	if err != nil || view.State != "pending" || view.ID != failedID {
		t.Fatalf("retry view = %+v %v", view, err)
	}
	if len(deps.quotaCalls) != 1 || deps.quotaCalls[0].missingWords != 1 || len(deps.created) != 0 {
		t.Fatalf("retry quota/created = %+v %+v", deps.quotaCalls, deps.created)
	}
	if deps.jobs[failedID].Attempts != 2 || deps.jobs[failedID].Error != "" {
		t.Fatalf("retry job = %+v", deps.jobs[failedID])
	}

	deps = newFakeDeps()
	deps.saved = map[string]moderation.GeneratedVariation{"fuck": cached}
	view, err = testService(deps, clock).RequestVariationJob(context.Background(), "ch", []string{"fuck", "rinn"}, nil)
	if err != nil || view.State != "pending" {
		t.Fatalf("new job view = %+v %v", view, err)
	}
	if len(deps.created) != 1 {
		t.Fatalf("created = %+v", deps.created)
	}
	created := deps.created[0]
	if created.ChannelID != "ch" || created.State != "reserved" || created.Error != "" || created.Attempts != 1 ||
		!created.CreatedAt.Equal(testNow) || !created.Deadline.Equal(testNow.Add(5*time.Minute)) ||
		!created.ExpiresAt.Equal(testNow.Add(180*24*time.Hour)) || created.Model != moderation.VariationModel ||
		created.Version != moderation.VariationVersion || created.CreditsCharged != 0 || len(created.ProviderUsage) != 0 {
		t.Fatalf("created job = %+v", created)
	}
	if len(deps.quotaCalls) != 1 || deps.quotaCalls[0].missingWords != 1 || len(deps.seedCalls) != 1 || deps.seedCalls[0].Term != "fuck" {
		t.Fatalf("new job seed = %+v %+v", deps.quotaCalls, deps.seedCalls)
	}

	deps = newFakeDeps()
	deps.quotaDeny = true
	_, err = testService(deps, clock).RequestVariationJob(context.Background(), "ch", []string{"rinn"}, nil)
	variationErr, ok := err.(*moderation.VariationError)
	if !ok || variationErr.Status != 429 || variationErr.Message != "Daily variation-generation limit reached. Saved variations still work; try again tomorrow." {
		t.Fatalf("quota denied error = %#v", err)
	}
	if len(deps.failCalls) != 1 || deps.failCalls[0].code != "daily_limit" || deps.failCalls[0].fromState != "reserved" {
		t.Fatalf("quota denied fail = %+v", deps.failCalls)
	}

	resolved, err := testService(newFakeDeps(), clock).ResolveVariations(context.Background(), "ch", []string{"fuck"}, moderation.VariationOff, nil, false)
	if err != nil || resolved.AllowSpaces == nil || *resolved.AllowSpaces || len(resolved.Entries) != 0 {
		t.Fatalf("off resolve = %+v %v", resolved, err)
	}
	common, err := testService(newFakeDeps(), clock).ResolveVariations(context.Background(), "ch", []string{"Fuck", "rinn"}, moderation.VariationCommon, nil, true)
	if err != nil || len(common.Entries) != 2 || common.AllowSpaces == nil || !*common.AllowSpaces {
		t.Fatalf("common resolve = %+v %v", common, err)
	}
	patterns, err := moderation.RulePatterns(moderation.ModerationRule{Variations: &common})
	if err != nil {
		t.Fatalf("resolved common patterns: %v", err)
	}
	for _, pattern := range patterns {
		if len(moderation.FindBlacklistMatches("f u c k", nil, []moderation.ModerationPattern{pattern})) == 0 {
			t.Fatal("resolved common pattern did not match spaced text")
		}
	}
	deps = newFakeDeps()
	_, err = testService(deps, clock).ResolveVariations(context.Background(), "ch", []string{"rinn"}, moderation.VariationBroad, nil, false)
	variationErr, ok = err.(*moderation.VariationError)
	if !ok || variationErr.Status != 409 || !strings.Contains(variationErr.Message, "Prepare broader variations") {
		t.Fatalf("missing broad error = %#v", err)
	}
	deps = newFakeDeps()
	deps.saved = map[string]moderation.GeneratedVariation{"rinn": cached}
	broad, err := testService(deps, clock).ResolveVariations(context.Background(), "ch", []string{"rinn"}, moderation.VariationBroad, nil, false)
	if err != nil || len(broad.Entries) != 1 || broad.Entries[0].SymbolVersion != moderation.VariationSymbolVer {
		t.Fatalf("broad resolve = %+v %v", broad, err)
	}

	base := []rune(strings.Repeat("il", 80))
	spellings := make([]string, 0, 10)
	for k := 1; k <= 10; k++ {
		text := append([]rune(nil), base...)
		text[k*5] = 'a'
		spellings = append(spellings, string(text))
	}
	oversized := moderation.GeneratedVariation{
		Term:      "rinn",
		Spellings: spellings,
		Pattern:   moderation.ModerationPattern{ID: "auto-test", Source: "(?:rinn)", Boundary: moderation.BoundaryWholeWord, IgnoreCase: true},
		Version:   moderation.VariationVersion,
	}
	deps = newFakeDeps()
	deps.saved = map[string]moderation.GeneratedVariation{"rinn": oversized}
	if _, err := testService(deps, clock).ResolveVariations(context.Background(), "ch", []string{"rinn"}, moderation.VariationBroad, nil, true); err == nil || err.Error() != "Generated pattern is too long" {
		t.Fatalf("oversized resolve error = %v", err)
	}
}

func TestViewVariationJobAndConfig(t *testing.T) {
	reserved := &moderation.VariationJob{ID: "id", State: "reserved", Error: ""}
	view := moderation.ViewVariationJob(reserved)
	if view.ID != "id" || view.State != "pending" || len(view.Entries) != 0 || view.Error != "" {
		t.Fatalf("reserved view = %+v", view)
	}
	entry, err := moderation.BuildVariation("rinn", nil)
	if err != nil {
		t.Fatal(err)
	}
	completed := &moderation.VariationJob{ID: "id2", State: "completed", Entries: []moderation.GeneratedVariation{entry}, Error: ""}
	view = moderation.ViewVariationJob(completed)
	if view.State != "completed" || len(view.Entries) != 1 || view.Entries[0].Term != "rinn" {
		t.Fatalf("completed view = %+v", view)
	}
	failed := &moderation.VariationJob{ID: "id3", State: "failed", Entries: []moderation.GeneratedVariation{entry}, Error: "generation_timeout"}
	view = moderation.ViewVariationJob(failed)
	if view.State != "failed" || len(view.Entries) != 0 || view.Error != "generation_timeout" {
		t.Fatalf("failed view = %+v", view)
	}
	cfg := loadConfig(nil)
	if cfg.MaxReviews != 4 || cfg.MaintenancePeriod != time.Second || cfg.VariationThrottle != time.Second || cfg.LoopDelay != 250*time.Millisecond || cfg.Watchdog != 0 {
		t.Fatalf("config = %+v", cfg)
	}
	if dryRunText != "semantic-moderation: dry run" || workerName != "semantic-moderation" || prefix != "semantic_moderation" {
		t.Fatalf("identity = %q %q %q", dryRunText, workerName, prefix)
	}
}
