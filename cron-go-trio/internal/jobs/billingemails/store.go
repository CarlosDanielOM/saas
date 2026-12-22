package billingemails

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Collection holds one row per billing email, so each is sent once. Rows keep
// no address and no text. The row with key "state" is the worker's memory.
const Collection = "billing_emails"

const (
	pending = "pending"
	sent    = "sent"
	skipped = "skipped"
	failed  = "failed"

	stateKey  = "state"
	noAccount = "no account"
	rowTTL    = 400 * 24 * time.Hour
	lease     = 5 * time.Minute
	// Webhooks can reach the journal a little out of order.
	overlap = 15 * time.Minute
)

type row struct {
	ID             bson.ObjectID `bson:"_id,omitempty"`
	Key            string        `bson:"key"` // also the Resend idempotency key
	Kind           string        `bson:"kind"`
	OrderID        string        `bson:"orderId,omitempty"`
	SubscriptionID string        `bson:"subscriptionId,omitempty"`
	UserID         string        `bson:"userId,omitempty"`
	PeriodEnd      time.Time     `bson:"periodEnd,omitempty"`
	OccurredAt     time.Time     `bson:"occurredAt"`
	Status         string        `bson:"status"`
	Attempts       int           `bson:"attempts"`
	NextAttemptAt  time.Time     `bson:"nextAttemptAt"`
	InvoiceAsked   bool          `bson:"invoiceAsked,omitempty"`
	InvoiceSince   time.Time     `bson:"invoiceSince,omitempty"` // first look for the PDF
	TriedAt        time.Time     `bson:"triedAt,omitempty"`      // first request to Resend
	Test           *testCopy     `bson:"test,omitempty"`
	CreatedAt      time.Time     `bson:"createdAt"`
	ExpiresAt      time.Time     `bson:"expiresAt"`
}

// testCopy is a welcome email the owner sends from the admin site. It is the
// only place a row holds an address, and it goes when the row settles.
type testCopy struct {
	To       string `bson:"to"`
	Language string `bson:"language"`
	Theme    string `bson:"theme"`
}

type memory struct {
	ScannedAt   time.Time `bson:"scannedAt"`
	RemindersAt time.Time `bson:"remindersAt"`
	// Since when each of Polar's own email switches has been seen off.
	Off map[string]time.Time `bson:"off"`
}

type event struct {
	Type       string    `bson:"type"`
	OwnerID    string    `bson:"ownerUserId"`
	OccurredAt time.Time `bson:"occurredAt"`
	Payload    struct {
		OrderID string `bson:"orderId"`
		Data    struct {
			ID                 string `bson:"id"`
			CurrentPeriodStart string `bson:"currentPeriodStart"`
		} `bson:"providerData"`
	} `bson:"payload"`
}

type gift struct {
	Credits       int       `bson:"credits"`
	BuyerLogin    string    `bson:"buyerLogin"`
	RecipientName string    `bson:"recipientName"`
	DeliveredAt   time.Time `bson:"deliveredAt"`
}

type store interface {
	memory(context.Context) (memory, error)
	remember(context.Context, memory) error
	events(context.Context, time.Time) ([]event, error)
	add(context.Context, row) error
	claim(ctx context.Context, now time.Time, welcome bool) (*row, error)
	retry(context.Context, *row, time.Time, string) error
	finish(context.Context, *row, string, string, time.Time) error
	gift(ctx context.Context, field, id string) (*gift, error)
	health(context.Context) (map[string]any, error)
}

type mongoStore struct{ db *mongo.Database }

func (s mongoStore) rows() *mongo.Collection { return s.db.Collection(Collection) }

func (s mongoStore) memory(ctx context.Context) (memory, error) {
	var m memory
	err := s.rows().FindOne(ctx, bson.M{"key": stateKey}).Decode(&m)
	if errors.Is(err, mongo.ErrNoDocuments) {
		err = nil
	}
	return m, err
}

func (s mongoStore) remember(ctx context.Context, m memory) error {
	_, err := s.rows().UpdateOne(ctx, bson.M{"key": stateKey}, bson.M{"$set": m}, options.UpdateOne().SetUpsert(true))
	return err
}

// events reads the signed Polar webhooks journaled since a moment, in the
// {topic, source, _id} index.
func (s mongoStore) events(ctx context.Context, since time.Time) ([]event, error) {
	cur, err := s.db.Collection("domain_events").Find(ctx, bson.M{
		"topic": "domain", "source": "polar-webhook",
		"_id":  bson.M{"$gte": bson.NewObjectIDFromTimestamp(since)},
		"type": bson.M{"$in": bson.A{orderPaid, pastDue}},
	}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetProjection(bson.M{
		"type": 1, "ownerUserId": 1, "occurredAt": 1, "payload.orderId": 1,
		"payload.providerData.id": 1, "payload.providerData.currentPeriodStart": 1,
	}))
	if err != nil {
		return nil, err
	}
	var out []event
	return out, cur.All(ctx, &out)
}

func (s mongoStore) add(ctx context.Context, r row) error {
	_, err := s.rows().UpdateOne(ctx, bson.M{"key": r.Key}, bson.M{"$setOnInsert": r}, options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		return nil
	}
	return err
}

func (s mongoStore) claim(ctx context.Context, now time.Time, welcome bool) (*row, error) {
	var r row
	kind := bson.M{"$ne": kindWelcome}
	if welcome {
		kind = bson.M{"$eq": kindWelcome}
	}
	err := s.rows().FindOneAndUpdate(ctx,
		bson.M{"status": pending, "nextAttemptAt": bson.M{"$lte": now}, "kind": kind},
		bson.M{"$set": bson.M{"nextAttemptAt": now.Add(lease)}, "$inc": bson.M{"attempts": 1}},
		options.FindOneAndUpdate().SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).SetReturnDocument(options.After),
	).Decode(&r)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &r, err
}

// mine matches this claim only: a stalled worker cannot settle a later one.
func mine(r *row) bson.M { return bson.M{"_id": r.ID, "status": pending, "attempts": r.Attempts} }

func (s mongoStore) retry(ctx context.Context, r *row, at time.Time, reason string) error {
	set := bson.M{"nextAttemptAt": at, "reason": reason, "invoiceAsked": r.InvoiceAsked}
	if !r.InvoiceSince.IsZero() {
		set["invoiceSince"] = r.InvoiceSince
	}
	if !r.TriedAt.IsZero() {
		set["triedAt"] = r.TriedAt
	}
	_, err := s.rows().UpdateOne(ctx, mine(r), bson.M{"$set": set})
	return err
}

func (s mongoStore) finish(ctx context.Context, r *row, status, reason string, now time.Time) error {
	unset := bson.M{"nextAttemptAt": "", "test": ""}
	if reason == noAccount {
		unset["userId"] = "" // keep no trace of a deleted account
	}
	_, err := s.rows().UpdateOne(ctx, mine(r), bson.M{"$set": bson.M{"status": status, "reason": reason, "doneAt": now}, "$unset": unset})
	return err
}

func (s mongoStore) gift(ctx context.Context, field, id string) (*gift, error) {
	var g gift
	err := s.db.Collection("creditgifts").FindOne(ctx, bson.M{field: id}).Decode(&g)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &g, err
}

func (s mongoStore) health(ctx context.Context) (map[string]any, error) {
	waiting, err := s.rows().CountDocuments(ctx, bson.M{"status": pending})
	return map[string]any{"pending": waiting}, err
}
