package functions

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/domain"
	goalsint "dimacron/internal/goals"
	"dimacron/internal/platform"
)

const (
	communityGoalDomainWakeupChannel = "domain-events:wakeup:v1"
	communityGoalMongoCaller         = "goals-custom-admission"
	communityGoalMongoWakeupCaller   = "domain-event-wakeups"
)

func communityGoalOpenDatabase(ctx context.Context, env *platform.Env, caller string) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("MongoDB adapter is not configured")
	}
	database, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("MongoDB database is unavailable")
	}
	return database, nil
}

func communityGoalIngestCustomContribution(ctx context.Context, env *platform.Env, channelID, receiptIdentity, itemKey string, quantity int64, occurredAt time.Time) error {
	if ctx == nil {
		ctx = context.Background()
	}
	normalized, err := goalsint.NormalizeCustomGoalContribution(goalsint.CustomGoalContribution{
		ChannelID:       channelID,
		ReceiptIdentity: receiptIdentity,
		ItemKey:         itemKey,
		Quantity:        quantity,
		OccurredAt:      occurredAt,
	})
	if err != nil {
		return err
	}
	eventKey, err := goalsint.CustomGoalEventKey(normalized)
	if err != nil {
		return err
	}
	if err := goalsint.New(env).AssertCustomGoalReceiptCompatible(ctx, channelID, eventKey, itemKey, quantity); err != nil {
		return err
	}
	schemaVersion := normalized.SchemaVersion
	input := domain.JournalDomainEventInput{
		Source:        normalized.Source,
		SourceEventID: normalized.SourceEventID,
		Type:          normalized.Type,
		Topic:         domain.Topic(normalized.Topic),
		SchemaVersion: &schemaVersion,
		ChannelID:     normalized.ChannelID,
		Subject: &domain.Subject{
			Provider: normalized.Subject.Provider,
			Kind:     normalized.Subject.Kind,
			ID:       normalized.Subject.ID,
		},
		OccurredAt: &normalized.OccurredAt,
		Payload:    normalized.Payload,
		Metadata:   normalized.Metadata,
	}
	if err := domain.ValidateJournalContract(input, domain.ContractModeIngest); err != nil {
		return err
	}
	database, err := communityGoalOpenDatabase(ctx, env, communityGoalMongoCaller)
	if err != nil {
		return err
	}
	now := communityNow(env)
	retentionSeconds := int64(60)
	if value, ok := domain.DomainEventRetentionSeconds[domain.Topic(normalized.Topic)]; ok && value > 60 {
		retentionSeconds = value
	}
	expiresAt := now.Add(time.Duration(retentionSeconds) * time.Second)
	envelope := domain.Envelope{
		ID:            bson.NewObjectID(),
		EventKey:      eventKey,
		Source:        normalized.Source,
		SourceEventID: normalized.SourceEventID,
		Type:          normalized.Type,
		Topic:         domain.Topic(normalized.Topic),
		SchemaVersion: normalized.SchemaVersion,
		ChannelID:     normalized.ChannelID,
		Subject: &domain.Subject{
			Provider: normalized.Subject.Provider,
			Kind:     normalized.Subject.Kind,
			ID:       normalized.Subject.ID,
		},
		OccurredAt:  normalized.OccurredAt,
		JournaledAt: now,
		Payload:     normalized.Payload,
		Metadata:    normalized.Metadata,
		ExpiresAt:   expiresAt,
	}
	document := envelope.BSON()
	document["dispatchPending"] = true

	journaled := true
	collection := database.Collection(platform.DomainEventCollection, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journaled}))
	_, insertErr := collection.InsertOne(ctx, document)
	if insertErr != nil {
		if !mongo.IsDuplicateKeyError(insertErr) {
			return insertErr
		}
		var existing bson.M
		if findErr := database.Collection(platform.DomainEventCollection).FindOne(ctx, bson.M{"eventKey": eventKey}).Decode(&existing); findErr != nil {
			return findErr
		}
	}
	communityWakeup(ctx, env, communityGoalMongoWakeupCaller, communityGoalDomainWakeupChannel, "1")
	return nil
}
