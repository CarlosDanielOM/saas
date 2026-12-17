package polarevents

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

type mongoRewardStore struct {
	env *platform.Env

	indexMu    sync.Mutex
	indexReady bool
}

func newMongoRewardStore(env *platform.Env) *mongoRewardStore {
	return &mongoRewardStore{env: env}
}

func (s *mongoRewardStore) database(ctx context.Context) (*mongo.Database, error) {
	if s == nil || s.env == nil || s.env.Mongo == nil {
		return nil, errors.New("Polar Mongo client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return s.env.Mongo.Database(ctx, billingEventsCaller)
}

func (s *mongoRewardStore) EnsureRewardIndexes(ctx context.Context) error {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	if s.indexReady {
		return nil
	}
	db, err := s.database(ctx)
	if err != nil {
		return err
	}
	collection := db.Collection(creditTransactionsCollection)
	_, err = collection.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "user", Value: 1}, {Key: "createdAt", Value: -1}}},
		{
			Keys: bson.D{{Key: "idempotencyKey", Value: 1}},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"idempotencyKey": bson.M{"$type": "string"}}),
		},
		{
			Keys:    bson.D{{Key: "metadata.subscriptionId", Value: 1}},
			Options: options.Index().SetSparse(true),
		},
	})
	if err != nil {
		return err
	}
	s.indexReady = true
	return nil
}

func decodeRaw(ctx context.Context, single *mongo.SingleResult) (map[string]any, bool, error) {
	var raw bson.M
	if err := single.Decode(&raw); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return map[string]any(raw), true, nil
}

func (s *mongoRewardStore) FindRewardReservation(ctx context.Context, idempotencyKey string) (map[string]any, bool, error) {
	db, err := s.database(ctx)
	if err != nil {
		return nil, false, err
	}
	return decodeRaw(ctx, db.Collection(creditTransactionsCollection).FindOne(ctx,
		bson.M{"idempotencyKey": idempotencyKey}))
}

func (s *mongoRewardStore) FindLegacyReward(ctx context.Context, orderID, idempotencyKey string) (bool, error) {
	db, err := s.database(ctx)
	if err != nil {
		return false, err
	}
	_, found, err := decodeRaw(ctx, db.Collection(creditTransactionsCollection).FindOne(ctx,
		bson.M{
			"type":                    "subscription_reward",
			"metadata.subscriptionId": orderID,
			"idempotencyKey":          bson.M{"$ne": idempotencyKey},
		},
		options.FindOne().SetProjection(bson.M{"_id": 1})))
	return found, err
}

func (s *mongoRewardStore) FindRewardPayer(ctx context.Context, ownerUserID string) (*rewardPayer, bool, error) {
	objectID, err := bson.ObjectIDFromHex(ownerUserID)
	if err != nil {
		return nil, false, err
	}
	db, err := s.database(ctx)
	if err != nil {
		return nil, false, err
	}
	raw, found, err := decodeRaw(ctx, db.Collection(usersCollection).FindOne(ctx, bson.M{"_id": objectID}))
	if err != nil || !found {
		return nil, found, err
	}
	payer := &rewardPayer{
		ID:               doc.Get(raw, "_id"),
		ReferralCodeUsed: doc.Get(raw, "referralCodeUsed"),
	}
	if referrerValue, exists := lookupPresent(raw, "referrerId"); exists && referrerValue != nil && jsTruthy(referrerValue) {
		payer.ReferrerID = referrerValue
		payer.HasReferrer = true
	}
	return payer, true, nil
}

func (s *mongoRewardStore) HasActiveReferralCode(ctx context.Context, code string, referrerID any) (bool, error) {
	ownerValue, err := matchObjectID(referrerID)
	if err != nil {
		return false, err
	}
	db, err := s.database(ctx)
	if err != nil {
		return false, err
	}
	_, found, err := decodeRaw(ctx, db.Collection(referralCodesCollection).FindOne(ctx,
		bson.M{"code": code, "owner": ownerValue, "active": true},
		options.FindOne().SetProjection(bson.M{"_id": 1})))
	return found, err
}

func (s *mongoRewardStore) UserExists(ctx context.Context, userID any) (bool, error) {
	objectID, err := matchObjectID(userID)
	if err != nil {
		return false, err
	}
	db, err := s.database(ctx)
	if err != nil {
		return false, err
	}
	_, found, err := decodeRaw(ctx, db.Collection(usersCollection).FindOne(ctx,
		bson.M{"_id": objectID}, options.FindOne().SetProjection(bson.M{"_id": 1})))
	return found, err
}

func (s *mongoRewardStore) FindBotBeneficiary(ctx context.Context) (any, bool, error) {
	db, err := s.database(ctx)
	if err != nil {
		return nil, false, err
	}
	raw, found, err := decodeRaw(ctx, db.Collection(usersCollection).FindOne(ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "name": "domdimabot"}}},
		options.FindOne().SetProjection(bson.M{"_id": 1})))
	if err != nil || !found {
		return nil, found, err
	}
	return doc.Get(raw, "_id"), true, nil
}

func (s *mongoRewardStore) ReserveReward(ctx context.Context, idempotencyKey string, fields bson.M) (map[string]any, error) {
	db, err := s.database(ctx)
	if err != nil {
		return nil, err
	}
	collection := journaledCollection(db, creditTransactionsCollection)
	filter := bson.M{"idempotencyKey": idempotencyKey}
	update := bson.M{"$setOnInsert": fields}
	var raw bson.M
	err = collection.FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&raw)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return nil, errRewardDuplicate
		}
		return nil, err
	}
	return map[string]any(raw), nil
}

func (s *mongoRewardStore) CreditRewardBeneficiary(
	ctx context.Context,
	beneficiaryID, reservationID, amount any,
) (map[string]any, bool, error) {
	userObjectID, err := matchObjectID(beneficiaryID)
	if err != nil {
		return nil, false, err
	}
	reservationObjectID, err := matchObjectID(reservationID)
	if err != nil {
		return nil, false, err
	}
	db, err := s.database(ctx)
	if err != nil {
		return nil, false, err
	}
	collection := journaledCollection(db, usersCollection)
	filter := bson.M{
		"_id":                            userObjectID,
		"applied_credit_transaction_ids": bson.M{"$ne": reservationObjectID},
	}
	update := bson.M{
		"$inc":      bson.M{"token_balance": amount},
		"$addToSet": bson.M{"applied_credit_transaction_ids": reservationObjectID},
	}
	raw, found, err := decodeRaw(ctx, collection.FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After)))
	if err != nil || !found {
		return nil, found, err
	}
	return raw, true, nil
}

func (s *mongoRewardStore) UserAppliedReward(ctx context.Context, beneficiaryID, reservationID any) (bool, error) {
	userObjectID, err := matchObjectID(beneficiaryID)
	if err != nil {
		return false, err
	}
	reservationObjectID, err := matchObjectID(reservationID)
	if err != nil {
		return false, err
	}
	db, err := s.database(ctx)
	if err != nil {
		return false, err
	}
	_, found, err := decodeRaw(ctx, db.Collection(usersCollection).FindOne(ctx,
		bson.M{"_id": userObjectID, "applied_credit_transaction_ids": reservationObjectID},
		options.FindOne().SetProjection(bson.M{"_id": 1})))
	return found, err
}

func (s *mongoRewardStore) CompleteReward(
	ctx context.Context,
	reservationID any,
	appliedAt time.Time,
	balanceAfter any,
	hasBalance bool,
) error {
	transactionObjectID, err := matchObjectID(reservationID)
	if err != nil {
		return err
	}
	db, err := s.database(ctx)
	if err != nil {
		return err
	}
	set := bson.M{
		"appliedAt": appliedAt,
		"updatedAt": appliedAt,
	}
	if hasBalance {
		set["balanceAfter"] = balanceAfter
	}
	_, err = journaledCollection(db, creditTransactionsCollection).UpdateOne(ctx,
		bson.M{"_id": transactionObjectID, "appliedAt": bson.M{"$exists": false}},
		bson.M{"$set": set})
	return err
}
