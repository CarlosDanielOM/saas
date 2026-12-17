package polarevents

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

type rewardCreditCall struct {
	beneficiary any
	reservation any
	amount      any
}

type rewardCompleteCall struct {
	reservation  any
	appliedAt    time.Time
	balanceAfter any
	hasBalance   bool
}

type fakeRewardStore struct {
	ensureErr   error
	ensureCalls int

	findFunc         func() (map[string]any, bool, error)
	reservation      map[string]any
	reservationFound bool
	reservationErr   error
	findCalls        int

	legacy      bool
	legacyErr   error
	legacyCalls int

	payer      *rewardPayer
	payerFound bool
	payerErr   error
	payerCalls []string

	activeReferral bool
	referralErr    error
	referralCalls  []struct {
		code       string
		referrerID any
	}

	userExists  bool
	existsErr   error
	existsCalls []any

	bot      any
	botFound bool
	botErr   error
	botCalls int

	reserveFunc  func(idempotencyKey string, fields bson.M) (map[string]any, error)
	reserveCalls []bson.M

	creditRaw   map[string]any
	creditFound bool
	creditErr   error
	creditCalls []rewardCreditCall

	applied      bool
	appliedErr   error
	appliedCalls int

	completeErr   error
	completeCalls []rewardCompleteCall
}

func (s *fakeRewardStore) EnsureRewardIndexes(context.Context) error {
	s.ensureCalls++
	return s.ensureErr
}

func (s *fakeRewardStore) FindRewardReservation(context.Context, string) (map[string]any, bool, error) {
	s.findCalls++
	if s.findFunc != nil {
		return s.findFunc()
	}
	if s.reservationErr != nil {
		return nil, false, s.reservationErr
	}
	return s.reservation, s.reservationFound, nil
}

func (s *fakeRewardStore) FindLegacyReward(context.Context, string, string) (bool, error) {
	s.legacyCalls++
	return s.legacy, s.legacyErr
}

func (s *fakeRewardStore) FindRewardPayer(_ context.Context, ownerUserID string) (*rewardPayer, bool, error) {
	s.payerCalls = append(s.payerCalls, ownerUserID)
	if s.payerErr != nil {
		return nil, false, s.payerErr
	}
	return s.payer, s.payerFound, nil
}

func (s *fakeRewardStore) HasActiveReferralCode(_ context.Context, code string, referrerID any) (bool, error) {
	s.referralCalls = append(s.referralCalls, struct {
		code       string
		referrerID any
	}{code, referrerID})
	if s.referralErr != nil {
		return false, s.referralErr
	}
	return s.activeReferral, nil
}

func (s *fakeRewardStore) UserExists(_ context.Context, userID any) (bool, error) {
	s.existsCalls = append(s.existsCalls, userID)
	if s.existsErr != nil {
		return false, s.existsErr
	}
	return s.userExists, nil
}

func (s *fakeRewardStore) FindBotBeneficiary(context.Context) (any, bool, error) {
	s.botCalls++
	if s.botErr != nil {
		return nil, false, s.botErr
	}
	return s.bot, s.botFound, nil
}

func (s *fakeRewardStore) ReserveReward(_ context.Context, idempotencyKey string, fields bson.M) (map[string]any, error) {
	s.reserveCalls = append(s.reserveCalls, fields)
	if s.reserveFunc != nil {
		return s.reserveFunc(idempotencyKey, fields)
	}
	reservation := map[string]any{
		"_id":            bson.NewObjectID(),
		"idempotencyKey": idempotencyKey,
		"user":           fields["user"],
		"amount":         fields["amount"],
		"metadata":       fields["metadata"],
		"type":           fields["type"],
	}
	return reservation, nil
}

func (s *fakeRewardStore) CreditRewardBeneficiary(_ context.Context, beneficiaryID, reservationID, amount any) (map[string]any, bool, error) {
	s.creditCalls = append(s.creditCalls, rewardCreditCall{beneficiaryID, reservationID, amount})
	if s.creditErr != nil {
		return nil, false, s.creditErr
	}
	return s.creditRaw, s.creditFound, nil
}

func (s *fakeRewardStore) UserAppliedReward(context.Context, any, any) (bool, error) {
	s.appliedCalls++
	return s.applied, s.appliedErr
}

func (s *fakeRewardStore) CompleteReward(_ context.Context, reservationID any, appliedAt time.Time, balanceAfter any, hasBalance bool) error {
	s.completeCalls = append(s.completeCalls, rewardCompleteCall{reservationID, appliedAt, balanceAfter, hasBalance})
	return s.completeErr
}

func rewardTestClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)}
}

func newRewardClient(store *fakeRewardStore) *Client {
	env := &platform.Env{Clock: rewardTestClock()}
	client := New(env)
	client.rewardStoreImpl = store
	return client
}

var (
	rewardPayerID    = bson.NewObjectID()
	rewardReferrerID = bson.NewObjectID()
	rewardBotID      = bson.NewObjectID()
)

func rewardInput() domain.PolarRewardInput {
	return domain.PolarRewardInput{
		OwnerUserID: rewardPayerID.Hex(),
		OrderID:     "order-1",
		ProductID:   domain.PolarProductPremiumID,
		Cadence:     "monthly",
	}
}

func TestApplyPaidOrderRewardFreshBotReward(t *testing.T) {
	store := &fakeRewardStore{
		payer:       &rewardPayer{ID: rewardPayerID},
		payerFound:  true,
		bot:         rewardBotID,
		botFound:    true,
		creditRaw:   map[string]any{"_id": rewardBotID, "token_balance": float64(60)},
		creditFound: true,
	}
	client := newRewardClient(store)
	if err := client.ApplyPaidOrderReward(context.Background(), rewardInput()); err != nil {
		t.Fatalf("reward: %v", err)
	}
	if store.ensureCalls != 1 || len(store.payerCalls) != 1 || store.payerCalls[0] != rewardPayerID.Hex() ||
		store.botCalls != 1 || len(store.reserveCalls) != 1 || len(store.creditCalls) != 1 || len(store.completeCalls) != 1 {
		t.Fatalf("calls = %+v", store)
	}
	fields := store.reserveCalls[0]
	metadata := fields["metadata"].(bson.M)
	if fields["idempotencyKey"] != "polar:paid-order:order-1" || fields["type"] != "subscription_reward" ||
		fields["amount"] != int64(50) || fields["user"] != rewardBotID ||
		fields["createdAt"] != rewardClockNow() || fields["updatedAt"] != rewardClockNow() {
		t.Fatalf("fields = %#v", fields)
	}
	if metadata["referredUserId"] != rewardPayerID || metadata["subscriptionId"] != "order-1" ||
		metadata["planId"] != domain.PolarProductPremiumID ||
		metadata["description"] != "Subscription reward for PREMIUM (monthly)" ||
		metadata["rewardTargetType"] != "bot" || metadata["externalReference"] != "polar:paid-order:order-1" {
		t.Fatalf("metadata = %#v", metadata)
	}
	credit := store.creditCalls[0]
	if credit.beneficiary != rewardBotID || credit.amount != int64(50) {
		t.Fatalf("credit = %+v", credit)
	}
	complete := store.completeCalls[0]
	if complete.appliedAt != rewardClockNow() || !complete.hasBalance || complete.balanceAfter != float64(60) {
		t.Fatalf("complete = %+v", complete)
	}
}

func rewardClockNow() time.Time {
	return time.Date(2026, 9, 4, 10, 0, 0, 0, time.UTC)
}

func TestApplyPaidOrderRewardReferrerSelectionAndFallbacks(t *testing.T) {
	payer := &rewardPayer{
		ID:               rewardPayerID,
		ReferrerID:       rewardReferrerID,
		HasReferrer:      true,
		ReferralCodeUsed: "CAMPAIGN",
	}
	store := &fakeRewardStore{
		payer: payer, payerFound: true,
		activeReferral: true, userExists: true,
		bot: rewardBotID, botFound: true,
		creditRaw: map[string]any{"token_balance": float64(50)}, creditFound: true,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != nil {
		t.Fatalf("referrer reward: %v", err)
	}
	if len(store.referralCalls) != 1 || store.referralCalls[0].code != "campaign" ||
		store.referralCalls[0].referrerID != rewardReferrerID {
		t.Fatalf("referral query = %+v", store.referralCalls)
	}
	metadata := store.reserveCalls[0]["metadata"].(bson.M)
	if metadata["rewardTargetType"] != "referrer" || metadata["referralCodeUsed"] != "CAMPAIGN" ||
		store.creditCalls[0].beneficiary != rewardReferrerID {
		t.Fatalf("referrer metadata = %#v credit=%+v", metadata, store.creditCalls[0])
	}

	for _, variant := range []string{"inactive", "missing-referrer"} {
		store = &fakeRewardStore{
			payer: payer, payerFound: true,
			activeReferral: variant != "inactive", userExists: variant != "missing-referrer",
			bot: rewardBotID, botFound: true,
			creditRaw: map[string]any{"token_balance": float64(50)}, creditFound: true,
		}
		if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != nil {
			t.Fatalf("%s: %v", variant, err)
		}
		if store.creditCalls[0].beneficiary != rewardBotID ||
			store.reserveCalls[0]["metadata"].(bson.M)["rewardTargetType"] != "bot" {
			t.Fatalf("%s did not fall back to bot: %+v", variant, store.reserveCalls)
		}
	}
}

func TestApplyPaidOrderRewardReplayAndFrozenReservation(t *testing.T) {
	appliedAt := rewardClockNow().Add(-time.Minute)
	store := &fakeRewardStore{
		reservation: map[string]any{
			"_id": bson.NewObjectID(), "user": rewardReferrerID, "amount": int64(125),
			"appliedAt": appliedAt,
		},
		reservationFound: true,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != nil {
		t.Fatalf("replay applied: %v", err)
	}
	if len(store.creditCalls) != 0 || len(store.completeCalls) != 0 || len(store.reserveCalls) != 0 || len(store.payerCalls) != 0 {
		t.Fatalf("applied replay effects: %+v", store)
	}

	store = &fakeRewardStore{
		reservation: map[string]any{
			"_id": bson.NewObjectID(), "user": rewardReferrerID, "amount": int64(125),
		},
		reservationFound: true,
		creditRaw:        map[string]any{"token_balance": float64(130)}, creditFound: true,
	}
	changedInput := domain.PolarRewardInput{
		OwnerUserID: "invalid-but-unused", OrderID: "order-1",
		ProductID: domain.PolarProductFreeID, Cadence: "yearly",
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), changedInput); err != nil {
		t.Fatalf("unapplied replay: %v", err)
	}
	if len(store.creditCalls) != 1 || store.creditCalls[0].beneficiary != rewardReferrerID ||
		store.creditCalls[0].amount != int64(125) || len(store.payerCalls) != 0 || store.legacyCalls != 0 {
		t.Fatalf("frozen replay calls = %+v", store)
	}
	if len(store.completeCalls) != 1 || !store.completeCalls[0].hasBalance || store.completeCalls[0].balanceAfter != float64(130) {
		t.Fatalf("complete = %+v", store.completeCalls)
	}
}

func TestApplyPaidOrderRewardDuplicateReservationAndErrors(t *testing.T) {
	winning := map[string]any{
		"_id": bson.NewObjectID(), "user": rewardBotID, "amount": int64(50),
	}
	reads := 0
	store := &fakeRewardStore{
		findFunc: func() (map[string]any, bool, error) {
			reads++
			if reads == 1 {
				return nil, false, nil
			}
			return winning, true, nil
		},
		payer: &rewardPayer{ID: rewardPayerID}, payerFound: true,
		bot: rewardBotID, botFound: true,
		reserveFunc: func(string, bson.M) (map[string]any, error) { return nil, errRewardDuplicate },
		creditRaw:   map[string]any{"token_balance": float64(50)}, creditFound: true,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != nil {
		t.Fatalf("duplicate reservation: %v", err)
	}
	if reads != 2 || len(store.creditCalls) != 1 || store.creditCalls[0].reservation != winning["_id"] {
		t.Fatalf("duplicate handling reads=%d calls=%+v", reads, store.creditCalls)
	}

	// Duplicate reread that still lacks a row fails without credit.
	store = &fakeRewardStore{
		payer: &rewardPayer{ID: rewardPayerID}, payerFound: true,
		bot: rewardBotID, botFound: true,
		reserveFunc: func(string, bson.M) (map[string]any, error) { return nil, errRewardDuplicate },
	}
	err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput())
	if err == nil || !strings.Contains(err.Error(), "reservation not found") || len(store.creditCalls) != 0 {
		t.Fatalf("missing duplicate row error = %v", err)
	}

	// Ensure-index failure stops before reads/reservations.
	indexErr := errors.New("Index unavailable")
	store = &fakeRewardStore{ensureErr: indexErr}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != indexErr ||
		store.findCalls != 0 || len(store.reserveCalls) != 0 || len(store.creditCalls) != 0 {
		t.Fatalf("index failure = %v store=%+v", err, store)
	}

	// Whitespace/empty order IDs fail before any I/O.
	store = &fakeRewardStore{}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), domain.PolarRewardInput{
		OwnerUserID: rewardPayerID.Hex(), OrderID: "  ", ProductID: domain.PolarProductPremiumID, Cadence: "monthly",
	}); err == nil || !strings.Contains(err.Error(), "order ID") || store.ensureCalls != 0 {
		t.Fatalf("order validation error = %v store=%+v", err, store)
	}
}

func TestApplyPaidOrderRewardFreeLegacyValidationAndErrors(t *testing.T) {
	for _, productID := range []string{domain.PolarProductFreeID, "unknown"} {
		store := &fakeRewardStore{}
		if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), domain.PolarRewardInput{
			OwnerUserID: "bad", OrderID: "order-1", ProductID: productID, Cadence: "yearly",
		}); err != nil {
			t.Fatalf("free product %s: %v", productID, err)
		}
		if store.legacyCalls != 0 || len(store.payerCalls) != 0 || len(store.reserveCalls) != 0 || len(store.creditCalls) != 0 {
			t.Fatalf("free product effects = %+v", store)
		}
	}

	store := &fakeRewardStore{legacy: true}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), domain.PolarRewardInput{
		OwnerUserID: "bad", OrderID: "order-1", ProductID: domain.PolarProductProID, Cadence: "monthly",
	}); err != nil {
		t.Fatalf("legacy order: %v", err)
	}
	if store.legacyCalls != 1 || len(store.payerCalls) != 0 || len(store.reserveCalls) != 0 {
		t.Fatalf("legacy effects = %+v", store)
	}

	store = &fakeRewardStore{}
	err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), domain.PolarRewardInput{
		OwnerUserID: "twitch-id", OrderID: "order-1", ProductID: domain.PolarProductProID, Cadence: "monthly",
	})
	if err == nil || !strings.Contains(err.Error(), "canonical owner") || len(store.payerCalls) != 0 || len(store.reserveCalls) != 0 {
		t.Fatalf("canonical owner error = %v store=%+v", err, store)
	}

	store = &fakeRewardStore{payerFound: false}
	err = newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput())
	if err == nil || !strings.Contains(err.Error(), "owner not found") || len(store.reserveCalls) != 0 {
		t.Fatalf("missing payer error = %v", err)
	}

	store = &fakeRewardStore{payer: &rewardPayer{ID: rewardPayerID}, payerFound: true, botFound: false}
	err = newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput())
	if err == nil || !strings.Contains(err.Error(), "beneficiary not found") || len(store.reserveCalls) != 0 {
		t.Fatalf("missing beneficiary error = %v", err)
	}
}

func TestApplyPaidOrderRewardCreditRecoveryAndCompletionErrors(t *testing.T) {
	reservation := map[string]any{"_id": bson.NewObjectID(), "user": rewardBotID, "amount": int64(50)}

	creditErr := errors.New("Credit unavailable")
	store := &fakeRewardStore{reservation: reservation, reservationFound: true, creditErr: creditErr}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != creditErr ||
		len(store.completeCalls) != 0 {
		t.Fatalf("credit error = %v completes=%+v", err, store.completeCalls)
	}

	store = &fakeRewardStore{
		reservation: reservation, reservationFound: true,
		creditFound: false, applied: true,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != nil {
		t.Fatalf("already applied credit recovery: %v", err)
	}
	if len(store.completeCalls) != 1 || store.completeCalls[0].hasBalance {
		t.Fatalf("recovery complete = %+v", store.completeCalls)
	}

	store = &fakeRewardStore{
		reservation: reservation, reservationFound: true,
		creditFound: false, applied: false,
	}
	err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput())
	if err == nil || !strings.Contains(err.Error(), "reserved beneficiary not found") || len(store.completeCalls) != 0 {
		t.Fatalf("missing reserved beneficiary error = %v", err)
	}

	completeErr := errors.New("Ledger unavailable")
	store = &fakeRewardStore{
		reservation: reservation, reservationFound: true,
		creditRaw: map[string]any{"token_balance": float64(50)}, creditFound: true,
		completeErr: completeErr,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != completeErr {
		t.Fatalf("complete error = %v", err)
	}
}

func TestApplyPaidOrderRewardAmountMapping(t *testing.T) {
	cases := []struct {
		productID string
		cadence   string
		amount    int64
		planType  string
	}{
		{domain.PolarProductPremiumID, "monthly", 50, "PREMIUM"},
		{domain.PolarProductPremiumID, "yearly", 500, "PREMIUM"},
		{domain.PolarProductProID, "monthly", 100, "PRO"},
		{domain.PolarProductProID, "yearly", 1000, "PRO"},
	}
	for _, testCase := range cases {
		store := &fakeRewardStore{
			payer: &rewardPayer{ID: rewardPayerID}, payerFound: true,
			bot: rewardBotID, botFound: true,
			creditRaw: map[string]any{"token_balance": float64(testCase.amount)}, creditFound: true,
		}
		if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), domain.PolarRewardInput{
			OwnerUserID: rewardPayerID.Hex(), OrderID: "order-1",
			ProductID: testCase.productID, Cadence: testCase.cadence,
		}); err != nil {
			t.Fatalf("%s/%s: %v", testCase.productID, testCase.cadence, err)
		}
		if store.reserveCalls[0]["amount"] != testCase.amount ||
			store.reserveCalls[0]["metadata"].(bson.M)["description"] !=
				"Subscription reward for "+testCase.planType+" ("+testCase.cadence+")" {
			t.Fatalf("%s/%s fields = %+v", testCase.productID, testCase.cadence, store.reserveCalls[0])
		}
	}

	// Unknown cadences award nothing and do not read owners.
	store := &fakeRewardStore{}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), domain.PolarRewardInput{
		OwnerUserID: rewardPayerID.Hex(), OrderID: "order-x",
		ProductID: domain.PolarProductProID, Cadence: "weekly",
	}); err != nil {
		t.Fatalf("unknown cadence: %v", err)
	}
	if len(store.payerCalls) != 0 || len(store.reserveCalls) != 0 {
		t.Fatalf("unknown cadence effects = %+v", store)
	}
}

func TestApplyPaidOrderRewardPropagatesLookupErrors(t *testing.T) {
	failure := errors.New("db failed")
	store := &fakeRewardStore{reservationErr: failure}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("reservation read error = %v", err)
	}
	store = &fakeRewardStore{legacyErr: failure}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("legacy read error = %v", err)
	}
	store = &fakeRewardStore{payerErr: failure}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("payer error = %v", err)
	}
	store = &fakeRewardStore{
		payer: &rewardPayer{
			ID: rewardPayerID, ReferrerID: rewardReferrerID, HasReferrer: true, ReferralCodeUsed: "code",
		},
		payerFound: true, referralErr: failure,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("referral error = %v", err)
	}
	store = &fakeRewardStore{
		payer: &rewardPayer{
			ID: rewardPayerID, ReferrerID: rewardReferrerID, HasReferrer: true, ReferralCodeUsed: "code",
		},
		payerFound: true, activeReferral: true, existsErr: failure,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("referrer exists error = %v", err)
	}
	store = &fakeRewardStore{
		payer: &rewardPayer{ID: rewardPayerID}, payerFound: true, botErr: failure,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("bot error = %v", err)
	}
	store = &fakeRewardStore{
		payer: &rewardPayer{ID: rewardPayerID}, payerFound: true,
		bot: rewardBotID, botFound: true,
		reserveFunc: func(string, bson.M) (map[string]any, error) { return nil, failure },
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("reserve error = %v", err)
	}
	store = &fakeRewardStore{
		reservation:      map[string]any{"_id": bson.NewObjectID(), "user": rewardBotID, "amount": int64(50)},
		reservationFound: true, appliedErr: failure, creditFound: false,
	}
	if err := newRewardClient(store).ApplyPaidOrderReward(context.Background(), rewardInput()); err != failure {
		t.Fatalf("applied exists error = %v", err)
	}
	if !reflect.DeepEqual(rewardPlanType(domain.PolarProductProID), "PRO") {
		t.Fatal("plan type mapping mismatch")
	}
}
