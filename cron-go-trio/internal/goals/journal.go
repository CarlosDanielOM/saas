package goals

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var (
	ErrInvalidContribution = errors.New("invalid custom goal contribution")
	channelID              = regexp.MustCompile("^[0-9]{1,30}$")
)

type Contribution struct {
	Channel, Identity, Item string
	Quantity                int64
	OccurredAt              time.Time
}

// Journal is local to the command registry. Construction performs no I/O.
type Journal struct {
	env           *core.Env
	mu            sync.Mutex
	ready         bool
	busy, pending bool
	retryAt       time.Time
}

func NewJournal(env *core.Env) *Journal { return &Journal{env: env} }

// The dispatcher also creates these indexes. A producer can be the first
// process to start on an empty database, before the dispatcher is ready.
func (j *Journal) ensure(ctx context.Context, db *mongo.Database) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.ready {
		return nil
	}
	_, err := db.Collection("domain_events").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "eventKey", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "source", Value: 1}, {Key: "sourceEventId", Value: 1}, {Key: "type", Value: 1}}, Options: options.Index().SetUnique(true)},
	})
	j.ready = err == nil
	return err
}

func (j *Journal) Add(ctx context.Context, c Contribution) error {
	if !channelID.MatchString(c.Channel) || c.Identity == "" || doc.RuneCount(c.Identity) > 1000 || !itemKey.MatchString(c.Item) || c.Quantity < 1 || c.Quantity > 1e9 || c.OccurredAt.IsZero() {
		return ErrInvalidContribution
	}
	db, err := j.env.Mongo.Database(ctx, "goals-custom-admission")
	if err != nil {
		return err
	}
	if err = j.ensure(ctx, db); err != nil {
		return err
	}
	return j.append(ctx, open(db, j.env), c)
}

func (j *Journal) append(ctx context.Context, s *store, c Contribution) error {
	id := pairID(c.Channel, c.Identity)
	key := "goals-custom:" + id + ":goal.item.added"
	var receipt bson.M
	err := s.receipts.FindOne(ctx, bson.M{"_id": pairID(c.Channel, key)}).Decode(&receipt)
	if err == nil {
		if receipt["fingerprint"] != pairID(c.Item, c.Quantity) {
			return ErrConflict
		}
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	now := doc.JSTime(j.env.Clock.Now())
	e := domain.Event{ID: bson.NewObjectID(), Source: "goals-custom", SourceEventID: id, EventKey: key, Type: "goal.item.added", Topic: "domain", SchemaVersion: 1,
		ChannelID: c.Channel, Subject: bson.M{"provider": "goals-custom", "kind": "streaming-account", "id": c.Channel},
		OccurredAt: doc.JSTime(c.OccurredAt), JournaledAt: now, ExpiresAt: now.Add(90 * 24 * time.Hour),
		Payload: bson.M{"itemKey": c.Item, "quantity": number(c.Quantity)}, Metadata: bson.M{}}
	if domain.Validate(e) != nil {
		return ErrInvalidContribution
	}
	row := struct {
		Event   domain.Event `bson:",inline"`
		Pending bool         `bson:"dispatchPending"`
	}{e, true}
	_, err = s.events.InsertOne(ctx, row)
	if mongo.IsDuplicateKeyError(err) {
		var previous domain.Event
		lookup := s.events.FindOne(ctx, bson.M{"eventKey": key}).Decode(&previous)
		if errors.Is(lookup, mongo.ErrNoDocuments) {
			return err
		}
		if lookup != nil {
			return lookup
		}
		e = previous
	} else if err != nil {
		return err
	}
	j.wake()
	qty, invalid := integer(e.Payload["quantity"], 1, 1e9)
	if e.ChannelID != c.Channel || e.Payload["itemKey"] != c.Item || invalid != nil || qty != c.Quantity {
		return ErrConflict
	}
	return nil
}

// Coalesce wakeups while a publish is outstanding. Durable polling handles
// lost hints, including a Redis outage or an early process exit.
func (j *Journal) wake() {
	if j.env.Redis == nil || strings.EqualFold(j.env.Vars.Get("DOMAIN_EVENTS_WAKEUPS_ENABLED"), "false") {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.env.Clock.Now().Before(j.retryAt) {
		return
	}
	if j.busy {
		j.pending = true
		return
	}
	j.busy = true
	go func() {
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			client, err := j.env.Redis.Client(ctx, "goals-custom-wakeup")
			if err == nil {
				err = client.Publish(ctx, "domain-events:wakeup:v1", "1").Err()
			}
			cancel()
			j.mu.Lock()
			if err != nil {
				j.retryAt = j.env.Clock.Now().Add(time.Second)
			}
			again := j.pending && err == nil
			j.busy, j.pending = again, false
			j.mu.Unlock()
			if !again {
				return
			}
		}
	}()
}
