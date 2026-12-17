package gifts

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	mongoCallerName = "credit-gifts"
	queryMaxTime    = 5 * time.Second
)

// giftStore is the MongoDB persistence boundary used by the gifting service.
// Its method names and filters mirror the credit_gifts.ts operations exactly:
// every write is journaled (w:1, j:true), reads are bounded to 5 s where the
// baseline sets maxTimeMS(5000), and lease/fence filters are single-document
// compare-and-set operations.
type giftStore interface {
	ClaimDue(ctx context.Context, now time.Time, token string, lease time.Duration) (*Gift, error)
	UpdateFenced(ctx context.Context, id, token string, fenceNow time.Time, fields bson.M) (bool, error)
	ExistsFenced(ctx context.Context, id, token string, fenceNow time.Time) (bool, error)
	ExpireIfUnpaid(ctx context.Context, id, token string, fenceNow time.Time, guard bson.M) (bool, error)
	ReleaseLease(ctx context.Context, id, token string, now, nextAttemptAt time.Time) error
	GiftPaidExists(ctx context.Context, id string) (bool, error)
	FindGiftByID(ctx context.Context, id string) (*Gift, error)
	FindGiftForUser(ctx context.Context, id string, userID bson.ObjectID) (*Gift, error)
	UpsertReservation(ctx context.Context, id string, setOnInsert bson.M, now time.Time) error
	ClaimPurchaseCreate(ctx context.Context, id string, now time.Time) (bool, error)
	SetPurchaseCheckout(ctx context.Context, id, checkoutID, checkoutURL, buyerCustomerID string, now time.Time) error
	AcceptPaidOrder(ctx context.Context, id string, order GiftOrder, now time.Time) error
	FindUserByID(ctx context.Context, id bson.ObjectID) (*User, error)
	FindCurrentPlanUser(ctx context.Context, channelID, customerID string) (*User, error)
	FindUserByLogin(ctx context.Context, normalized string) (*User, error)
	SearchUsersByLogin(ctx context.Context, normalized string, buyerID bson.ObjectID) ([]User, error)
	UpdateUserCustomerMapping(ctx context.Context, recipientID bson.ObjectID, customerID string, now time.Time) (int64, error)
}

type mongoStore struct {
	env *platform.Env
}

func newMongoStore(env *platform.Env) *mongoStore {
	return &mongoStore{env: env}
}

func (s *mongoStore) database(ctx context.Context) (*mongo.Database, error) {
	if s == nil || s.env == nil || s.env.Mongo == nil {
		return nil, errors.New("gifts: Mongo client is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := s.env.Mongo.Database(ctx, mongoCallerName)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("gifts: Mongo database is nil")
	}
	return db, nil
}

func journaledCollection(db *mongo.Database, name string) *mongo.Collection {
	journal := true
	return db.Collection(name, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{
		W: 1, Journal: &journal,
	}))
}

func (s *mongoStore) collections(ctx context.Context) (*mongo.Collection, *mongo.Collection, error) {
	db, err := s.database(ctx)
	if err != nil {
		return nil, nil, err
	}
	return journaledCollection(db, GiftCollection), journaledCollection(db, UsersCollection), nil
}

func operationContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, queryMaxTime)
}

func (s *mongoStore) ClaimDue(ctx context.Context, now time.Time, token string, lease time.Duration) (*Gift, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"nextAttemptAt": bson.M{"$lte": now},
		"$and": bson.A{
			bson.M{"$or": bson.A{
				bson.M{"leaseUntil": bson.M{"$exists": false}},
				bson.M{"leaseUntil": bson.M{"$lte": now}},
			}},
			bson.M{"$or": bson.A{
				bson.M{"status": bson.M{"$nin": bson.A{GiftStatusDelivered, GiftStatusExpired}}},
				bson.M{
					"status":                GiftStatusDelivered,
					"announcedAt":           bson.M{"$exists": false},
					"announcementStoppedAt": bson.M{"$exists": false},
				},
			}},
		},
	}
	update := bson.M{"$set": bson.M{
		"leaseToken": token,
		"leaseUntil": now.Add(lease),
		"updatedAt":  now,
	}}
	var raw bson.M
	err = gifts.FindOneAndUpdate(opCtx, filter, update,
		options.FindOneAndUpdate().
			SetSort(bson.D{{Key: "nextAttemptAt", Value: 1}}).
			SetReturnDocument(options.After),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return giftFromDoc(raw), nil
}

func (s *mongoStore) UpdateFenced(ctx context.Context, id, token string, fenceNow time.Time, fields bson.M) (bool, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return false, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"_id":        id,
		"leaseToken": token,
		"leaseUntil": bson.M{"$gt": fenceNow},
	}
	set := bson.M{}
	for key, value := range fields {
		set[key] = value
	}
	set["updatedAt"] = fenceNow
	result, err := gifts.UpdateOne(opCtx, filter, bson.M{"$set": set})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) ExistsFenced(ctx context.Context, id, token string, fenceNow time.Time) (bool, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	filter := bson.M{
		"_id":        id,
		"leaseToken": token,
		"leaseUntil": bson.M{"$gt": fenceNow},
	}
	var raw bson.M
	err = gifts.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *mongoStore) ExpireIfUnpaid(ctx context.Context, id, token string, fenceNow time.Time, guard bson.M) (bool, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return false, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"_id":        id,
		"leaseToken": token,
		"leaseUntil": bson.M{"$gt": fenceNow},
		"paidAt":     bson.M{"$exists": false},
	}
	for key, value := range guard {
		filter[key] = value
	}
	update := bson.M{"$set": bson.M{
		"status":    GiftStatusExpired,
		"expiredAt": fenceNow,
		"lastError": "",
		"updatedAt": fenceNow,
	}}
	result, err := gifts.UpdateOne(opCtx, filter, update)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (s *mongoStore) ReleaseLease(ctx context.Context, id, token string, now, nextAttemptAt time.Time) error {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"_id":        id,
		"leaseToken": token,
		"leaseUntil": bson.M{"$gt": now},
	}
	update := bson.M{
		"$set": bson.M{
			"nextAttemptAt": nextAttemptAt,
			"updatedAt":     now,
		},
		"$unset": bson.M{
			"leaseToken": "",
			"leaseUntil": "",
		},
	}
	_, err = gifts.UpdateOne(opCtx, filter, update)
	return err
}

func (s *mongoStore) GiftPaidExists(ctx context.Context, id string) (bool, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return false, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	filter := bson.M{"_id": id, "paidAt": bson.M{"$exists": true}}
	var raw bson.M
	err = gifts.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"_id": 1})).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *mongoStore) FindGiftByID(ctx context.Context, id string) (*Gift, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	var raw bson.M
	err = gifts.FindOne(opCtx, bson.M{"_id": id}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return giftFromDoc(raw), nil
}

func (s *mongoStore) FindGiftForUser(ctx context.Context, id string, userID bson.ObjectID) (*Gift, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"_id": id,
		"$or": bson.A{
			bson.M{"buyerId": userID},
			bson.M{"recipientId": userID},
		},
	}
	var raw bson.M
	err = gifts.FindOne(opCtx, filter).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return giftFromDoc(raw), nil
}

func (s *mongoStore) UpsertReservation(ctx context.Context, id string, setOnInsert bson.M, now time.Time) error {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	insert := bson.M{}
	for key, value := range setOnInsert {
		insert[key] = value
	}
	if _, ok := insert["createdAt"]; !ok {
		insert["createdAt"] = now
	}
	if _, ok := insert["announcementAttempts"]; !ok {
		insert["announcementAttempts"] = int64(0)
	}
	if _, ok := insert["attempts"]; !ok {
		insert["attempts"] = int64(0)
	}
	update := bson.M{
		"$setOnInsert": insert,
		"$set":         bson.M{"updatedAt": now},
	}
	_, err = gifts.UpdateOne(opCtx, bson.M{"_id": id}, update, options.UpdateOne().SetUpsert(true))
	return err
}

func (s *mongoStore) ClaimPurchaseCreate(ctx context.Context, id string, now time.Time) (bool, error) {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return false, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{"_id": id, "purchaseCreateStartedAt": bson.M{"$exists": false}}
	update := bson.M{"$set": bson.M{"purchaseCreateStartedAt": now, "updatedAt": now}}
	result, err := gifts.UpdateOne(opCtx, filter, update)
	if err != nil {
		return false, err
	}
	return result.ModifiedCount == 1, nil
}

func (s *mongoStore) SetPurchaseCheckout(ctx context.Context, id, checkoutID, checkoutURL, buyerCustomerID string, now time.Time) error {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	set := bson.M{
		"checkoutId":    checkoutID,
		"checkoutUrl":   checkoutURL,
		"nextAttemptAt": now,
		"updatedAt":     now,
	}
	if buyerCustomerID != "" {
		set["buyerCustomerId"] = buyerCustomerID
	}
	_, err = gifts.UpdateOne(opCtx, bson.M{"_id": id, "paidAt": bson.M{"$exists": false}}, bson.M{"$set": set})
	return err
}

func (s *mongoStore) AcceptPaidOrder(ctx context.Context, id string, order GiftOrder, now time.Time) error {
	gifts, _, err := s.collections(ctx)
	if err != nil {
		return err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	set := bson.M{
		"paidOrderId":     order.ID,
		"buyerCustomerId": order.CustomerID,
		"paidAt":          now,
		"status":          GiftStatusPaymentReceived,
		"nextAttemptAt":   now,
		"updatedAt":       now,
	}
	_, err = gifts.UpdateOne(opCtx, bson.M{"_id": id, "paidAt": bson.M{"$exists": false}}, bson.M{"$set": set})
	return err
}

func (s *mongoStore) FindUserByID(ctx context.Context, id bson.ObjectID) (*User, error) {
	_, users, err := s.collections(ctx)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	var raw bson.M
	err = users.FindOne(opCtx, bson.M{"_id": id}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return userFromDoc(raw), nil
}

func (s *mongoStore) FindCurrentPlanUser(ctx context.Context, channelID, customerID string) (*User, error) {
	_, users, err := s.collections(ctx)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	filter := bson.M{
		"accounts": bson.M{"$elemMatch": bson.M{
			"type": "twitch",
			"id":   channelID,
		}},
	}
	if customerID != "" {
		filter["polar_sh_customer_id"] = customerID
	}
	projection := bson.M{
		"plan_tier":            1,
		"polar_sh_customer_id": 1,
		"polar_plan_event_at":  1,
		"polar_plan_event_key": 1,
	}
	var raw bson.M
	err = users.FindOne(ctx, filter, options.FindOne().SetProjection(projection)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return userFromDoc(raw), nil
}

func (s *mongoStore) FindUserByLogin(ctx context.Context, normalized string) (*User, error) {
	_, users, err := s.collections(ctx)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"accounts": bson.M{"$elemMatch": bson.M{
			"type": "twitch",
			"name": bson.Regex{Pattern: "^" + normalized + "$", Options: "i"},
		}},
	}
	var raw bson.M
	err = users.FindOne(opCtx, filter).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return userFromDoc(raw), nil
}

func (s *mongoStore) SearchUsersByLogin(ctx context.Context, normalized string, buyerID bson.ObjectID) ([]User, error) {
	_, users, err := s.collections(ctx)
	if err != nil {
		return nil, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"_id": bson.M{"$ne": buyerID},
		"accounts": bson.M{"$elemMatch": bson.M{
			"type": "twitch",
			"id":   bson.M{"$nin": bson.A{nil, ""}},
			"name": bson.Regex{Pattern: normalized, Options: "i"},
		}},
	}
	findOptions := options.Find().
		SetProjection(bson.M{"accounts.type": 1, "accounts.id": 1, "accounts.name": 1}).
		SetSort(bson.D{{Key: "accounts.name", Value: 1}}).
		SetLimit(15)
	cursor, err := users.Find(opCtx, filter, findOptions)
	if err != nil {
		return nil, err
	}
	var docs []bson.M
	if err := cursor.All(opCtx, &docs); err != nil {
		return nil, err
	}
	out := make([]User, 0, len(docs))
	for _, raw := range docs {
		out = append(out, *userFromDoc(raw))
	}
	return out, nil
}

func (s *mongoStore) UpdateUserCustomerMapping(ctx context.Context, recipientID bson.ObjectID, customerID string, now time.Time) (int64, error) {
	_, users, err := s.collections(ctx)
	if err != nil {
		return 0, err
	}
	opCtx, cancel := operationContext(ctx)
	defer cancel()
	filter := bson.M{
		"_id": recipientID,
		"$or": bson.A{
			bson.M{"polar_sh_customer_id": nil},
			bson.M{"polar_sh_customer_id": ""},
			bson.M{"polar_sh_customer_id": customerID},
		},
	}
	update := bson.M{"$set": bson.M{
		"polar_sh_customer_id": customerID,
		"updated_at":           now,
	}}
	result, err := users.UpdateOne(opCtx, filter, update)
	if err != nil {
		return 0, err
	}
	return result.MatchedCount, nil
}

func documentIDString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bson.ObjectID:
		return v.Hex()
	default:
		return fmt.Sprint(v)
	}
}

func objectIDFromDoc(value any) bson.ObjectID {
	switch v := value.(type) {
	case bson.ObjectID:
		return v
	case string:
		if id, err := bson.ObjectIDFromHex(v); err == nil {
			return id
		}
	}
	return bson.ObjectID{}
}

func optionalTimeFromDoc(raw bson.M, key string) *time.Time {
	value := doc.Get(raw, key)
	if value == nil {
		return nil
	}
	switch value.(type) {
	case time.Time, *time.Time, bson.DateTime:
		parsed := doc.Time(value)
		return &parsed
	default:
		return nil
	}
}

func giftFromDoc(raw bson.M) *Gift {
	if raw == nil {
		return &Gift{}
	}
	return &Gift{
		ID:                         documentIDString(doc.Get(raw, "_id")),
		BuyerID:                    objectIDFromDoc(doc.Get(raw, "buyerId")),
		RecipientID:                objectIDFromDoc(doc.Get(raw, "recipientId")),
		BuyerLogin:                 doc.String(raw, "buyerLogin"),
		RecipientLogin:             doc.String(raw, "recipientLogin"),
		RecipientName:              doc.String(raw, "recipientName"),
		RecipientChannelID:         doc.String(raw, "recipientChannelId"),
		ProductID:                  doc.String(raw, "productId"),
		FulfillmentProductID:       doc.String(raw, "fulfillmentProductId"),
		BenefitID:                  doc.String(raw, "benefitId"),
		Credits:                    doc.Float(raw, "credits"),
		PriceAmount:                doc.Float(raw, "priceAmount"),
		PriceCurrency:              doc.String(raw, "priceCurrency"),
		Status:                     doc.String(raw, "status"),
		NoRefundsAcknowledgedAt:    doc.Time(raw, "noRefundsAcknowledgedAt"),
		PurchaseCreateStartedAt:    optionalTimeFromDoc(raw, "purchaseCreateStartedAt"),
		CheckoutID:                 doc.String(raw, "checkoutId"),
		CheckoutURL:                doc.String(raw, "checkoutUrl"),
		PaidOrderID:                doc.String(raw, "paidOrderId"),
		BuyerCustomerID:            doc.String(raw, "buyerCustomerId"),
		PaidAt:                     optionalTimeFromDoc(raw, "paidAt"),
		FulfillmentCreateStartedAt: optionalTimeFromDoc(raw, "fulfillmentCreateStartedAt"),
		FulfillmentCheckoutID:      doc.String(raw, "fulfillmentCheckoutId"),
		FulfillmentOrderID:         doc.String(raw, "fulfillmentOrderId"),
		RecipientCustomerID:        doc.String(raw, "recipientCustomerId"),
		GrantID:                    doc.String(raw, "grantId"),
		DeliveredAt:                optionalTimeFromDoc(raw, "deliveredAt"),
		ExpiredAt:                  optionalTimeFromDoc(raw, "expiredAt"),
		AnnouncedAt:                optionalTimeFromDoc(raw, "announcedAt"),
		AnnouncementMessageID:      doc.String(raw, "announcementMessageId"),
		AnnouncementStoppedAt:      optionalTimeFromDoc(raw, "announcementStoppedAt"),
		AnnouncementAttempts:       doc.Int(raw, "announcementAttempts"),
		Attempts:                   doc.Int(raw, "attempts"),
		NextAttemptAt:              doc.Time(raw, "nextAttemptAt"),
		LastError:                  doc.String(raw, "lastError"),
		LeaseToken:                 doc.String(raw, "leaseToken"),
		LeaseUntil:                 optionalTimeFromDoc(raw, "leaseUntil"),
		CreatedAt:                  doc.Time(raw, "createdAt"),
		UpdatedAt:                  doc.Time(raw, "updatedAt"),
	}
}

func userFromDoc(raw bson.M) *User {
	if raw == nil {
		return &User{}
	}
	user := &User{
		ID:                objectIDFromDoc(doc.Get(raw, "_id")),
		Name:              doc.String(raw, "name"),
		Email:             doc.String(raw, "email"),
		Language:          doc.String(raw, "language"),
		PolarSHCustomerID: doc.String(raw, "polar_sh_customer_id"),
		PlanTier:          doc.String(raw, "plan_tier"),
		PolarPlanEventAt:  optionalTimeFromDoc(raw, "polar_plan_event_at"),
		PolarPlanEventKey: doc.String(raw, "polar_plan_event_key"),
		Raw:               raw,
	}
	if accounts := doc.Array(raw, "accounts"); accounts != nil {
		user.Accounts = make([]UserAccount, 0, len(accounts))
		for _, item := range accounts {
			user.Accounts = append(user.Accounts, UserAccount{
				Type: doc.String(item, "type"),
				ID:   doc.String(item, "id"),
				Name: doc.String(item, "name"),
			})
		}
	}
	if balance := doc.Get(raw, "token_balance"); balance != nil {
		user.TokenBalance = doc.Float(raw, "token_balance")
	}
	return user
}
