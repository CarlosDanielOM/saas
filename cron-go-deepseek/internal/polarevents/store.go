package polarevents

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

const (
	usersCollection              = "users"
	creditTransactionsCollection = "credittransactions"
	referralCodesCollection      = "referralcodes"
	planProjectionCaller         = "PolarPlanProjection"
	creditsProjectionCaller      = "PolarCreditsProjection"
	billingEventsCaller          = "PolarBillingEvents"
)

type planStore interface {
	FindOwnerIDByCustomerID(ctx context.Context, customerID string) (string, bool, error)
	FindOwnerLinkByID(ctx context.Context, ownerID string) (*domain.PolarOwner, bool, error)
	FindOwnerIDByLegacyTwitch(ctx context.Context, legacyChannelID, subjectID string) (string, bool, error)
	FindOwnerByID(ctx context.Context, ownerID string) (*domain.PolarOwner, bool, error)
	ProjectPlan(ctx context.Context, input domain.PolarPlanWrite) (*domain.PolarOwner, bool, error)
	FindOwnerFallback(ctx context.Context, ownerID string) (*domain.PolarOwner, bool, error)
	ClearPlanEffectsPending(ctx context.Context, ownerID, eventKey string) error
	SaveCreditSnapshot(ctx context.Context, ownerID string, occurredAt time.Time, eventKey string, meters []any) (*domain.PolarOwner, bool, error)
}

type mongoPlanStore struct {
	env *platform.Env
}

func newMongoPlanStore(env *platform.Env) *mongoPlanStore {
	return &mongoPlanStore{env: env}
}

func (s *mongoPlanStore) database(ctx context.Context, caller string) (*mongo.Database, error) {
	if s == nil || s.env == nil || s.env.Mongo == nil {
		return nil, errors.New("Polar Mongo client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.env.Mongo.Database(ctx, caller)
}

func ownerFromDocument(raw bson.M, includeSnapshot bool) *domain.PolarOwner {
	if raw == nil {
		return nil
	}
	owner := &domain.PolarOwner{
		ID:                         mongoIDString(doc.Get(raw, "_id")),
		PolarCustomerID:            doc.String(raw, "polar_sh_customer_id"),
		PlanTier:                   doc.String(raw, "plan_tier"),
		PlanTierUntil:              optionalTime(raw, "plan_tier_until"),
		PlanEventAt:                optionalTime(raw, "polar_plan_event_at"),
		PlanEventKey:               doc.String(raw, "polar_plan_event_key"),
		PlanEntitlementFingerprint: doc.String(raw, "polar_plan_entitlement_fingerprint"),
	}
	if pending, ok := doc.Get(raw, "polar_plan_effects_pending").(bool); ok && pending {
		owner.PlanEffectsPending = true
	}
	accounts := doc.Array(raw, "accounts")
	owner.Accounts = make([]domain.PolarAccount, 0, len(accounts))
	for _, item := range accounts {
		accountDoc := doc.Map(item)
		if accountDoc == nil {
			owner.Accounts = append(owner.Accounts, domain.PolarAccount{})
			continue
		}
		owner.Accounts = append(owner.Accounts, domain.PolarAccount{
			Type: doc.String(accountDoc, "type"),
			ID:   doc.String(accountDoc, "id"),
		})
	}
	if includeSnapshot {
		if rawSnapshot, exists := lookupPresent(raw, "polar_credit_snapshot"); exists && rawSnapshot != nil {
			if snapshotDoc := doc.Map(rawSnapshot); snapshotDoc != nil {
				metersRaw := doc.Array(snapshotDoc, "meters")
				var meters []any
				if metersRaw != nil {
					meters = make([]any, len(metersRaw))
					for index, value := range metersRaw {
						meters[index] = value
					}
				}
				owner.CreditSnapshot = &domain.PolarCreditSnapshot{
					OccurredAt: doc.Time(snapshotDoc, "occurredAt"),
					EventKey:   doc.String(snapshotDoc, "eventKey"),
					Meters:     meters,
				}
			}
		}
	}
	return owner
}

func planProjectionFilter(ownerID bson.ObjectID, pinnedCustomerID string, observedAt time.Time, eventKey string) bson.M {
	var pinned any
	if pinnedCustomerID != "" {
		pinned = pinnedCustomerID
	}
	return bson.M{
		"_id":                  ownerID,
		"polar_sh_customer_id": pinned,
		"$or": bson.A{
			bson.M{"polar_plan_event_at": bson.M{"$exists": false}},
			bson.M{"polar_plan_event_at": bson.M{"$lt": observedAt}},
			bson.M{
				"polar_plan_event_at":  observedAt,
				"polar_plan_event_key": bson.M{"$lte": eventKey},
			},
		},
	}
}

func planProjectionSet(input domain.PolarPlanWrite) bson.M {
	set := bson.M{
		"plan_tier":                          input.PlanTier,
		"plan_tier_until":                    nullableTime(input.PlanUntil),
		"polar_plan_event_at":                input.ObservedAt,
		"polar_plan_event_key":               input.EventKey,
		"polar_plan_entitlement_fingerprint": input.Fingerprint,
	}
	if input.NeedsEffects {
		set["polar_plan_effects_pending"] = true
	}
	return set
}

func creditSnapshotFilter(ownerID bson.ObjectID, occurredAt time.Time, eventKey string) bson.M {
	return bson.M{
		"_id": ownerID,
		"$or": bson.A{
			bson.M{"polar_credit_snapshot.occurredAt": bson.M{"$exists": false}},
			bson.M{"polar_credit_snapshot.occurredAt": bson.M{"$lt": occurredAt}},
			bson.M{
				"polar_credit_snapshot.occurredAt": occurredAt,
				"polar_credit_snapshot.eventKey":   bson.M{"$lte": eventKey},
			},
		},
	}
}

func creditSnapshotDocument(occurredAt time.Time, eventKey string, meters []any) bson.M {
	array := make(bson.A, len(meters))
	for index, value := range meters {
		array[index] = value
	}
	return bson.M{
		"occurredAt": occurredAt,
		"eventKey":   eventKey,
		"meters":     array,
	}
}

func (s *mongoPlanStore) FindOwnerIDByCustomerID(ctx context.Context, customerID string) (string, bool, error) {
	db, err := s.database(ctx, billingEventsCaller)
	if err != nil {
		return "", false, err
	}
	var raw bson.M
	err = db.Collection(usersCollection).FindOne(ctx, bson.M{"polar_sh_customer_id": customerID},
		options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return mongoIDString(doc.Get(raw, "_id")), true, nil
}

func (s *mongoPlanStore) FindOwnerLinkByID(ctx context.Context, ownerID string) (*domain.PolarOwner, bool, error) {
	objectID, err := bson.ObjectIDFromHex(ownerID)
	if err != nil {
		return nil, false, err
	}
	db, err := s.database(ctx, billingEventsCaller)
	if err != nil {
		return nil, false, err
	}
	var raw bson.M
	err = db.Collection(usersCollection).FindOne(ctx, bson.M{"_id": objectID},
		options.FindOne().SetProjection(bson.M{"_id": 1, "polar_sh_customer_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &domain.PolarOwner{
		ID:              mongoIDString(doc.Get(raw, "_id")),
		PolarCustomerID: doc.String(raw, "polar_sh_customer_id"),
	}, true, nil
}

func (s *mongoPlanStore) FindOwnerIDByLegacyTwitch(ctx context.Context, legacyChannelID, subjectID string) (string, bool, error) {
	db, err := s.database(ctx, billingEventsCaller)
	if err != nil {
		return "", false, err
	}
	filter := bson.M{
		"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": legacyChannelID}},
		"$or": bson.A{
			bson.M{"polar_sh_customer_id": nil},
			bson.M{"polar_sh_customer_id": ""},
			bson.M{"polar_sh_customer_id": subjectID},
		},
	}
	var raw bson.M
	err = db.Collection(usersCollection).FindOne(ctx, filter,
		options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return mongoIDString(doc.Get(raw, "_id")), true, nil
}

func (s *mongoPlanStore) FindOwnerByID(ctx context.Context, ownerID string) (*domain.PolarOwner, bool, error) {
	objectID, err := bson.ObjectIDFromHex(ownerID)
	if err != nil {
		return nil, false, err
	}
	db, err := s.database(ctx, billingEventsCaller)
	if err != nil {
		return nil, false, err
	}
	var raw bson.M
	err = db.Collection(usersCollection).FindOne(ctx, bson.M{"_id": objectID},
		options.FindOne().SetProjection(bson.M{"polar_credit_snapshot": 0})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return ownerFromDocument(raw, false), true, nil
}

func (s *mongoPlanStore) ProjectPlan(ctx context.Context, input domain.PolarPlanWrite) (*domain.PolarOwner, bool, error) {
	objectID, err := bson.ObjectIDFromHex(input.OwnerID)
	if err != nil {
		return nil, false, err
	}
	db, err := s.database(ctx, planProjectionCaller)
	if err != nil {
		return nil, false, err
	}
	filter := planProjectionFilter(objectID, input.PinnedCustomerID, input.ObservedAt, input.EventKey)
	update := bson.M{"$set": planProjectionSet(input)}
	var raw bson.M
	err = db.Collection(usersCollection).FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return ownerFromDocument(raw, false), true, nil
}

func (s *mongoPlanStore) FindOwnerFallback(ctx context.Context, ownerID string) (*domain.PolarOwner, bool, error) {
	objectID, err := bson.ObjectIDFromHex(ownerID)
	if err != nil {
		return nil, false, err
	}
	db, err := s.database(ctx, planProjectionCaller)
	if err != nil {
		return nil, false, err
	}
	var raw bson.M
	err = db.Collection(usersCollection).FindOne(ctx, bson.M{"_id": objectID},
		options.FindOne().SetProjection(bson.M{"polar_credit_snapshot": 0})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return ownerFromDocument(raw, false), true, nil
}

func (s *mongoPlanStore) ClearPlanEffectsPending(ctx context.Context, ownerID, eventKey string) error {
	objectID, err := bson.ObjectIDFromHex(ownerID)
	if err != nil {
		return err
	}
	db, err := s.database(ctx, planProjectionCaller)
	if err != nil {
		return err
	}
	_, err = db.Collection(usersCollection).UpdateOne(ctx,
		bson.M{"_id": objectID, "polar_plan_event_key": eventKey},
		bson.M{"$unset": bson.M{"polar_plan_effects_pending": ""}})
	return err
}

func (s *mongoPlanStore) SaveCreditSnapshot(
	ctx context.Context,
	ownerID string,
	occurredAt time.Time,
	eventKey string,
	meters []any,
) (*domain.PolarOwner, bool, error) {
	objectID, err := bson.ObjectIDFromHex(ownerID)
	if err != nil {
		return nil, false, err
	}
	db, err := s.database(ctx, creditsProjectionCaller)
	if err != nil {
		return nil, false, err
	}
	filter := creditSnapshotFilter(objectID, occurredAt, eventKey)
	update := bson.M{"$set": bson.M{"polar_credit_snapshot": creditSnapshotDocument(occurredAt, eventKey, meters)}}
	var raw bson.M
	err = db.Collection(usersCollection).FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&raw)
	if err == nil {
		return ownerFromDocument(raw, true), true, nil
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, err
	}
	err = db.Collection(usersCollection).FindOne(ctx, bson.M{"_id": objectID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return ownerFromDocument(raw, true), true, nil
}

func journaledCollection(db *mongo.Database, name string) *mongo.Collection {
	journaled := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journaled}))
}
