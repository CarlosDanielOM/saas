package gifts

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/polar"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// Collection is mongoose model 'CreditGift' (timestamps createdAt/updatedAt).
// Gifts and their checkout reservations are permanent receipts: no TTL.
const Collection = "creditgifts"

const (
	StatusAwaitingPayment = "awaiting_payment"
	StatusPaymentReceived = "payment_received"
	StatusDelivering      = "delivering"
	StatusDelivered       = "delivered"
	StatusNeedsSupport    = "needs_support"
	StatusExpired         = "expired"
)

// LeaseDuration is the durable processing lease; the worker watchdog is shorter.
const LeaseDuration = 120 * time.Second

const dbTimeout = 5 * time.Second

// Gift is the creditgifts document. Optional fields are zero when absent;
// _id is the hex SHA-256 binding buyer and request ID.
type Gift struct {
	ID                         string        `bson:"_id"`
	BuyerID                    bson.ObjectID `bson:"buyerId"`
	RecipientID                bson.ObjectID `bson:"recipientId"`
	BuyerLogin                 string        `bson:"buyerLogin"`
	RecipientLogin             string        `bson:"recipientLogin"`
	RecipientName              string        `bson:"recipientName"`
	RecipientChannelID         string        `bson:"recipientChannelId"`
	ProductID                  string        `bson:"productId"`
	FulfillmentProductID       string        `bson:"fulfillmentProductId"`
	BenefitID                  string        `bson:"benefitId"`
	Credits                    float64       `bson:"credits"`
	PriceAmount                float64       `bson:"priceAmount"`
	PriceCurrency              string        `bson:"priceCurrency"`
	Status                     string        `bson:"status"`
	NoRefundsAcknowledgedAt    time.Time     `bson:"noRefundsAcknowledgedAt"`
	PurchaseCreateStartedAt    time.Time     `bson:"purchaseCreateStartedAt"`
	CheckoutID                 string        `bson:"checkoutId"`
	PaidOrderID                string        `bson:"paidOrderId"`
	BuyerCustomerID            string        `bson:"buyerCustomerId"`
	PaidAt                     time.Time     `bson:"paidAt"`
	FulfillmentCreateStartedAt time.Time     `bson:"fulfillmentCreateStartedAt"`
	FulfillmentCheckoutID      string        `bson:"fulfillmentCheckoutId"`
	FulfillmentOrderID         string        `bson:"fulfillmentOrderId"`
	RecipientCustomerID        string        `bson:"recipientCustomerId"`
	GrantID                    string        `bson:"grantId"`
	DeliveredAt                time.Time     `bson:"deliveredAt"`
	ExpiredAt                  time.Time     `bson:"expiredAt"`
	AnnouncedAt                time.Time     `bson:"announcedAt"`
	AnnouncementMessageID      string        `bson:"announcementMessageId"`
	AnnouncementStoppedAt      time.Time     `bson:"announcementStoppedAt"`
	AnnouncementAttempts       int           `bson:"announcementAttempts"`
	Attempts                   int           `bson:"attempts"`
	NextAttemptAt              time.Time     `bson:"nextAttemptAt"`
	LastError                  string        `bson:"lastError"`
	LeaseToken                 string        `bson:"leaseToken"`
	LeaseUntil                 time.Time     `bson:"leaseUntil"`
	CreatedAt                  time.Time     `bson:"createdAt"`
	UpdatedAt                  time.Time     `bson:"updatedAt"`
}

// Patch is an ordered $set. A polar.Undefined value is dropped from the write
// (mongoose strips undefined) but still clears the in-memory field, exactly
// like Object.assign in the source.
type Patch = bson.D

func set(kv ...any) Patch {
	p := make(Patch, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		p = append(p, bson.E{Key: kv[i].(string), Value: kv[i+1]})
	}
	return p
}

// storable converts a patch to the persisted $set with timestamps.
func storable(p Patch, now time.Time) bson.D {
	out := make(bson.D, 0, len(p)+1)
	for _, e := range p {
		if e.Value == polar.Undefined {
			continue
		}
		out = append(out, e)
	}
	return append(out, bson.E{Key: "updatedAt", Value: polar.Millis(now)})
}

// Apply mirrors a patch into memory.
func (g *Gift) Apply(p Patch) {
	for _, e := range p {
		s, _ := e.Value.(string)
		t, _ := e.Value.(time.Time)
		switch e.Key {
		case "status":
			g.Status = s
		case "checkoutId":
			g.CheckoutID = s
		case "buyerCustomerId":
			g.BuyerCustomerID = s
		case "paidOrderId":
			g.PaidOrderID = s
		case "paidAt":
			g.PaidAt = t
		case "fulfillmentCreateStartedAt":
			g.FulfillmentCreateStartedAt = t
		case "fulfillmentCheckoutId":
			g.FulfillmentCheckoutID = s
		case "fulfillmentOrderId":
			g.FulfillmentOrderID = s
		case "recipientCustomerId":
			g.RecipientCustomerID = s
		case "grantId":
			g.GrantID = s
		case "deliveredAt":
			g.DeliveredAt = t
		case "expiredAt":
			g.ExpiredAt = t
		case "announcedAt":
			g.AnnouncedAt = t
		case "announcementMessageId":
			g.AnnouncementMessageID = s
		case "announcementStoppedAt":
			g.AnnouncementStoppedAt = t
		case "announcementAttempts":
			g.AnnouncementAttempts = int(e.Value.(int32))
		case "attempts":
			g.Attempts = int(e.Value.(int32))
		case "lastError":
			g.LastError = s
		case "nextAttemptAt":
			g.NextAttemptAt = t
		}
	}
}

// Store is the creditgifts and users persistence of the worker. Every write
// that follows a claim is fenced by the lease token and an unexpired lease.
type Store interface {
	Claim(ctx context.Context, now time.Time, token string) (*Gift, error)
	Update(ctx context.Context, id, token string, p Patch) (bool, error)
	Expire(ctx context.Context, id, token string, p Patch, noCheckout bool) (bool, error)
	Alive(ctx context.Context, id, token string) (bool, error)
	Paid(ctx context.Context, id string) (bool, error)
	Release(ctx context.Context, id, token string, next time.Time) error
	Find(ctx context.Context, id string) (*Gift, error)
	RecordPayment(ctx context.Context, id string, p Patch) error
	User(ctx context.Context, id bson.ObjectID) (*polar.User, error)
	LinkRecipientCustomer(ctx context.Context, userID bson.ObjectID, customerID string) (bool, error)
}

// ClaimFilter selects due, unleased work: unpaid/undelivered gifts, and
// delivered gifts until their announcement finished or stopped.
func ClaimFilter(now time.Time) bson.M {
	return bson.M{
		"nextAttemptAt": bson.M{"$lte": now},
		"$and": bson.A{
			bson.M{"$or": bson.A{bson.M{"leaseUntil": bson.M{"$exists": false}}, bson.M{"leaseUntil": bson.M{"$lte": now}}}},
			bson.M{"$or": bson.A{
				bson.M{"status": bson.M{"$nin": bson.A{StatusDelivered, StatusExpired}}},
				bson.M{"status": StatusDelivered, "announcedAt": bson.M{"$exists": false}, "announcementStoppedAt": bson.M{"$exists": false}},
			}},
		},
	}
}

// Fence matches only while this token holds an unexpired lease.
func Fence(id, token string, now time.Time) bson.M {
	return bson.M{"_id": id, "leaseToken": token, "leaseUntil": bson.M{"$gt": polar.Millis(now)}}
}

// Database binds the process Mongo provider to a caller name.
func Database(env *core.Env, caller string) func(context.Context) (*mongo.Database, error) {
	return func(ctx context.Context) (*mongo.Database, error) { return env.Mongo.Database(ctx, caller) }
}

type mongoStore struct {
	db  func(context.Context) (*mongo.Database, error)
	now func() time.Time
}

// NewStore returns the Mongo store; WRITE is { w: 1, j: true }.
func NewStore(db func(context.Context) (*mongo.Database, error), now func() time.Time) Store {
	return mongoStore{db: db, now: now}
}

var journaled = func() *writeconcern.WriteConcern { j := true; return &writeconcern.WriteConcern{W: 1, Journal: &j} }()

// noURL applies the schema's select:false checkout URL.
var noURL = bson.M{"checkoutUrl": 0}

func (s mongoStore) coll(ctx context.Context, name string) (*mongo.Collection, error) {
	db, err := s.db(ctx)
	if err != nil {
		return nil, err
	}
	return db.Collection(name, options.Collection().SetWriteConcern(journaled)), nil
}

func (s mongoStore) Claim(ctx context.Context, now time.Time, token string) (*Gift, error) {
	c, err := s.coll(ctx, Collection)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	now = polar.Millis(now)
	update := bson.M{"$set": bson.D{{Key: "leaseToken", Value: token}, {Key: "leaseUntil", Value: now.Add(LeaseDuration)}, {Key: "updatedAt", Value: now}}}
	opts := options.FindOneAndUpdate().SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).SetReturnDocument(options.After).SetProjection(noURL)
	var g Gift
	err = c.FindOneAndUpdate(ctx, ClaimFilter(now), update, opts).Decode(&g)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (s mongoStore) updateOne(ctx context.Context, filter bson.M, update bson.M) (bool, error) {
	c, err := s.coll(ctx, Collection)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	res, err := c.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}

func (s mongoStore) Update(ctx context.Context, id, token string, p Patch) (bool, error) {
	now := s.now()
	return s.updateOne(ctx, Fence(id, token, now), bson.M{"$set": storable(p, now)})
}

func (s mongoStore) Expire(ctx context.Context, id, token string, p Patch, noCheckout bool) (bool, error) {
	now := s.now()
	filter := Fence(id, token, now)
	filter["paidAt"] = bson.M{"$exists": false}
	if noCheckout {
		filter["checkoutId"] = bson.M{"$exists": false}
	}
	return s.updateOne(ctx, filter, bson.M{"$set": storable(p, now)})
}

func (s mongoStore) exists(ctx context.Context, filter bson.M) (bool, error) {
	c, err := s.coll(ctx, Collection)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	err = c.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (s mongoStore) Alive(ctx context.Context, id, token string) (bool, error) {
	return s.exists(ctx, Fence(id, token, s.now()))
}

func (s mongoStore) Paid(ctx context.Context, id string) (bool, error) {
	return s.exists(ctx, bson.M{"_id": id, "paidAt": bson.M{"$exists": true}})
}

func (s mongoStore) Release(ctx context.Context, id, token string, next time.Time) error {
	now := s.now()
	_, err := s.updateOne(ctx, Fence(id, token, now), bson.M{
		"$set":   bson.D{{Key: "nextAttemptAt", Value: polar.Millis(next)}, {Key: "updatedAt", Value: polar.Millis(now)}},
		"$unset": bson.D{{Key: "leaseToken", Value: ""}, {Key: "leaseUntil", Value: ""}},
	})
	return err
}

func (s mongoStore) Find(ctx context.Context, id string) (*Gift, error) {
	c, err := s.coll(ctx, Collection)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	var g Gift
	err = c.FindOne(ctx, bson.M{"_id": id}, options.FindOne().SetProjection(noURL)).Decode(&g)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

// RecordPayment never overwrites an earlier payment; it holds no lease.
func (s mongoStore) RecordPayment(ctx context.Context, id string, p Patch) error {
	_, err := s.updateOne(ctx, bson.M{"_id": id, "paidAt": bson.M{"$exists": false}}, bson.M{"$set": storable(p, s.now())})
	return err
}

func (s mongoStore) User(ctx context.Context, id bson.ObjectID) (*polar.User, error) {
	c, err := s.coll(ctx, polar.UsersCollection)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	var u polar.User
	err = c.FindOne(ctx, bson.M{"_id": id}, options.FindOne().SetProjection(bson.M{"polar_credit_snapshot": 0, "applied_credit_transaction_ids": 0})).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// RecipientLinkFilter pins the recipient's Polar link to the fulfillment customer.
func RecipientLinkFilter(userID bson.ObjectID, customerID string) bson.M {
	return bson.M{"_id": userID, "$or": bson.A{
		bson.M{"polar_sh_customer_id": nil}, bson.M{"polar_sh_customer_id": ""}, bson.M{"polar_sh_customer_id": customerID},
	}}
}

func (s mongoStore) LinkRecipientCustomer(ctx context.Context, userID bson.ObjectID, customerID string) (bool, error) {
	c, err := s.coll(ctx, polar.UsersCollection)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	res, err := c.UpdateOne(ctx, RecipientLinkFilter(userID, customerID),
		bson.M{"$set": bson.D{{Key: "polar_sh_customer_id", Value: customerID}, {Key: "updated_at", Value: polar.Millis(s.now())}}})
	if err != nil {
		return false, err
	}
	return res.MatchedCount > 0, nil
}
