package polar

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// fakeRewards is an atomic in-memory ledger with the Mongo adapter's rules.
type fakeRewards struct {
	mu       sync.Mutex
	reserved map[string]*Reservation
	docs     map[string]ReservationDoc
	balance  map[bson.ObjectID]float64
	applied  map[bson.ObjectID]map[bson.ObjectID]bool
	marked   map[bson.ObjectID]*float64
	legacy   bool
	codes    map[string]bson.ObjectID
	bot      *bson.ObjectID
	creditFn func() error
}

func newRewards(bot bson.ObjectID) *fakeRewards {
	return &fakeRewards{reserved: map[string]*Reservation{}, docs: map[string]ReservationDoc{}, balance: map[bson.ObjectID]float64{bot: 0},
		applied: map[bson.ObjectID]map[bson.ObjectID]bool{}, marked: map[bson.ObjectID]*float64{}, codes: map[string]bson.ObjectID{}, bot: &bot}
}

func (f *fakeRewards) EnsureIndex(context.Context) error { return nil }
func (f *fakeRewards) Find(_ context.Context, key string) (*Reservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.reserved[key]; r != nil {
		c := *r
		return &c, nil
	}
	return nil, nil
}
func (f *fakeRewards) LegacyRewardExists(context.Context, string, string) (bool, error) {
	return f.legacy, nil
}
func (f *fakeRewards) ReferralCodeActive(_ context.Context, code string, owner bson.ObjectID) (bool, error) {
	o, ok := f.codes[code]
	return ok && o == owner, nil
}
func (f *fakeRewards) UserExists(_ context.Context, id bson.ObjectID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.balance[id]
	return ok, nil
}
func (f *fakeRewards) BotUserID(context.Context) (*bson.ObjectID, error) { return f.bot, nil }
func (f *fakeRewards) Reserve(_ context.Context, doc ReservationDoc) (*Reservation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.reserved[doc.Key]; r != nil {
		c := *r
		return &c, nil
	}
	r := &Reservation{ID: bson.NewObjectID(), User: doc.User, Amount: doc.Amount}
	f.reserved[doc.Key], f.docs[doc.Key] = r, doc
	c := *r
	return &c, nil
}
func (f *fakeRewards) Credit(_ context.Context, r Reservation) (*float64, error) {
	if f.creditFn != nil {
		if err := f.creditFn(); err != nil {
			return nil, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.balance[r.User]; !ok || f.applied[r.User][r.ID] {
		return nil, nil
	}
	if f.applied[r.User] == nil {
		f.applied[r.User] = map[bson.ObjectID]bool{}
	}
	f.applied[r.User][r.ID] = true
	f.balance[r.User] += r.Amount
	b := f.balance[r.User]
	return &b, nil
}
func (f *fakeRewards) Credited(_ context.Context, user, id bson.ObjectID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.applied[user][id], nil
}
func (f *fakeRewards) MarkApplied(_ context.Context, id bson.ObjectID, balance *float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.reserved {
		if r.ID == id && r.AppliedAt == nil {
			now := time.Now()
			r.AppliedAt = &now
			f.marked[id] = balance
		}
	}
	return nil
}

func rewardInput() RewardInput {
	return RewardInput{OwnerUserID: ownerHex, OrderID: "ord-ü", ProductID: billing.ProProductID, Cadence: "yearly"}
}

func TestPaidOrderRewardIsReservedAndAppliedOnce(t *testing.T) {
	bot := bson.NewObjectID()
	store := newRewards(bot)
	users := newUsers(owner(t))
	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = ApplyPaidOrderReward(context.Background(), store, users, rewardInput())
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if store.balance[bot] != 1000 || len(store.reserved) != 1 {
		t.Fatalf("bot balance %v, reservations %d", store.balance[bot], len(store.reserved))
	}
	doc := store.docs["polar:paid-order:ord-ü"]
	if doc.Description != "Subscription reward for PRO (yearly)" || doc.TargetType != "bot" || doc.ReferredUser != oid(t, ownerHex) {
		t.Fatalf("reservation doc = %+v", doc)
	}
	r := store.reserved["polar:paid-order:ord-ü"]
	if r.AppliedAt == nil || store.marked[r.ID] == nil || *store.marked[r.ID] != 1000 {
		t.Fatal("receipt not applied with balance")
	}
}

func TestPaidOrderRewardRecoversLostResponse(t *testing.T) {
	bot := bson.NewObjectID()
	store := newRewards(bot)
	users := newUsers(owner(t))
	store.creditFn = func() error { store.creditFn = nil; return errors.New("connection reset after commit") }
	// First attempt reserves, then the credit response is lost before the write.
	if err := ApplyPaidOrderReward(context.Background(), store, users, rewardInput()); err == nil {
		t.Fatal("lost response must fail the attempt")
	}
	// Simulate the commit having happened server-side.
	r := store.reserved["polar:paid-order:ord-ü"]
	store.applied[bot] = map[bson.ObjectID]bool{r.ID: true}
	store.balance[bot] = 1000
	if err := ApplyPaidOrderReward(context.Background(), store, users, rewardInput()); err != nil {
		t.Fatal(err)
	}
	if store.balance[bot] != 1000 || r.AppliedAt == nil || store.marked[r.ID] != nil {
		t.Fatal("replay double-credited or invented a historical balance")
	}
}

func TestPaidOrderRewardBeneficiaryAndGuards(t *testing.T) {
	ctx := context.Background()
	referrer := bson.NewObjectID()
	o := owner(t)
	o.ReferrerID, o.ReferralCodeUsed = &referrer, "ÁLVARO_1"
	store := newRewards(bson.NewObjectID())
	store.balance[referrer] = 5
	store.codes["álvaro_1"] = referrer
	if err := ApplyPaidOrderReward(ctx, store, newUsers(o), rewardInput()); err != nil {
		t.Fatal(err)
	}
	if store.balance[referrer] != 1005 || store.docs["polar:paid-order:ord-ü"].TargetType != "referrer" {
		t.Fatal("active referral code did not receive the reward")
	}
	legacy := newRewards(bson.NewObjectID())
	legacy.legacy = true
	if err := ApplyPaidOrderReward(ctx, legacy, newUsers(owner(t)), rewardInput()); err != nil || len(legacy.reserved) != 0 {
		t.Fatal("legacy reward must block a new reservation")
	}
	if err := ApplyPaidOrderReward(ctx, legacy, newUsers(), RewardInput{OrderID: " \u3000"}); err == nil {
		t.Fatal("blank order accepted")
	}
	free := newRewards(bson.NewObjectID())
	if err := ApplyPaidOrderReward(ctx, free, newUsers(owner(t)), RewardInput{OwnerUserID: ownerHex, OrderID: "o", ProductID: billing.FreeProductID, Cadence: "monthly"}); err != nil || len(free.reserved) != 0 {
		t.Fatal("free plan earned a reward")
	}
}

func TestRewardsHandlerFilters(t *testing.T) {
	ctx := context.Background()
	var applied []RewardInput
	h := newHarness(t, owner(t))
	h.deps.ApplyReward = func(_ context.Context, r RewardInput) error { applied = append(applied, r); return nil }
	paid := func(p bson.M) error { return h.deps.Rewards(ctx, event("r", "billing.order.paid", p)) }
	base := func() bson.M {
		return bson.M{"customerId": "cus", "orderId": "o1", "paid": true, "status": "paid", "subscriptionId": "s", "totalAmount": int32(999), "productId": billing.PremiumProductID, "cadence": "monthly"}
	}
	trial := base()
	trial["totalAmount"] = int32(0)
	oneTime := base()
	delete(oneTime, "subscriptionId")
	if paid(trial) != nil || paid(oneTime) != nil || len(applied) != 0 {
		t.Fatal("trial or one-time order rewarded")
	}
	noCadence := base()
	delete(noCadence, "cadence")
	if err := paid(noCadence); err == nil || err.Error() != "Polar paid order is missing its billing cadence" {
		t.Fatalf("cadence err = %v", err)
	}
	unpaid := base()
	unpaid["paid"] = false
	if paid(unpaid) == nil {
		t.Fatal("unpaid order accepted")
	}
	if err := paid(base()); err != nil || len(applied) != 1 || applied[0].OwnerUserID != ownerHex || applied[0].OrderID != "o1" {
		t.Fatalf("reward = %v, %v", applied, err)
	}
}
