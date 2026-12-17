package followdefenseactions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/defense"
)

type servedCall struct {
	ChannelID string
	Now       time.Time
	DelayMs   int64
}

type pacingCall struct {
	Token         string
	ChannelID     string
	Pacing        defense.ActionPacingResult
	Now           time.Time
	NextAllowedAt time.Time
}

type cancelCall struct {
	ActionID string
	Token    string
	Status   string
	Now      time.Time
}

type outcomeCall struct {
	ActionID string
	Token    string
	Update   OutcomeUpdate
	Now      time.Time
}

type fakeDeps struct {
	now   time.Time
	ctx   context.Context
	t     *testing.T
	order []string

	retained     []string
	retainErr    error
	claimOK      bool
	claimExec    ExecutorControl
	claimErr     error
	releaseCalls int
	releaseErr   error
	expireErr    error

	channels []ChannelControl
	listErr  error

	action         *defense.ActionDocument
	claimActionErr error
	served         []servedCall

	settings    *defense.ActionSettings
	settingsErr error

	cancelledThrough int64
	cancelledErr     error
	cancelCalls      []cancelCall
	cancelErr        error

	raidFollowerExists bool
	raidFollowerErr    error
	raidRequestActive  bool
	raidRequestErr     error
	raidSessionFound   bool
	raidSessionErr     error

	reserveOK    bool
	reserveErr   error
	reserveCalls int

	saveGlobalOK   bool
	saveGlobalErr  error
	globalCalls    []pacingCall
	saveChannelErr error
	channelCalls   []pacingCall
	saveOutcomeOK  bool
	saveOutcomeErr error
	outcomeCalls   []outcomeCall

	executeResult defense.ActionBanResponse
	executeErr    error
	executeCalls  int

	moderationCalls  int
	moderationAction *defense.ActionDocument
	moderationAt     time.Time

	reconcileCalls int
	reconcileErr   error
	reconciledAt   time.Time
}

func newFakeDeps(t *testing.T, now time.Time) *fakeDeps {
	return &fakeDeps{
		now: now, t: t,
		claimOK:       true,
		claimExec:     ExecutorControl{RatePerSecond: 5, LockedUntil: now.Add(60 * time.Second)},
		reserveOK:     true,
		saveGlobalOK:  true,
		saveOutcomeOK: true,
	}
}

func (d *fakeDeps) Now() time.Time { return d.now }

func (d *fakeDeps) RetainControl(_ context.Context, channelID string, expiresAt time.Time) error {
	d.order = append(d.order, "retain:"+channelID)
	d.retained = append(d.retained, channelID)
	return d.retainErr
}

func (d *fakeDeps) ClaimExecutor(_ context.Context, now time.Time, token string, leaseUntil time.Time) (ExecutorControl, bool, error) {
	d.order = append(d.order, "claim_executor")
	if d.claimErr != nil {
		return ExecutorControl{}, false, d.claimErr
	}
	if !d.claimOK {
		return ExecutorControl{}, false, nil
	}
	control := d.claimExec
	if control.LockedUntil.IsZero() {
		control.LockedUntil = leaseUntil
	}
	return control, true, nil
}

func (d *fakeDeps) ReleaseExecutor(_ context.Context, token string, now time.Time) error {
	d.releaseCalls++
	d.order = append(d.order, "release_executor")
	return d.releaseErr
}

func (d *fakeDeps) ExpireActions(_ context.Context, now time.Time) error {
	d.order = append(d.order, "expire_actions")
	return d.expireErr
}

func (d *fakeDeps) ListDueChannels(_ context.Context, now time.Time, limit int) ([]ChannelControl, error) {
	d.order = append(d.order, "list_channels")
	if limit != 25 {
		d.t.Fatalf("list limit = %d, want 25", limit)
	}
	return d.channels, d.listErr
}

func (d *fakeDeps) ClaimAction(_ context.Context, channelID string, now time.Time, token string, leaseUntil time.Time) (*defense.ActionDocument, error) {
	d.order = append(d.order, "claim_action:"+channelID)
	return d.action, d.claimActionErr
}

func (d *fakeDeps) MarkChannelServed(_ context.Context, channelID string, now time.Time, delayMs int64) error {
	d.order = append(d.order, "served:"+channelID)
	d.served = append(d.served, servedCall{ChannelID: channelID, Now: now, DelayMs: delayMs})
	return nil
}

func (d *fakeDeps) Settings(_ context.Context, channelID string) (*defense.ActionSettings, error) {
	d.order = append(d.order, "settings:"+channelID)
	return d.settings, d.settingsErr
}

func (d *fakeDeps) CancelledThrough(_ context.Context, channelID string) (int64, error) {
	d.order = append(d.order, "cancelled_through:"+channelID)
	return d.cancelledThrough, d.cancelledErr
}

func (d *fakeDeps) RaidFollowerExists(_ context.Context, channelID, sessionID, userID string) (bool, error) {
	return d.raidFollowerExists, d.raidFollowerErr
}

func (d *fakeDeps) RaidRequestActive(_ context.Context, requestID string, authorizedAt time.Time) (bool, error) {
	return d.raidRequestActive, d.raidRequestErr
}

func (d *fakeDeps) FindRaidSession(_ context.Context, channelID string, atMs int64, now time.Time) (bool, error) {
	return d.raidSessionFound, d.raidSessionErr
}

func (d *fakeDeps) ReserveExecutor(_ context.Context, token string, now time.Time, nextAllowedAt time.Time) (bool, error) {
	d.reserveCalls++
	d.order = append(d.order, "reserve")
	return d.reserveOK, d.reserveErr
}

func (d *fakeDeps) SaveGlobalPacing(_ context.Context, token string, pacing defense.ActionPacingResult, now time.Time, nextAllowedAt time.Time) (bool, error) {
	d.order = append(d.order, "save_global")
	d.globalCalls = append(d.globalCalls, pacingCall{Token: token, Pacing: pacing, Now: now, NextAllowedAt: nextAllowedAt})
	return d.saveGlobalOK, d.saveGlobalErr
}

func (d *fakeDeps) SaveChannelPacing(_ context.Context, channelID string, pacing defense.ActionPacingResult, nextAllowedAt time.Time) error {
	d.order = append(d.order, "save_channel")
	d.channelCalls = append(d.channelCalls, pacingCall{ChannelID: channelID, Pacing: pacing, NextAllowedAt: nextAllowedAt})
	return d.saveChannelErr
}

func (d *fakeDeps) CancelClaimedAction(_ context.Context, action *defense.ActionDocument, token, status string, now time.Time) error {
	d.order = append(d.order, "cancel:"+status)
	d.cancelCalls = append(d.cancelCalls, cancelCall{ActionID: action.ID, Token: token, Status: status, Now: now})
	return d.cancelErr
}

func (d *fakeDeps) SaveOutcome(_ context.Context, action *defense.ActionDocument, token string, update OutcomeUpdate, now time.Time) (bool, error) {
	d.order = append(d.order, "save_outcome")
	d.outcomeCalls = append(d.outcomeCalls, outcomeCall{ActionID: action.ID, Token: token, Update: update, Now: now})
	return d.saveOutcomeOK, d.saveOutcomeErr
}

func (d *fakeDeps) Execute(_ context.Context, action *defense.ActionDocument) (defense.ActionBanResponse, error) {
	d.executeCalls++
	d.order = append(d.order, "execute")
	return d.executeResult, d.executeErr
}

func (d *fakeDeps) RecordModerationApplied(_ context.Context, action *defense.ActionDocument, occurredAt time.Time) {
	d.moderationCalls++
	d.moderationAction = action
	d.moderationAt = occurredAt
}

func (d *fakeDeps) ReconcileLogs(_ context.Context, now time.Time) error {
	d.reconcileCalls++
	d.reconciledAt = now
	d.order = append(d.order, "reconcile")
	return d.reconcileErr
}

func actionTestBoolPtr(value bool) *bool { return &value }

func testAction(now time.Time) *defense.ActionDocument {
	followed := now.Add(-time.Second)
	return &defense.ActionDocument{
		ID: "action-1", ChannelID: "chan-1", EventID: "evt-1", Kind: defense.ActionKindBan,
		FollowerID: "user-1", Authorization: defense.ActionAuthorizationAutomatic,
		Reason: "DimaBot follow defense attack mode", Mode: "attack",
		AuthorizedAt: now, FollowedAt: &followed, Status: defense.ActionStatusProcessing,
		ExpiresAt: now.Add(time.Hour),
	}
}

func TestPassExecutesBanPersistsOutcomeAndRecordsGrowthOnce(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	deps := newFakeDeps(t, now)
	deps.channels = []ChannelControl{{ID: "chan-1", RatePerSecond: 5}}
	deps.action = testAction(now)
	deps.settings = &defense.ActionSettings{
		Enabled: actionTestBoolPtr(true), ProtectionModeEnabled: actionTestBoolPtr(true), AttackModeEnabled: actionTestBoolPtr(true),
	}
	reset := float64(now.Unix() + 60)
	deps.executeResult = defense.ActionBanResponse{
		Error: false, Message: "Success", Status: 200,
		RateLimitRemaining: func() *float64 { v := 800.0; return &v }(),
		RateLimitResetAt:   &reset,
	}
	svc := NewService(deps)
	result, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if !result.Busy {
		t.Fatal("Pass should report busy")
	}
	if deps.executeCalls != 1 || deps.moderationCalls != 1 || deps.releaseCalls != 1 {
		t.Fatalf("calls execute=%d moderation=%d release=%d", deps.executeCalls, deps.moderationCalls, deps.releaseCalls)
	}
	if deps.moderationAction == nil || deps.moderationAction.ID != "action-1" || !deps.moderationAt.Equal(now) {
		t.Fatalf("moderation record = %+v at %v", deps.moderationAction, deps.moderationAt)
	}
	if len(deps.served) != 1 || deps.served[0].DelayMs != 200 {
		t.Fatalf("served = %+v", deps.served)
	}
	if len(deps.outcomeCalls) != 1 {
		t.Fatalf("outcomes = %+v", deps.outcomeCalls)
	}
	update := deps.outcomeCalls[0].Update
	if update.Status != defense.ActionStatusSucceeded || update.Failures != 0 || update.LastStatus != 200 ||
		update.LastMessage != "Success" || !update.AuditPending || update.CompletedAt == nil {
		t.Fatalf("outcome update = %+v", update)
	}
	if !update.NextAttemptAt.After(now) {
		t.Fatalf("nextAttemptAt = %v", update.NextAttemptAt)
	}
	if len(deps.globalCalls) != 1 || len(deps.channelCalls) != 1 {
		t.Fatalf("pacing calls global=%+v channel=%+v", deps.globalCalls, deps.channelCalls)
	}
	if deps.globalCalls[0].Pacing.RatePerSecond != 5 || deps.channelCalls[0].Pacing.RatePerSecond != 5 {
		t.Fatalf("pacing rates = %+v %+v", deps.globalCalls[0].Pacing, deps.channelCalls[0].Pacing)
	}
	if deps.reconcileCalls != 1 || !deps.reconciledAt.Equal(now) {
		t.Fatalf("reconcile = %d at %v", deps.reconcileCalls, deps.reconciledAt)
	}
	if got := svc.PollDelay(); got != 250*time.Millisecond {
		t.Fatalf("poll delay = %s", got)
	}

	// Audit reconciliation is throttled for one second after success.
	deps.now = now.Add(500 * time.Millisecond)
	deps.action = nil
	if _, err := svc.Pass(context.Background()); err != nil {
		t.Fatalf("second Pass error: %v", err)
	}
	if deps.reconcileCalls != 1 {
		t.Fatalf("reconcile should be throttled, got %d", deps.reconcileCalls)
	}
	if len(deps.served) != 2 || deps.served[1].DelayMs != 5000 {
		t.Fatalf("idle channel served = %+v", deps.served)
	}
	deps.now = now.Add(1500 * time.Millisecond)
	if _, err := svc.Pass(context.Background()); err != nil {
		t.Fatalf("third Pass error: %v", err)
	}
	if deps.reconcileCalls != 2 {
		t.Fatalf("reconcile after audit period = %d, want 2", deps.reconcileCalls)
	}
}

func TestPassPersistsProviderErrorWithRuneSafeMessage(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	deps := newFakeDeps(t, now)
	deps.channels = []ChannelControl{{ID: "chan-1", RatePerSecond: 5}}
	deps.action = testAction(now)
	message := "错误🚀" + strings.Repeat("界", 1200)
	deps.executeResult = defense.ActionBanResponse{Error: true, Message: message, Status: 500}
	svc := NewService(deps)
	result, err := svc.Pass(context.Background())
	if err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if !result.Busy {
		t.Fatal("Pass should report busy after handling the failed action")
	}
	if deps.executeCalls != 1 || deps.moderationCalls != 0 {
		t.Fatalf("calls execute=%d moderation=%d", deps.executeCalls, deps.moderationCalls)
	}
	if len(deps.outcomeCalls) != 1 {
		t.Fatalf("outcomes = %+v", deps.outcomeCalls)
	}
	update := deps.outcomeCalls[0].Update
	if update.Status != defense.ActionStatusPending || update.Failures != 1 || update.LastStatus != 500 ||
		update.CompletedAt != nil || !update.AuditPending {
		t.Fatalf("failed outcome update = %+v", update)
	}
	if !utf8.ValidString(update.LastMessage) || utf8.RuneCountInString(update.LastMessage) != 1000 {
		t.Fatalf("multibyte message length = %d valid=%v", utf8.RuneCountInString(update.LastMessage), utf8.ValidString(update.LastMessage))
	}
	if !strings.HasPrefix(update.LastMessage, "错误🚀") {
		t.Fatalf("message prefix missing in %q", update.LastMessage)
	}
	if !update.NextAttemptAt.After(now) {
		t.Fatalf("nextAttemptAt = %v", update.NextAttemptAt)
	}
}

func TestAlreadyBannedCompletesWithoutGrowthRecord(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	deps := newFakeDeps(t, now)
	deps.channels = []ChannelControl{{ID: "chan-1", RatePerSecond: 5}}
	action := testAction(now)
	deps.action = action
	deps.executeResult = defense.ActionBanResponse{
		Error: true, Status: 400,
		Message: "The user specified in the user_id field is already banned.",
	}
	svc := NewService(deps)
	if _, err := svc.Pass(context.Background()); err != nil {
		t.Fatalf("Pass error: %v", err)
	}
	if len(deps.outcomeCalls) != 1 {
		t.Fatalf("outcomes = %+v", deps.outcomeCalls)
	}
	update := deps.outcomeCalls[0].Update
	if update.Status != defense.ActionStatusSucceeded || update.Failures != 0 || update.LastStatus != 400 || update.CompletedAt == nil {
		t.Fatalf("already-banned update = %+v", update)
	}
	if deps.moderationCalls != 0 {
		t.Fatalf("already-banned must not record applied moderation, got %d", deps.moderationCalls)
	}
}

func TestPolicyCancellationExpiryAndRaidMismatchNeverExecute(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	cases := []struct {
		name       string
		mutate     func(*fakeDeps)
		wantStatus string
	}{
		{
			name: "legacy protection automatic",
			mutate: func(d *fakeDeps) {
				d.action.Mode = "protection"
			},
			wantStatus: defense.ActionStatusCancelled,
		},
		{
			name: "channel disabled",
			mutate: func(d *fakeDeps) {
				d.settings = &defense.ActionSettings{Enabled: actionTestBoolPtr(false), AttackModeEnabled: actionTestBoolPtr(true)}
			},
			wantStatus: defense.ActionStatusCancelled,
		},
		{
			name: "manual reset fence",
			mutate: func(d *fakeDeps) {
				d.cancelledThrough = now.UnixMilli()
			},
			wantStatus: defense.ActionStatusCancelled,
		},
		{
			name: "expired action",
			mutate: func(d *fakeDeps) {
				d.action.ExpiresAt = now.Add(-time.Millisecond)
			},
			wantStatus: defense.ActionStatusExpired,
		},
		{
			name: "raid follower mismatch",
			mutate: func(d *fakeDeps) {
				d.action.RaidSessionID = "session-1"
				d.action.RaidRequestID = "request-1"
				d.raidFollowerExists = false
			},
			wantStatus: defense.ActionStatusCancelled,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := newFakeDeps(t, now)
			deps.channels = []ChannelControl{{ID: "chan-1", RatePerSecond: 5}}
			deps.action = testAction(now)
			deps.settings = &defense.ActionSettings{
				Enabled: actionTestBoolPtr(true), ProtectionModeEnabled: actionTestBoolPtr(true), AttackModeEnabled: actionTestBoolPtr(true),
			}
			tc.mutate(deps)
			svc := NewService(deps)
			result, err := svc.Pass(context.Background())
			if err != nil {
				t.Fatalf("Pass error: %v", err)
			}
			if !result.Busy {
				t.Fatal("cancelled claim should still report busy")
			}
			if deps.executeCalls != 0 || len(deps.outcomeCalls) != 0 || deps.moderationCalls != 0 {
				t.Fatalf("effects ran execute=%d outcomes=%d moderation=%d", deps.executeCalls, len(deps.outcomeCalls), deps.moderationCalls)
			}
			if len(deps.cancelCalls) != 1 || deps.cancelCalls[0].Status != tc.wantStatus {
				t.Fatalf("cancel calls = %+v", deps.cancelCalls)
			}
			if deps.releaseCalls != 1 {
				t.Fatalf("executor lease was not released: %d", deps.releaseCalls)
			}
		})
	}
}

func TestLeaseLossFencesEffectsAndBusyExecutorUsesFastPoll(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	t.Run("no executor lease backs off to 50ms", func(t *testing.T) {
		deps := newFakeDeps(t, now)
		deps.claimOK = false
		svc := NewService(deps)
		busy, err := svc.Process(context.Background())
		if err != nil || busy {
			t.Fatalf("Process = busy %v err %v", busy, err)
		}
		if got := svc.PollDelay(); got != 50*time.Millisecond {
			t.Fatalf("poll delay = %s, want 50ms", got)
		}
		if len(deps.retained) != 1 || deps.retained[0] != defense.ActionExecutorID {
			t.Fatalf("retained controls = %+v", deps.retained)
		}
	})
	t.Run("reservation fence loss prevents execution", func(t *testing.T) {
		deps := newFakeDeps(t, now)
		deps.channels = []ChannelControl{{ID: "chan-1", RatePerSecond: 5}}
		deps.action = testAction(now)
		deps.reserveOK = false
		svc := NewService(deps)
		_, err := svc.Process(context.Background())
		if err == nil || !strings.Contains(err.Error(), "Follow defense executor lease lost") {
			t.Fatalf("Process error = %v", err)
		}
		if deps.executeCalls != 0 || len(deps.outcomeCalls) != 0 || deps.releaseCalls != 1 {
			t.Fatalf("effects after reserve loss execute=%d outcomes=%d release=%d", deps.executeCalls, len(deps.outcomeCalls), deps.releaseCalls)
		}
	})
	t.Run("pacing fence loss after request", func(t *testing.T) {
		deps := newFakeDeps(t, now)
		deps.channels = []ChannelControl{{ID: "chan-1", RatePerSecond: 5}}
		deps.action = testAction(now)
		deps.saveGlobalOK = false
		svc := NewService(deps)
		_, err := svc.Process(context.Background())
		if err == nil || !strings.Contains(err.Error(), "after request") {
			t.Fatalf("Process error = %v", err)
		}
		if deps.executeCalls != 1 || len(deps.outcomeCalls) != 0 || deps.moderationCalls != 0 {
			t.Fatalf("outcome after lease loss execute=%d outcomes=%d moderation=%d", deps.executeCalls, len(deps.outcomeCalls), deps.moderationCalls)
		}
	})
	t.Run("reconcile failure keeps busy metadata", func(t *testing.T) {
		deps := newFakeDeps(t, now)
		deps.channels = []ChannelControl{{ID: "chan-1", RatePerSecond: 5}}
		deps.action = testAction(now)
		deps.executeResult = defense.ActionBanResponse{Error: false, Message: "Success", Status: 200}
		deps.reconcileErr = errors.New("audit store offline")
		svc := NewService(deps)
		result, err := svc.Pass(context.Background())
		if err == nil || result.Busy != true {
			t.Fatalf("Pass = %+v err=%v", result, err)
		}
		if deps.releaseCalls != 1 {
			t.Fatalf("release = %d", deps.releaseCalls)
		}
	})
}
