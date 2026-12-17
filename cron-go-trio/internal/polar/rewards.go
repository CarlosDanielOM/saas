package polar

import (
	"context"
	"errors"
	"sync"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// Mongoose collections: model 'CreditTransaction' and 'ReferralCode'
// (timestamps createdAt/updatedAt).
const (
	CreditTransactionsCollection = "credittransactions"
	ReferralCodesCollection      = "referralcodes"
	SubscriptionRewardType       = "subscription_reward"
	BotLogin                     = "domdimabot"
)

// RewardInput identifies one confirmed paid subscription order.
type RewardInput struct {
	OwnerUserID, OrderID, ProductID, Cadence string
}

// Rewards ports applyPolarRewardDomainEvent.
func (d *Deps) Rewards(ctx context.Context, e domain.Event) error {
	if e.Source != Source || e.Type != "billing.order.paid" {
		return nil
	}
	p := e.Payload
	if p["paid"] != true || str(p["orderId"]) == "" {
		return errors.New("Polar rewards require a confirmed paid order")
	}
	// Polar also emits order.paid for $0 trial starts; one-time orders have no
	// subscription. Older rows without an amount fail closed on replay.
	total, ok := bsonNumber(p["totalAmount"])
	if str(p["subscriptionId"]) == "" || !ok || total == 0 || total <= 0 {
		return nil
	}
	product := str(p["productId"])
	if product != billing.PremiumProductID && product != billing.ProProductID {
		return nil
	}
	cadence := str(p["cadence"])
	if cadence == "" {
		return errors.New("Polar paid order is missing its billing cadence")
	}
	owner, err := d.Owner(ctx, e)
	if err != nil {
		return err
	}
	return d.ApplyReward(ctx, RewardInput{OwnerUserID: owner.ID.Hex(), OrderID: str(p["orderId"]), ProductID: product, Cadence: cadence})
}

// planType mirrors getPlanTypeFromProductId.
func planType(productID string) string {
	switch productID {
	case billing.ProProductID:
		return "PRO"
	case billing.PremiumProductID:
		return "PREMIUM"
	}
	return "FREE"
}

// RewardAmount mirrors getBotSubscriptionRewardAmount.
func RewardAmount(plan, cadence string) float64 {
	rewards := map[string]map[string]float64{
		"PREMIUM": {"monthly": 50, "yearly": 500},
		"PRO":     {"monthly": 100, "yearly": 1000},
	}
	return rewards[plan][cadence]
}

// Reservation is the durable credit transaction row of one paid order.
type Reservation struct {
	ID        bson.ObjectID `bson:"_id"`
	User      bson.ObjectID `bson:"user"`
	Amount    float64       `bson:"amount"`
	AppliedAt *time.Time    `bson:"appliedAt"`
}

// ReservationDoc is inserted once per idempotency key.
type ReservationDoc struct {
	Key, ReferralCodeUsed, OrderID, ProductID, Description, TargetType string
	User, ReferredUser                                                 bson.ObjectID
	Amount                                                             float64
}

// RewardStore is the ledger persistence of paid-order rewards.
type RewardStore interface {
	EnsureIndex(ctx context.Context) error
	Find(ctx context.Context, key string) (*Reservation, error)
	LegacyRewardExists(ctx context.Context, orderID, key string) (bool, error)
	ReferralCodeActive(ctx context.Context, code string, owner bson.ObjectID) (bool, error)
	UserExists(ctx context.Context, id bson.ObjectID) (bool, error)
	BotUserID(ctx context.Context) (*bson.ObjectID, error)
	Reserve(ctx context.Context, doc ReservationDoc) (*Reservation, error)
	// Credit atomically increments and records the receipt; balance is nil when
	// the receipt already existed (or the user is gone).
	Credit(ctx context.Context, r Reservation) (balance *float64, err error)
	Credited(ctx context.Context, userID, reservationID bson.ObjectID) (bool, error)
	MarkApplied(ctx context.Context, id bson.ObjectID, balance *float64) error
}

// ApplyPaidOrderReward ports applyPaidOrderReward: a durable reservation keyed
// by order, then one atomic increment-plus-receipt user write, then appliedAt.
// Retries are safe even when a successful response is lost.
func ApplyPaidOrderReward(ctx context.Context, store RewardStore, users Users, in RewardInput) error {
	if Trim(in.OrderID) == "" {
		return errors.New("Paid order reward requires an order ID")
	}
	if err := store.EnsureIndex(ctx); err != nil {
		return err
	}
	key := "polar:paid-order:" + in.OrderID
	res, err := store.Find(ctx, key)
	if err != nil {
		return err
	}
	if res == nil {
		plan := planType(in.ProductID)
		amount := RewardAmount(plan, in.Cadence)
		if amount <= 0 {
			return nil
		}
		// Old rewards stored the order ID; a concurrent reservation is not evidence.
		legacy, err := store.LegacyRewardExists(ctx, in.OrderID, key)
		if err != nil || legacy {
			return err
		}
		ownerID, err := bson.ObjectIDFromHex(in.OwnerUserID)
		if err != nil {
			return errors.New("Paid order reward requires a canonical owner user ID")
		}
		payer, err := users.FindByID(ctx, ownerID, false)
		if err != nil {
			return err
		}
		if payer == nil {
			return errors.New("Paid order reward owner not found")
		}
		var beneficiary *bson.ObjectID
		target := "bot"
		if payer.ReferrerID != nil && payer.ReferralCodeUsed != "" {
			active, err := store.ReferralCodeActive(ctx, Lower(payer.ReferralCodeUsed), *payer.ReferrerID)
			if err != nil {
				return err
			}
			if active {
				exists, err := store.UserExists(ctx, *payer.ReferrerID)
				if err != nil {
					return err
				}
				if exists {
					beneficiary, target = payer.ReferrerID, "referrer"
				}
			}
		}
		if beneficiary == nil {
			if beneficiary, err = store.BotUserID(ctx); err != nil {
				return err
			}
			if beneficiary == nil {
				return errors.New("Paid order reward beneficiary not found")
			}
		}
		res, err = store.Reserve(ctx, ReservationDoc{Key: key, User: *beneficiary, Amount: amount, ReferralCodeUsed: payer.ReferralCodeUsed,
			ReferredUser: payer.ID, OrderID: in.OrderID, ProductID: in.ProductID, TargetType: target,
			Description: "Subscription reward for " + plan + " (" + in.Cadence + ")"})
		if err != nil {
			return err
		}
	}
	if res == nil {
		return errors.New("Paid order reward reservation not found")
	}
	if res.AppliedAt != nil {
		return nil
	}
	balance, err := store.Credit(ctx, *res)
	if err != nil {
		return err
	}
	if balance == nil {
		credited, err := store.Credited(ctx, res.User, res.ID)
		if err != nil {
			return err
		}
		if !credited {
			return errors.New("Paid order reward reserved beneficiary not found")
		}
	}
	// A replay cannot reconstruct the historical balance; keep null then.
	return store.MarkApplied(ctx, res.ID, balance)
}

// --- Mongo adapter ---------------------------------------------------------

var journaled = func() *writeconcern.WriteConcern { j := true; return &writeconcern.WriteConcern{W: 1, Journal: &j} }()

type mongoRewards struct {
	db  func(context.Context) (*mongo.Database, error)
	now func() time.Time
}

var indexMu sync.Mutex
var indexReady bool

func (m mongoRewards) coll(ctx context.Context, name string) (*mongo.Collection, error) {
	db, err := m.db(ctx)
	if err != nil {
		return nil, err
	}
	return db.Collection(name, options.Collection().SetWriteConcern(journaled)), nil
}

// EnsureIndex is CreditTransactionSchema.init(): the unique partial key index
// must exist before any reservation. Success is cached per process.
func (m mongoRewards) EnsureIndex(ctx context.Context) error {
	indexMu.Lock()
	defer indexMu.Unlock()
	if indexReady {
		return nil
	}
	c, err := m.coll(ctx, CreditTransactionsCollection)
	if err != nil {
		return err
	}
	_, err = c.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "idempotencyKey", Value: 1}},
		Options: options.Index().SetName("idempotencyKey_1").SetUnique(true).
			SetPartialFilterExpression(bson.M{"idempotencyKey": bson.M{"$type": "string"}})})
	if err == nil {
		indexReady = true
	}
	return err
}

func (m mongoRewards) Find(ctx context.Context, key string) (*Reservation, error) {
	c, err := m.coll(ctx, CreditTransactionsCollection)
	if err != nil {
		return nil, err
	}
	var r Reservation
	err = c.FindOne(ctx, bson.M{"idempotencyKey": key}).Decode(&r)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &r, err
}

func (m mongoRewards) exists(ctx context.Context, name string, filter bson.M) (bool, error) {
	c, err := m.coll(ctx, name)
	if err != nil {
		return false, err
	}
	err = c.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (m mongoRewards) LegacyRewardExists(ctx context.Context, orderID, key string) (bool, error) {
	return m.exists(ctx, CreditTransactionsCollection, bson.M{"type": SubscriptionRewardType, "metadata.subscriptionId": orderID, "idempotencyKey": bson.M{"$ne": key}})
}

func (m mongoRewards) ReferralCodeActive(ctx context.Context, code string, owner bson.ObjectID) (bool, error) {
	return m.exists(ctx, ReferralCodesCollection, bson.M{"code": code, "owner": owner, "active": true})
}

func (m mongoRewards) UserExists(ctx context.Context, id bson.ObjectID) (bool, error) {
	return m.exists(ctx, UsersCollection, bson.M{"_id": id})
}

func (m mongoRewards) BotUserID(ctx context.Context) (*bson.ObjectID, error) {
	c, err := m.coll(ctx, UsersCollection)
	if err != nil {
		return nil, err
	}
	var u struct {
		ID bson.ObjectID `bson:"_id"`
	}
	err = c.FindOne(ctx, bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "name": BotLogin}}},
		options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u.ID, nil
}

// ReservationUpdate is the mongoose upsert: $setOnInsert with schema defaults
// (balanceAfter null) and timestamps.
func ReservationUpdate(doc ReservationDoc, now time.Time) bson.M {
	var code any
	if doc.ReferralCodeUsed != "" {
		code = doc.ReferralCodeUsed
	}
	metadata := bson.D{
		{Key: "referralCodeUsed", Value: code},
		{Key: "referredUserId", Value: doc.ReferredUser},
		{Key: "subscriptionId", Value: doc.OrderID},
		{Key: "planId", Value: doc.ProductID},
		{Key: "description", Value: doc.Description},
		{Key: "externalReference", Value: doc.Key},
		{Key: "rewardTargetType", Value: doc.TargetType},
	}
	return bson.M{
		"$setOnInsert": bson.D{
			{Key: "idempotencyKey", Value: doc.Key},
			{Key: "user", Value: doc.User},
			{Key: "type", Value: SubscriptionRewardType},
			{Key: "amount", Value: JSNumber(doc.Amount)},
			{Key: "metadata", Value: metadata},
			{Key: "balanceAfter", Value: nil},
			{Key: "createdAt", Value: Millis(now)},
		},
		"$set": bson.M{"updatedAt": Millis(now)},
	}
}

func (m mongoRewards) Reserve(ctx context.Context, doc ReservationDoc) (*Reservation, error) {
	c, err := m.coll(ctx, CreditTransactionsCollection)
	if err != nil {
		return nil, err
	}
	var r Reservation
	err = c.FindOneAndUpdate(ctx, bson.M{"idempotencyKey": doc.Key}, ReservationUpdate(doc, m.now()),
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&r)
	if mongo.IsDuplicateKeyError(err) {
		return m.Find(ctx, doc.Key)
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (m mongoRewards) Credit(ctx context.Context, r Reservation) (*float64, error) {
	c, err := m.coll(ctx, UsersCollection)
	if err != nil {
		return nil, err
	}
	var u struct {
		Balance float64 `bson:"token_balance"`
	}
	err = c.FindOneAndUpdate(ctx,
		bson.M{"_id": r.User, "applied_credit_transaction_ids": bson.M{"$ne": r.ID}},
		bson.M{"$inc": bson.M{"token_balance": JSNumber(r.Amount)}, "$addToSet": bson.M{"applied_credit_transaction_ids": r.ID},
			"$set": bson.M{"updated_at": Millis(m.now())}},
		options.FindOneAndUpdate().SetReturnDocument(options.After).SetProjection(bson.M{"token_balance": 1})).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u.Balance, nil
}

func (m mongoRewards) Credited(ctx context.Context, userID, reservationID bson.ObjectID) (bool, error) {
	return m.exists(ctx, UsersCollection, bson.M{"_id": userID, "applied_credit_transaction_ids": reservationID})
}

func (m mongoRewards) MarkApplied(ctx context.Context, id bson.ObjectID, balance *float64) error {
	c, err := m.coll(ctx, CreditTransactionsCollection)
	if err != nil {
		return err
	}
	now := Millis(m.now())
	set := bson.D{{Key: "appliedAt", Value: now}}
	if balance != nil {
		set = append(set, bson.E{Key: "balanceAfter", Value: JSNumber(*balance)})
	}
	set = append(set, bson.E{Key: "updatedAt", Value: now})
	_, err = c.UpdateOne(ctx, bson.M{"_id": id, "appliedAt": bson.M{"$exists": false}}, bson.M{"$set": set})
	return err
}
