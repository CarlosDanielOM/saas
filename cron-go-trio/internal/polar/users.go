package polar

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// UsersCollection is mongoose model 'users' (timestamps created_at/updated_at).
const UsersCollection = "users"

// dbTimeout stands in for the source's maxTimeMS 5000 on bounded reads/writes.
const dbTimeout = 5 * time.Second

type Account struct {
	Type  string `bson:"type"`
	ID    string `bson:"id"`
	Name  string `bson:"name"`
	Email string `bson:"email"`
}

type CreditSnapshot struct {
	OccurredAt time.Time `bson:"occurredAt"`
	EventKey   string    `bson:"eventKey"`
	Meters     bson.A    `bson:"meters"`
}

// User is the lean users document subset these handlers read. Missing and
// null strings decode to "". Email and Name keep presence for JSON bodies.
type User struct {
	ID                 bson.ObjectID   `bson:"_id"`
	Name               bson.RawValue   `bson:"name"`
	Email              bson.RawValue   `bson:"email"`
	Accounts           []Account       `bson:"accounts"`
	Language           string          `bson:"language"`
	CustomerID         string          `bson:"polar_sh_customer_id"`
	PlanTier           string          `bson:"plan_tier"`
	PlanUntil          *time.Time      `bson:"plan_tier_until"`
	PlanEventAt        *time.Time      `bson:"polar_plan_event_at"`
	PlanEventKey       string          `bson:"polar_plan_event_key"`
	PlanEffectsPending bool            `bson:"polar_plan_effects_pending"`
	Fingerprint        *string         `bson:"polar_plan_entitlement_fingerprint"`
	CreditSnapshot     *CreditSnapshot `bson:"polar_credit_snapshot"`
	ReferrerID         *bson.ObjectID  `bson:"referrerId"`
	ReferralCodeUsed   string          `bson:"referralCodeUsed"`
	TokenBalance       bson.RawValue   `bson:"token_balance"`
	ReminderDays       int             `bson:"billing_reminder_days"` // 0 when never chosen
}

// TwitchAccountIDs keeps every account of type twitch, in stored order.
func (u *User) TwitchAccountIDs() []string {
	var ids []string
	for _, a := range u.Accounts {
		if a.Type == "twitch" {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

// TwitchAccount is the first twitch account with an id and a name.
func (u *User) TwitchAccount() (Account, bool) {
	for _, a := range u.Accounts {
		if a.Type == "twitch" && a.ID != "" && a.Name != "" {
			return a, true
		}
	}
	return Account{}, false
}

// Billing converts to the shared billing view.
func (u *User) Billing() billing.User {
	b := billing.User{CustomerID: u.CustomerID, PlanTier: u.PlanTier, ExternalID: u.ID.Hex(), PlanEventKey: u.PlanEventKey}
	if u.PlanUntil != nil {
		b.PlanUntil = *u.PlanUntil
	}
	if u.PlanEventAt != nil {
		b.PlanEventAt = *u.PlanEventAt
	}
	return b
}

// JSONText converts a raw BSON string for JSON.stringify: absent is undefined.
func JSONText(v bson.RawValue) any {
	if v.Type == 0 {
		return Undefined
	}
	if s, ok := v.StringValueOK(); ok {
		return s
	}
	return nil
}

// leanProjection applies the schema's select:false paths.
var leanProjection = bson.M{"polar_credit_snapshot": 0, "applied_credit_transaction_ids": 0}

// PlanWrite is one versioned plan projection.
type PlanWrite struct {
	OwnerID     bson.ObjectID
	CustomerID  string // owner's pinned link, "" matches null or missing
	ObservedAt  time.Time
	EventKey    string
	Tier        string
	Until       *time.Time
	Fingerprint string
	SetPending  bool
}

// Users is the persistence the Polar handlers need.
type Users interface {
	FindByID(ctx context.Context, id bson.ObjectID, snapshot bool) (*User, error)
	FindLinked(ctx context.Context, customerID string) (*User, error)
	FindByTwitch(ctx context.Context, provider, accountID string, unlinkedOr string) (*User, error)
	ProjectPlan(ctx context.Context, w PlanWrite) (*User, error)
	ClearPending(ctx context.Context, id bson.ObjectID, eventKey string) error
	SaveCreditSnapshot(ctx context.Context, id bson.ObjectID, s CreditSnapshot) (*User, error)
}

type mongoUsers struct {
	db  func(context.Context) (*mongo.Database, error)
	now func() time.Time
}

func (m mongoUsers) coll(ctx context.Context) (*mongo.Collection, error) {
	db, err := m.db(ctx)
	if err != nil {
		return nil, err
	}
	return db.Collection(UsersCollection), nil
}

func (m mongoUsers) one(ctx context.Context, filter bson.M, projection bson.M) (*User, error) {
	c, err := m.coll(ctx)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, dbTimeout)
	defer cancel()
	var u User
	err = c.FindOne(ctx, filter, options.FindOne().SetProjection(projection)).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (m mongoUsers) FindByID(ctx context.Context, id bson.ObjectID, snapshot bool) (*User, error) {
	projection := leanProjection
	if snapshot {
		projection = bson.M{"applied_credit_transaction_ids": 0}
	}
	return m.one(ctx, bson.M{"_id": id}, projection)
}

func (m mongoUsers) FindLinked(ctx context.Context, customerID string) (*User, error) {
	return m.one(ctx, bson.M{"polar_sh_customer_id": customerID}, bson.M{"_id": 1, "polar_sh_customer_id": 1})
}

// FindByTwitch matches a streaming account; with unlinkedOr it also requires
// an empty Polar link or that exact customer.
func (m mongoUsers) FindByTwitch(ctx context.Context, provider, accountID string, unlinkedOr string) (*User, error) {
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": provider, "id": accountID}}}
	if unlinkedOr != "" {
		filter["$or"] = bson.A{bson.M{"polar_sh_customer_id": nil}, bson.M{"polar_sh_customer_id": ""}, bson.M{"polar_sh_customer_id": unlinkedOr}}
	}
	return m.one(ctx, filter, bson.M{"_id": 1})
}

// PlanFilter is the ordered, link-pinned plan write condition.
func PlanFilter(w PlanWrite) bson.M {
	var customer any
	if w.CustomerID != "" {
		customer = w.CustomerID
	}
	return bson.M{
		"_id":                  w.OwnerID,
		"polar_sh_customer_id": customer,
		"$or": bson.A{
			bson.M{"polar_plan_event_at": bson.M{"$exists": false}},
			bson.M{"polar_plan_event_at": bson.M{"$lt": w.ObservedAt}},
			bson.M{"polar_plan_event_at": w.ObservedAt, "polar_plan_event_key": bson.M{"$lte": w.EventKey}},
		},
	}
}

// PlanUpdate sets the projection; mongoose timestamps add updated_at.
func PlanUpdate(w PlanWrite, now time.Time) bson.M {
	var until any
	if w.Until != nil {
		until = *w.Until
	}
	set := bson.D{
		{Key: "plan_tier", Value: w.Tier},
		{Key: "plan_tier_until", Value: until},
		{Key: "polar_plan_event_at", Value: w.ObservedAt},
		{Key: "polar_plan_event_key", Value: w.EventKey},
		{Key: "polar_plan_entitlement_fingerprint", Value: w.Fingerprint},
	}
	if w.SetPending {
		set = append(set, bson.E{Key: "polar_plan_effects_pending", Value: true})
	}
	set = append(set, bson.E{Key: "updated_at", Value: Millis(now)})
	return bson.M{"$set": set}
}

func (m mongoUsers) ProjectPlan(ctx context.Context, w PlanWrite) (*User, error) {
	c, err := m.coll(ctx)
	if err != nil {
		return nil, err
	}
	var u User
	opts := options.FindOneAndUpdate().SetReturnDocument(options.After).SetProjection(leanProjection)
	err = c.FindOneAndUpdate(ctx, PlanFilter(w), PlanUpdate(w, m.now()), opts).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

func (m mongoUsers) ClearPending(ctx context.Context, id bson.ObjectID, eventKey string) error {
	c, err := m.coll(ctx)
	if err != nil {
		return err
	}
	_, err = c.UpdateOne(ctx, bson.M{"_id": id, "polar_plan_event_key": eventKey},
		bson.M{"$unset": bson.M{"polar_plan_effects_pending": ""}, "$set": bson.M{"updated_at": Millis(m.now())}})
	return err
}

// SnapshotFilter orders credit snapshots by occurrence, then event key.
func SnapshotFilter(id bson.ObjectID, s CreditSnapshot) bson.M {
	return bson.M{"_id": id, "$or": bson.A{
		bson.M{"polar_credit_snapshot.occurredAt": bson.M{"$exists": false}},
		bson.M{"polar_credit_snapshot.occurredAt": bson.M{"$lt": s.OccurredAt}},
		bson.M{"polar_credit_snapshot.occurredAt": s.OccurredAt, "polar_credit_snapshot.eventKey": bson.M{"$lte": s.EventKey}},
	}}
}

func (m mongoUsers) SaveCreditSnapshot(ctx context.Context, id bson.ObjectID, s CreditSnapshot) (*User, error) {
	c, err := m.coll(ctx)
	if err != nil {
		return nil, err
	}
	doc := bson.D{{Key: "occurredAt", Value: s.OccurredAt}, {Key: "eventKey", Value: s.EventKey}, {Key: "meters", Value: s.Meters}}
	update := bson.M{"$set": bson.D{{Key: "polar_credit_snapshot", Value: doc}, {Key: "updated_at", Value: Millis(m.now())}}}
	var u User
	opts := options.FindOneAndUpdate().SetReturnDocument(options.After).SetProjection(bson.M{"applied_credit_transaction_ids": 0})
	err = c.FindOneAndUpdate(ctx, SnapshotFilter(id, s), update, opts).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return m.FindByID(ctx, id, true)
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}
