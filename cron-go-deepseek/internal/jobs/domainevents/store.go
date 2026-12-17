package domainevents

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/platform"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// MongoStore adapts the domain event collections. Journaled writes use a
// collection handle configured with {w:1,j:true}; the baseline specifies that
// write concern only on delivery upsert, failed-attempt/policy writes and
// dispatch marker clearing.
type MongoStore struct {
	db                  *mongo.Database
	clock               Clock
	events              *mongo.Collection
	deliveries          *mongo.Collection
	journaledDeliveries *mongo.Collection
	journaledEvents     *mongo.Collection
	checkpoints         *mongo.Collection
}

func journaledWriteConcern() *writeconcern.WriteConcern {
	journal := true
	return &writeconcern.WriteConcern{W: 1, Journal: &journal}
}

// NewMongoStore builds the collection adapters without performing I/O.
func NewMongoStore(db *mongo.Database, clock Clock) *MongoStore {
	if db == nil {
		return nil
	}
	return &MongoStore{
		db:                  db,
		clock:               clockOf(clock),
		events:              db.Collection(platform.DomainEventCollection),
		journaledEvents:     db.Collection(platform.DomainEventCollection, options.Collection().SetWriteConcern(journaledWriteConcern())),
		deliveries:          db.Collection(platform.DomainEventDeliveryCollection),
		journaledDeliveries: db.Collection(platform.DomainEventDeliveryCollection, options.Collection().SetWriteConcern(journaledWriteConcern())),
		checkpoints:         db.Collection(platform.DomainEventCheckpointCollection),
	}
}

func (s *MongoStore) now() time.Time {
	return clockOf(s.clock).Now()
}

func (s *MongoStore) require() error {
	if s == nil || s.db == nil || s.events == nil || s.deliveries == nil || s.checkpoints == nil {
		return errors.New("domain events store is not configured")
	}
	return nil
}

// InitIndexes creates the exact delivery and checkpoint indexes. It is safe to
// call repeatedly and runs on both dispatcher and standalone consumer startup.
func (s *MongoStore) InitIndexes(ctx context.Context) error {
	if err := s.require(); err != nil {
		return err
	}
	return ensureDomainEventIndexes(ctx, s.deliveries.Indexes(), s.checkpoints.Indexes())
}

// InitDeliveryIndex preserves the Store interface name while ensuring the
// complete delivery set plus checkpoint index exists.
func (s *MongoStore) InitDeliveryIndex(ctx context.Context) error {
	return s.InitIndexes(ctx)
}

func (s *MongoStore) FindDispatchPending(ctx context.Context, limit int64) ([]domain.Envelope, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	cursor, err := s.events.Find(ctx, bson.M{"dispatchPending": true},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	var documents []bson.M
	if err := cursor.All(ctx, &documents); err != nil {
		return nil, err
	}
	events := make([]domain.Envelope, 0, len(documents))
	for _, document := range documents {
		event, err := domain.EnvelopeFromBSON(document)
		if err != nil {
			return nil, err
		}
		events = append(events, domain.EnsureEnvelopeMetadata(event))
	}
	return events, nil
}

func (s *MongoStore) FindMatchingEventIDs(ctx context.Context, definition ConsumerDefinition, eventIDs []bson.ObjectID) (map[bson.ObjectID]bool, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	filter := cloneFilter(definition.EventFilter)
	if len(definition.SchemaVersions) > 0 {
		filter["schemaVersion"] = bson.M{"$in": append([]int(nil), definition.SchemaVersions...)}
	}
	topics := make([]string, 0, len(definition.Topics))
	for _, topic := range definition.Topics {
		topics = append(topics, string(topic))
	}
	filter["topic"] = bson.M{"$in": topics}
	filter["_id"] = bson.M{"$in": eventIDs}
	cursor, err := s.events.Find(ctx, filter, options.Find().SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return nil, err
	}
	var documents []bson.M
	if err := cursor.All(ctx, &documents); err != nil {
		return nil, err
	}
	matching := make(map[bson.ObjectID]bool, len(documents))
	for _, document := range documents {
		id, ok := doc.Get(document, "_id").(bson.ObjectID)
		if ok {
			matching[id] = true
		}
	}
	return matching, nil
}

func cloneFilter(filter bson.M) bson.M {
	cloned := make(bson.M, len(filter)+4)
	for key, value := range filter {
		cloned[key] = value
	}
	return cloned
}

func (s *MongoStore) EnsureDelivery(ctx context.Context, consumer string, event domain.Envelope) (Delivery, error) {
	if err := s.require(); err != nil {
		return Delivery{}, err
	}
	now := s.now()
	update := bson.M{
		"$set": bson.M{
			"updatedAt": now,
		},
		"$setOnInsert": bson.M{
			"consumer":              consumer,
			"topic":                 string(event.Topic),
			"eventID":               event.ID,
			"eventKey":              event.EventKey,
			"status":                deliveryPending,
			"attempts":              int64(0),
			"nextAttemptAt":         nil,
			"lockedUntil":           nil,
			"leaseToken":            nil,
			"lastError":             "",
			"lastErrorCode":         "",
			"lastPrerequisiteKind":  "",
			"lastAttemptDurationMs": nil,
			"lastDeadLetterError":   "",
			"firstAttemptAt":        nil,
			"completedAt":           nil,
			"skipReason":            "",
			"deadLetteredAt":        nil,
			"replayCount":           int64(0),
			"lastReplayedAt":        nil,
			"expiresAt":             event.ExpiresAt,
			"createdAt":             now,
		},
	}
	filter := bson.M{"consumer": consumer, "eventKey": event.EventKey}
	result := s.journaledDeliveries.FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After))
	var document bson.M
	if err := result.Decode(&document); err != nil {
		if !mongo.IsDuplicateKeyError(err) {
			return Delivery{}, err
		}
		existing := s.deliveries.FindOne(ctx, filter)
		document = nil
		if decodeErr := existing.Decode(&document); decodeErr != nil {
			if errors.Is(decodeErr, mongo.ErrNoDocuments) {
				return Delivery{}, err
			}
			return Delivery{}, decodeErr
		}
	}
	return deliveryFromBSON(document)
}

func (s *MongoStore) ClearDispatchPending(ctx context.Context, eventIDs []bson.ObjectID) error {
	if err := s.require(); err != nil {
		return err
	}
	_, err := s.journaledEvents.UpdateMany(ctx,
		bson.M{"_id": bson.M{"$in": eventIDs}, "dispatchPending": true},
		bson.M{"$set": bson.M{"dispatchPending": false}})
	return err
}

func (s *MongoStore) FindReadyDeliveries(ctx context.Context, consumer string, topics []domain.Topic, now time.Time, limit int64) ([]Delivery, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	topicStrings := make([]string, 0, len(topics))
	for _, topic := range topics {
		topicStrings = append(topicStrings, string(topic))
	}
	filter := bson.M{
		"consumer": consumer,
		"topic":    bson.M{"$in": topicStrings},
		"$or": bson.A{
			bson.M{"status": deliveryPending},
			bson.M{"status": deliveryRetry, "nextAttemptAt": bson.M{"$lte": now}},
			bson.M{
				"status": deliveryProcessing,
				"$or": bson.A{
					bson.M{"lockedUntil": nil},
					bson.M{"lockedUntil": bson.M{"$lte": now}},
				},
			},
		},
	}
	cursor, err := s.deliveries.Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "updatedAt", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	var documents []bson.M
	if err := cursor.All(ctx, &documents); err != nil {
		return nil, err
	}
	deliveries := make([]Delivery, 0, len(documents))
	for _, document := range documents {
		delivery, err := deliveryFromBSON(document)
		if err != nil {
			return nil, err
		}
		deliveries = append(deliveries, delivery)
	}
	return deliveries, nil
}

func (s *MongoStore) FindEventByID(ctx context.Context, id bson.ObjectID) (*domain.Envelope, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	var document bson.M
	err := s.events.FindOne(ctx, bson.M{"_id": id}).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	envelope, err := domain.EnvelopeFromBSON(document)
	if err != nil {
		return nil, err
	}
	ensured := domain.EnsureEnvelopeMetadata(envelope)
	return &ensured, nil
}

func (s *MongoStore) MarkJournalMissing(ctx context.Context, delivery Delivery, now time.Time) (int64, error) {
	if err := s.require(); err != nil {
		return 0, err
	}
	result, err := s.deliveries.UpdateOne(ctx,
		bson.M{"_id": delivery.ID, "status": delivery.Status, "leaseToken": nullableString(delivery.LeaseToken)},
		bson.M{"$set": bson.M{
			"status":                deliveryDead,
			"completedAt":           now,
			"deadLetteredAt":        now,
			"nextAttemptAt":         nil,
			"lockedUntil":           nil,
			"leaseToken":            nil,
			"lastError":             journalMissingMessage,
			"lastErrorCode":         "journal_missing",
			"lastPrerequisiteKind":  "",
			"lastAttemptDurationMs": nil,
			"lastDeadLetterError":   journalMissingMessage,
			"updatedAt":             now,
		}})
	if err != nil {
		return 0, err
	}
	return result.ModifiedCount, nil
}

func (s *MongoStore) RetireExhausted(ctx context.Context, delivery Delivery, now time.Time, maxAttempts int64) (int64, error) {
	if err := s.require(); err != nil {
		return 0, err
	}
	filter := bson.M{
		"_id":      delivery.ID,
		"status":   bson.M{"$in": bson.A{deliveryPending, deliveryProcessing, deliveryRetry}},
		"attempts": bson.M{"$gte": maxAttempts},
		"$and": bson.A{
			bson.M{"$or": bson.A{bson.M{"lockedUntil": nil}, bson.M{"lockedUntil": bson.M{"$lte": now}}}},
			bson.M{"$or": bson.A{bson.M{"nextAttemptAt": nil}, bson.M{"nextAttemptAt": bson.M{"$lte": now}}}},
		},
	}
	result, err := s.deliveries.UpdateOne(ctx, filter, bson.M{"$set": bson.M{
		"status":                deliveryDead,
		"deadLetteredAt":        now,
		"completedAt":           now,
		"lockedUntil":           nil,
		"leaseToken":            nil,
		"nextAttemptAt":         nil,
		"lastError":             retryExhaustedMessage,
		"lastErrorCode":         "interrupted",
		"lastPrerequisiteKind":  "",
		"lastAttemptDurationMs": nil,
		"lastDeadLetterError":   retryExhaustedMessage,
		"updatedAt":             now,
	}})
	if err != nil {
		return 0, err
	}
	return result.ModifiedCount, nil
}

func (s *MongoStore) ClaimDelivery(ctx context.Context, delivery Delivery, now time.Time, leaseToken string, leaseMs time.Duration, maxAttempts int64) (*Delivery, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	firstAttemptAt := now
	if delivery.FirstAttemptAt != nil {
		firstAttemptAt = *delivery.FirstAttemptAt
	}
	filter := bson.M{
		"_id":      delivery.ID,
		"status":   bson.M{"$in": bson.A{deliveryPending, deliveryProcessing, deliveryRetry}},
		"attempts": bson.M{"$lt": maxAttempts},
		"$and": bson.A{
			bson.M{"$or": bson.A{bson.M{"lockedUntil": nil}, bson.M{"lockedUntil": bson.M{"$lte": now}}}},
			bson.M{"$or": bson.A{bson.M{"nextAttemptAt": nil}, bson.M{"nextAttemptAt": bson.M{"$lte": now}}}},
		},
	}
	update := bson.M{
		"$set": bson.M{
			"status":         deliveryProcessing,
			"lockedUntil":    now.Add(leaseMs),
			"leaseToken":     leaseToken,
			"nextAttemptAt":  nil,
			"firstAttemptAt": firstAttemptAt,
			"updatedAt":      now,
		},
		"$inc": bson.M{"attempts": int64(1)},
	}
	result := s.deliveries.FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After))
	var document bson.M
	if err := result.Decode(&document); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, nil
		}
		return nil, err
	}
	claimed, err := deliveryFromBSON(document)
	if err != nil {
		return nil, err
	}
	return &claimed, nil
}

func (s *MongoStore) RenewDeliveryLease(ctx context.Context, id bson.ObjectID, leaseToken string, renewalStartedAt, newLockedUntil time.Time) (int64, error) {
	if err := s.require(); err != nil {
		return 0, err
	}
	result, err := s.deliveries.UpdateOne(ctx,
		bson.M{
			"_id":         id,
			"status":      deliveryProcessing,
			"leaseToken":  leaseToken,
			"lockedUntil": bson.M{"$gt": renewalStartedAt},
		},
		bson.M{"$set": bson.M{"lockedUntil": newLockedUntil, "updatedAt": renewalStartedAt}})
	if err != nil {
		return 0, err
	}
	return result.ModifiedCount, nil
}

func (s *MongoStore) CompleteDelivery(ctx context.Context, id bson.ObjectID, leaseToken string, now time.Time, durationMs *int64) (int64, error) {
	if err := s.require(); err != nil {
		return 0, err
	}
	result, err := s.deliveries.UpdateOne(ctx,
		bson.M{
			"_id":         id,
			"status":      deliveryProcessing,
			"leaseToken":  leaseToken,
			"lockedUntil": bson.M{"$gt": now},
		},
		bson.M{"$set": bson.M{
			"status":                deliverySucceeded,
			"completedAt":           now,
			"lockedUntil":           nil,
			"leaseToken":            nil,
			"nextAttemptAt":         nil,
			"lastError":             "",
			"lastErrorCode":         "",
			"lastPrerequisiteKind":  "",
			"lastAttemptDurationMs": nullableInt(durationMs),
			"lastDeadLetterError":   "",
			"updatedAt":             now,
		}})
	if err != nil {
		return 0, err
	}
	return result.ModifiedCount, nil
}

func (s *MongoStore) FailDelivery(ctx context.Context, id bson.ObjectID, leaseToken string, now time.Time, update FailureWrite) (int64, error) {
	if err := s.require(); err != nil {
		return 0, err
	}
	set := bson.M{
		"status":                update.Status,
		"nextAttemptAt":         nullableTime(update.NextAttemptAt),
		"lockedUntil":           nil,
		"leaseToken":            nil,
		"lastError":             update.LastError,
		"skipReason":            update.SkipReason,
		"lastErrorCode":         update.LastErrorCode,
		"lastPrerequisiteKind":  update.LastPrerequisiteKind,
		"lastAttemptDurationMs": nullableInt(update.LastAttemptDurationMs),
		"lastDeadLetterError":   update.LastDeadLetterError,
		"completedAt":           nullableTime(update.CompletedAt),
		"deadLetteredAt":        nullableTime(update.DeadLetteredAt),
		"updatedAt":             now,
	}
	write := bson.M{"$set": set}
	if update.RefundAttempt {
		write["$inc"] = bson.M{"attempts": int64(-1)}
	}
	result, err := s.journaledDeliveries.UpdateOne(ctx,
		bson.M{
			"_id":         id,
			"status":      deliveryProcessing,
			"leaseToken":  leaseToken,
			"lockedUntil": bson.M{"$gt": now},
		}, write)
	if err != nil {
		return 0, err
	}
	return result.ModifiedCount, nil
}

func (s *MongoStore) FinishPolicyDelivery(ctx context.Context, delivery Delivery, claimed bool, leaseToken string, now time.Time, decision domain.PolicyDecision, durationMs *int64) (int64, error) {
	if err := s.require(); err != nil {
		return 0, err
	}
	var filter bson.M
	if claimed {
		filter = bson.M{
			"_id":         delivery.ID,
			"status":      deliveryProcessing,
			"leaseToken":  leaseToken,
			"lockedUntil": bson.M{"$gt": now},
		}
	} else {
		filter = bson.M{
			"_id":    delivery.ID,
			"status": bson.M{"$in": bson.A{deliveryPending, deliveryProcessing, deliveryRetry}},
			"$and": bson.A{
				bson.M{"$or": bson.A{bson.M{"lockedUntil": nil}, bson.M{"lockedUntil": bson.M{"$lte": now}}}},
				bson.M{"$or": bson.A{bson.M{"nextAttemptAt": nil}, bson.M{"nextAttemptAt": bson.M{"$lte": now}}}},
			},
		}
	}
	skipReason := ""
	if decision.Status == deliverySkipped {
		skipReason = decision.Reason
	}
	lastError := ""
	lastErrorCode := ""
	if decision.Status == deliveryDead {
		lastError = decision.Reason
		lastErrorCode = "policy_rejected"
	}
	lastDeadLetterError := delivery.LastDeadLetterError
	if decision.Status == deliveryDead {
		lastDeadLetterError = decision.Reason
	}
	var deadLetteredAt any = nil
	if decision.Status == deliveryDead {
		deadLetteredAt = now
	}
	write := bson.M{"$set": bson.M{
		"status":                decision.Status,
		"completedAt":           now,
		"skipReason":            skipReason,
		"lastError":             lastError,
		"lastErrorCode":         lastErrorCode,
		"lastPrerequisiteKind":  "",
		"lastAttemptDurationMs": nullableInt(durationMs),
		"lastDeadLetterError":   lastDeadLetterError,
		"deadLetteredAt":        deadLetteredAt,
		"lockedUntil":           nil,
		"leaseToken":            nil,
		"nextAttemptAt":         nil,
		"updatedAt":             now,
	}}
	if claimed {
		write["$inc"] = bson.M{"attempts": int64(-1)}
	}
	result, err := s.journaledDeliveries.UpdateOne(ctx, filter, write)
	if err != nil {
		return 0, err
	}
	return result.ModifiedCount, nil
}

func (s *MongoStore) AdvanceCheckpoint(ctx context.Context, consumer string, topic domain.Topic, eventID bson.ObjectID) error {
	if err := s.require(); err != nil {
		return err
	}
	now := s.now()
	_, err := s.checkpoints.UpdateOne(ctx,
		bson.M{"consumer": consumer, "topic": string(topic)},
		bson.M{
			"$max":         bson.M{"lastEventID": eventID},
			"$setOnInsert": bson.M{"consumer": consumer, "topic": string(topic), "createdAt": now},
			"$set":         bson.M{"updatedAt": now},
		},
		options.UpdateOne().SetUpsert(true))
	return err
}

func (s *MongoStore) FindCheckpoint(ctx context.Context, consumer string, topic domain.Topic) (*bson.ObjectID, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	var document bson.M
	err := s.checkpoints.FindOne(ctx, bson.M{"consumer": consumer, "topic": string(topic)}).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	raw := doc.Get(document, "lastEventID")
	var id bson.ObjectID
	switch typed := raw.(type) {
	case bson.ObjectID:
		id = typed
	case string:
		parsed, err := bson.ObjectIDFromHex(typed)
		if err != nil {
			return nil, err
		}
		id = parsed
	default:
		return nil, nil
	}
	return &id, nil
}

func (s *MongoStore) FindEventsAfterCheckpoint(ctx context.Context, definition ConsumerDefinition, topic domain.Topic, lastEventID bson.ObjectID, limit int64) ([]domain.Envelope, error) {
	if err := s.require(); err != nil {
		return nil, err
	}
	filter := cloneFilter(definition.EventFilter)
	if len(definition.SchemaVersions) > 0 {
		filter["schemaVersion"] = bson.M{"$in": append([]int(nil), definition.SchemaVersions...)}
	}
	filter["topic"] = string(topic)
	filter["_id"] = bson.M{"$gt": lastEventID}
	cursor, err := s.events.Find(ctx, filter,
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(limit))
	if err != nil {
		return nil, err
	}
	var documents []bson.M
	if err := cursor.All(ctx, &documents); err != nil {
		return nil, err
	}
	events := make([]domain.Envelope, 0, len(documents))
	for _, document := range documents {
		event, err := domain.EnvelopeFromBSON(document)
		if err != nil {
			return nil, err
		}
		events = append(events, domain.EnsureEnvelopeMetadata(event))
	}
	return events, nil
}

func deliveryFromBSON(raw any) (Delivery, error) {
	document := doc.Map(raw)
	if document == nil {
		return Delivery{}, errors.New("domain event delivery document must be a map")
	}
	delivery := Delivery{
		Consumer:              doc.String(document, "consumer"),
		Topic:                 doc.String(document, "topic"),
		EventKey:              doc.String(document, "eventKey"),
		Status:                doc.String(document, "status"),
		Attempts:              doc.Int(document, "attempts"),
		LastError:             doc.String(document, "lastError"),
		LastErrorCode:         doc.String(document, "lastErrorCode"),
		LastPrerequisiteKind:  doc.String(document, "lastPrerequisiteKind"),
		LastDeadLetterError:   doc.String(document, "lastDeadLetterError"),
		SkipReason:            doc.String(document, "skipReason"),
		ReplayCount:           doc.Int(document, "replayCount"),
		NextAttemptAt:         optionalTimeField(document, "nextAttemptAt"),
		LockedUntil:           optionalTimeField(document, "lockedUntil"),
		LeaseToken:            optionalStringField(document, "leaseToken"),
		LastAttemptDurationMs: optionalIntField(document, "lastAttemptDurationMs"),
		FirstAttemptAt:        optionalTimeField(document, "firstAttemptAt"),
		CompletedAt:           optionalTimeField(document, "completedAt"),
		DeadLetteredAt:        optionalTimeField(document, "deadLetteredAt"),
		LastReplayedAt:        optionalTimeField(document, "lastReplayedAt"),
		ExpiresAt:             doc.Time(document, "expiresAt"),
		CreatedAt:             doc.Time(document, "createdAt"),
		UpdatedAt:             doc.Time(document, "updatedAt"),
	}
	if id, ok := document["_id"].(bson.ObjectID); ok {
		delivery.ID = id
	} else if text := doc.String(document, "_id"); text != "" {
		id, err := bson.ObjectIDFromHex(text)
		if err != nil {
			return Delivery{}, err
		}
		delivery.ID = id
	}
	if eventID, ok := doc.Get(document, "eventID").(bson.ObjectID); ok {
		delivery.EventID = eventID
	} else if text := doc.String(document, "eventID"); text != "" {
		id, err := bson.ObjectIDFromHex(text)
		if err != nil {
			return Delivery{}, err
		}
		delivery.EventID = id
	}
	return delivery, nil
}

func optionalTimeField(document bson.M, key string) *time.Time {
	raw, exists := document[key]
	if !exists || raw == nil {
		return nil
	}
	value := doc.Time(raw)
	if value.IsZero() {
		return nil
	}
	return &value
}

func optionalStringField(document bson.M, key string) *string {
	raw, exists := document[key]
	if !exists || raw == nil {
		return nil
	}
	if text, ok := raw.(string); ok {
		return &text
	}
	return nil
}

func optionalIntField(document bson.M, key string) *int64 {
	raw, exists := document[key]
	if !exists || raw == nil {
		return nil
	}
	number := doc.Int(raw)
	return &number
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableInt(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}
