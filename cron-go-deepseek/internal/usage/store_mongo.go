package usage

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
)

// MongoStore implements LedgerStore and DashboardStore over the shared Mongo
// database, preserving TS collection and field names.
type MongoStore struct {
	db *mongo.Database
}

// NewMongoStore wraps db.
func NewMongoStore(db *mongo.Database) *MongoStore {
	return &MongoStore{db: db}
}

func (s *MongoStore) collection(name string) (*mongo.Collection, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("AI usage Mongo store is unavailable")
	}
	return s.db.Collection(name), nil
}

// EnsureIndexes creates the exact Mongoose indexes for the four AI usage
// collections (TTL, uniqueness and owner-console read indexes included).
func (s *MongoStore) EnsureIndexes(ctx context.Context) error {
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return err
	}
	receiptModels := []mongo.IndexModel{
		{Keys: bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}, {Key: "entryId", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}, {Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}}},
		{Keys: bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}, {Key: "category", Value: 1}, {Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}}},
	}
	for _, field := range []string{"source", "resourceId", "requestId", "entryKind", "adjustmentType"} {
		receiptModels = append(receiptModels, mongo.IndexModel{
			Keys: bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}, {Key: field, Value: 1}, {Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}},
		})
	}
	receiptModels = append(receiptModels,
		mongo.IndexModel{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
		mongo.IndexModel{Keys: bson.D{{Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}}},
		mongo.IndexModel{Keys: bson.D{{Key: "category", Value: 1}, {Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}}},
		mongo.IndexModel{
			Keys:    bson.D{{Key: "actorId", Value: 1}, {Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{"actorId": bson.M{"$type": "string"}}),
		},
	)
	if _, err := receipts.Indexes().CreateMany(ctx, receiptModels); err != nil {
		return err
	}
	daily, err := s.collection(DailyCollectionName)
	if err != nil {
		return err
	}
	if _, err := daily.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}, {Key: "date", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
	}); err != nil {
		return err
	}
	ledger, err := s.collection(LedgerStateCollectionName)
	if err != nil {
		return err
	}
	if _, err := ledger.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}}, Options: options.Index().SetUnique(true)},
	}); err != nil {
		return err
	}
	dashboards, err := s.collection(DashboardCollectionName)
	if err != nil {
		return err
	}
	if _, err := dashboards.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "key", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "channelID", Value: 1}, {Key: "customerId", Value: 1}}},
		{Keys: bson.D{{Key: "dirty", Value: 1}, {Key: "refreshedAt", Value: 1}}},
		{Keys: bson.D{{Key: "expiresAt", Value: 1}}, Options: options.Index().SetExpireAfterSeconds(0)},
	}); err != nil {
		return err
	}
	return nil
}

// UserPlanTier mirrors UsersSchema.findOne(...).select('plan_tier'): a missing
// user is free.
func (s *MongoStore) UserPlanTier(ctx context.Context, channelID string) (Tier, error) {
	users, err := s.collection(UsersCollectionName)
	if err != nil {
		return TierFree, err
	}
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}}
	var result struct {
		PlanTier string `bson:"plan_tier"`
	}
	err = users.FindOne(ctx, filter, options.FindOne().SetProjection(bson.M{"plan_tier": 1})).Decode(&result)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return TierFree, nil
	}
	if err != nil {
		return TierFree, err
	}
	if result.PlanTier == "pro" {
		return TierPro, nil
	}
	if result.PlanTier == "premium" {
		return TierPremium, nil
	}
	return TierFree, nil
}

func nullableFloat(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}

func receiptBSON(document ReceiptDocument) bson.M {
	result := bson.M{
		"channelID": document.ChannelID, "customerId": document.CustomerID, "entryId": document.EntryID,
		"requestId": nullableStringValue(document.RequestID), "occurredAt": document.OccurredAt,
		"entryKind": document.EntryKind, "category": string(document.Category), "operation": document.Operation,
		"source": nullableStringValue(document.Source), "adjustmentType": nullableStringValue(document.AdjustmentType),
		"provider": document.Provider, "model": nullableStringValue(document.Model),
		"quantity": nullableFloat(document.Quantity), "unit": nullableStringValue(document.Unit),
		"credits": document.Credits, "resourceType": nullableStringValue(document.ResourceType),
		"resourceId": nullableStringValue(document.ResourceID),
		"actorId":    nullableStringValue(document.ActorID), "actorLogin": nullableStringValue(document.ActorLogin),
		"actorName": nullableStringValue(document.ActorName), "costUsd": nullableFloat(document.CostUSD),
		"voice": nullableStringValue(document.Voice), "itemized": document.Itemized,
		"retentionTier": string(document.RetentionTier), "expiresAt": document.ExpiresAt,
	}
	if !document.CreatedAt.IsZero() {
		result["created_at"] = document.CreatedAt
	}
	if !document.UpdatedAt.IsZero() {
		result["updated_at"] = document.UpdatedAt
	}
	return result
}

// MarkDashboardsDirty marks every cached dashboard for a channel/customer dirty.
func (s *MongoStore) MarkDashboardsDirty(ctx context.Context, channelID, customerID string) error {
	dashboards, err := s.collection(DashboardCollectionName)
	if err != nil {
		return err
	}
	_, err = dashboards.UpdateMany(ctx,
		bson.M{"channelID": channelID, "customerId": customerID},
		bson.M{"$set": bson.M{"dirty": true}})
	return err
}

// UpsertReceipt performs the $setOnInsert upsert and reports whether a new
// receipt row was created.
func (s *MongoStore) UpsertReceipt(ctx context.Context, key ReceiptKey, document ReceiptDocument) (bool, error) {
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return false, err
	}
	filter := bson.M{"channelID": key.ChannelID, "customerId": key.CustomerID, "entryId": key.EntryID}
	result, err := receipts.UpdateOne(ctx, filter, bson.M{"$setOnInsert": receiptBSON(document)}, options.UpdateOne().SetUpsert(true))
	if err != nil {
		return false, err
	}
	return result.UpsertedCount == 1, nil
}

// FillReceiptEnrichment mirrors fillReceiptEnrichment's $literal/$ifNull
// update pipeline.
func (s *MongoStore) FillReceiptEnrichment(ctx context.Context, key ReceiptKey, document ReceiptDocument, receiptSource *string) error {
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return err
	}
	fill := bson.M{}
	if receiptSource != nil && *receiptSource != "" {
		fill["source"] = bson.M{"$literal": *receiptSource}
	}
	enrichment := []struct {
		field   string
		value   any
		present bool
	}{
		{"actorId", nullableStringValue(document.ActorID), document.ActorID != nil},
		{"actorLogin", nullableStringValue(document.ActorLogin), document.ActorLogin != nil},
		{"actorName", nullableStringValue(document.ActorName), document.ActorName != nil},
		{"voice", nullableStringValue(document.Voice), document.Voice != nil},
		{"model", nullableStringValue(document.Model), document.Model != nil},
		{"costUsd", nullableFloat(document.CostUSD), document.CostUSD != nil},
	}
	for _, entry := range enrichment {
		if !entry.present {
			continue
		}
		fill[entry.field] = bson.M{"$ifNull": bson.A{"$" + entry.field, bson.M{"$literal": entry.value}}}
	}
	if len(fill) == 0 {
		return nil
	}
	filter := bson.M{"channelID": key.ChannelID, "customerId": key.CustomerID, "entryId": key.EntryID}
	_, err = receipts.UpdateOne(ctx, filter, bson.A{bson.M{"$set": fill}})
	return err
}

// RebuildDaily mirrors rebuildUtcDailyAggregates.
func (s *MongoStore) RebuildDaily(ctx context.Context, channelID, customerID string, tier Tier, from, to, now time.Time) error {
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return err
	}
	daily, err := s.collection(DailyCollectionName)
	if err != nil {
		return err
	}
	fromStart, toEnd := normalizeUtcDayRange(from, to)
	usageCondition := bson.M{"$and": bson.A{bson.M{"$gt": bson.A{"$credits", 0}}, bson.M{"$ne": bson.A{"$entryKind", "adjustment"}}}}
	pipeline := bson.A{
		bson.M{"$match": bson.M{
			"channelID": channelID, "customerId": customerID,
			"occurredAt": bson.M{"$gte": fromStart, "$lte": toEnd},
			"expiresAt":  bson.M{"$gt": now},
		}},
		bson.M{"$group": bson.M{
			"_id": bson.M{
				"date":     bson.M{"$dateToString": bson.M{"date": "$occurredAt", "format": "%Y-%m-%d", "timezone": "UTC"}},
				"category": "$category",
			},
			"spent":     bson.M{"$sum": bson.M{"$cond": bson.A{usageCondition, "$credits", 0}}},
			"granted":   bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$lt": bson.A{"$credits", 0}}, bson.M{"$multiply": bson.A{"$credits", -1}}, 0}}},
			"debited":   bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$and": bson.A{bson.M{"$gt": bson.A{"$credits", 0}}, bson.M{"$eq": bson.A{"$entryKind", "adjustment"}}}}, "$credits", 0}}},
			"count":     bson.M{"$sum": bson.M{"$cond": bson.A{usageCondition, 1, 0}}},
			"expiresAt": bson.M{"$max": "$expiresAt"},
		}},
	}
	cursor, err := receipts.Aggregate(ctx, pipeline)
	if err != nil {
		return err
	}
	defer cursor.Close(ctx)
	type dailyAccumulator struct {
		spentCredits     float64
		grantedCredits   float64
		debitedCredits   float64
		transactionCount float64
		categories       map[string]DailyCategory
		expiresAt        time.Time
	}
	rows := make(map[string]*dailyAccumulator)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return err
		}
		idDoc := doc.Map(raw, "_id")
		date := doc.String(idDoc, "date")
		category := doc.String(idDoc, "category")
		spent := doc.Float(raw, "spent")
		granted := doc.Float(raw, "granted")
		debited := doc.Float(raw, "debited")
		count := doc.Float(raw, "count")
		expiresAt := doc.Time(raw, "expiresAt")
		row := rows[date]
		if row == nil {
			row = &dailyAccumulator{categories: map[string]DailyCategory{}, expiresAt: expiresAt}
			rows[date] = row
		}
		row.spentCredits += spent
		row.grantedCredits += granted
		row.debitedCredits += debited
		row.transactionCount += count
		if expiresAt.After(row.expiresAt) {
			row.expiresAt = expiresAt
		}
		if count != 0 {
			row.categories[string(safeCategory(category))] = DailyCategory{Credits: spent, TransactionCount: count}
		}
	}
	if err := cursor.Err(); err != nil {
		return err
	}
	fromDate := fromStart.Format("2006-01-02")
	toDate := toEnd.Format("2006-01-02")
	if _, err := daily.DeleteMany(ctx, bson.M{
		"channelID": channelID, "customerId": customerID,
		"date": bson.M{"$gte": fromDate, "$lte": toDate},
	}); err != nil {
		return err
	}
	if len(rows) > 0 {
		documents := make([]bson.M, 0, len(rows))
		for date, row := range rows {
			categories := make(map[string]any, len(row.categories))
			for key, value := range row.categories {
				categories[key] = bson.M{"credits": value.Credits, "transactionCount": value.TransactionCount}
			}
			var dayStart time.Time
			if parsed, err := time.Parse("2006-01-02", date); err == nil {
				dayStart = parsed
			}
			documents = append(documents, bson.M{
				"channelID": channelID, "customerId": customerID, "date": date,
				"dayStart": dayStart, "spentCredits": row.spentCredits,
				"grantedCredits":     row.grantedCredits,
				"netConsumedCredits": row.spentCredits + row.debitedCredits - row.grantedCredits,
				"transactionCount":   row.transactionCount, "categories": categories,
				"retentionTier": string(tier), "expiresAt": row.expiresAt,
				"created_at": now, "updated_at": now,
			})
		}
		if _, err := daily.InsertMany(ctx, documents, options.InsertMany().SetOrdered(false)); err != nil {
			return err
		}
	}
	return nil
}

// BulkWriteBackfill executes the two unordered writes per receipt.
func (s *MongoStore) BulkWriteBackfill(ctx context.Context, writes []BackfillWrite) error {
	if len(writes) == 0 {
		return nil
	}
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return err
	}
	models := make([]mongo.WriteModel, 0, len(writes)*2)
	for _, write := range writes {
		filter := bson.M{"channelID": write.ChannelID, "customerId": write.CustomerID, "entryId": write.Key.EntryID}
		document := receiptBSON(write.Document)
		delete(document, "adjustmentType")
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(filter).
			SetUpdate(bson.M{
				"$setOnInsert": document,
				"$set":         bson.M{"adjustmentType": nullableStringValue(write.AdjustmentType)},
			}).
			SetUpsert(true))
		if write.Source != nil && *write.Source != "" {
			sourceFilter := bson.M{"channelID": write.ChannelID, "customerId": write.CustomerID, "entryId": write.Key.EntryID, "source": nil}
			models = append(models, mongo.NewUpdateOneModel().
				SetFilter(sourceFilter).
				SetUpdate(bson.M{"$set": bson.M{"source": *write.Source}}))
		}
	}
	_, err = receipts.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false))
	return err
}

// UpsertLedgerState mirrors AiUsageLedgerStateSchema.findOneAndUpdate.
func (s *MongoStore) UpsertLedgerState(ctx context.Context, channelID, customerID string, coverageStart, backfilledAt time.Time, reportVersion int) error {
	ledger, err := s.collection(LedgerStateCollectionName)
	if err != nil {
		return err
	}
	update := bson.M{
		"$min": bson.M{"coverageStart": coverageStart},
		"$set": bson.M{
			"backfilledAt": backfilledAt, "reportVersion": reportVersion,
			"updated_at": backfilledAt,
		},
		"$setOnInsert": bson.M{
			"channelID": channelID, "customerId": customerID, "created_at": backfilledAt,
		},
	}
	err = ledger.FindOneAndUpdate(ctx,
		bson.M{"channelID": channelID, "customerId": customerID}, update,
		options.FindOneAndUpdate().SetUpsert(true)).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil
	}
	return err
}

// FindLedgerState returns nil when no state row exists.
func (s *MongoStore) FindLedgerState(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
	ledger, err := s.collection(LedgerStateCollectionName)
	if err != nil {
		return nil, err
	}
	var state LedgerState
	err = ledger.FindOne(ctx, bson.M{"channelID": channelID, "customerId": customerID},
		options.FindOne().SetProjection(bson.M{"coverageStart": 1, "backfilledAt": 1, "reportVersion": 1})).Decode(&state)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &state, nil
}

// LoadDailyTotalSpent mirrors the daily aggregate in loadAiUsagePacingHistory.
func (s *MongoStore) LoadDailyTotalSpent(ctx context.Context, channelID, customerID, fromDate, toDate string, now time.Time) (float64, error) {
	daily, err := s.collection(DailyCollectionName)
	if err != nil {
		return 0, err
	}
	pipeline := bson.A{
		bson.M{"$match": bson.M{
			"channelID": channelID, "customerId": customerID,
			"date":      bson.M{"$gte": fromDate, "$lte": toDate},
			"expiresAt": bson.M{"$gt": now},
		}},
		bson.M{"$group": bson.M{"_id": nil, "totalSpentCredits": bson.M{"$sum": "$spentCredits"}}},
	}
	cursor, err := daily.Aggregate(ctx, pipeline)
	if err != nil {
		return 0, err
	}
	defer cursor.Close(ctx)
	total := 0.0
	if cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return 0, err
		}
		total = doc.Float(raw, "totalSpentCredits")
	}
	if err := cursor.Err(); err != nil {
		return 0, err
	}
	return total, nil
}

// FindReceipts returns receipt documents sorted newest first.
func (s *MongoStore) FindReceipts(ctx context.Context, query ReceiptQuery) ([]ReceiptDocument, error) {
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return nil, err
	}
	filter := bson.M{
		"channelID": query.ChannelID, "customerId": query.CustomerID,
		"occurredAt": bson.M{"$gte": query.StartTimestamp, "$lt": query.EndTimestampExclusive},
		"expiresAt":  bson.M{"$gt": query.Now},
	}
	cursor, err := receipts.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	documents := make([]ReceiptDocument, 0)
	for cursor.Next(ctx) {
		var document ReceiptDocument
		if err := cursor.Decode(&document); err != nil {
			return nil, err
		}
		documents = append(documents, document)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return documents, nil
}

// AdjustRetention mirrors adjustAiUsageRetention.
func (s *MongoStore) AdjustRetention(ctx context.Context, channelIDs []string, tier Tier, days int, now time.Time) error {
	if len(channelIDs) == 0 {
		return nil
	}
	dashboards, err := s.collection(DashboardCollectionName)
	if err != nil {
		return err
	}
	if _, err := dashboards.DeleteMany(ctx, bson.M{"channelID": bson.M{"$in": channelIDs}}); err != nil {
		return err
	}
	ledger, err := s.collection(LedgerStateCollectionName)
	if err != nil {
		return err
	}
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	if _, err := ledger.UpdateMany(ctx, bson.M{"channelID": bson.M{"$in": channelIDs}},
		bson.M{"$max": bson.M{"coverageStart": cutoff}}); err != nil {
		return err
	}
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return err
	}
	if _, err := receipts.UpdateMany(ctx, bson.M{"channelID": bson.M{"$in": channelIDs}}, bson.A{
		bson.M{"$set": bson.M{
			"retentionTier": string(tier),
			"expiresAt":     bson.M{"$dateAdd": bson.M{"startDate": "$occurredAt", "unit": "day", "amount": days}},
		}},
	}); err != nil {
		return err
	}
	daily, err := s.collection(DailyCollectionName)
	if err != nil {
		return err
	}
	if _, err := daily.UpdateMany(ctx, bson.M{"channelID": bson.M{"$in": channelIDs}}, bson.A{
		bson.M{"$set": bson.M{
			"retentionTier": string(tier),
			"expiresAt":     bson.M{"$dateAdd": bson.M{"startDate": "$dayStart", "unit": "day", "amount": days + 1}},
		}},
	}); err != nil {
		return err
	}
	if _, err := receipts.DeleteMany(ctx, bson.M{"channelID": bson.M{"$in": channelIDs}, "expiresAt": bson.M{"$lte": now}}); err != nil {
		return err
	}
	if _, err := daily.DeleteMany(ctx, bson.M{"channelID": bson.M{"$in": channelIDs}, "expiresAt": bson.M{"$lte": now}}); err != nil {
		return err
	}
	return nil
}

// AggregateDashboard mirrors aggregateRows in ai_usage_dashboard.ts.
func (s *MongoStore) AggregateDashboard(ctx context.Context, filter DashboardAggregateFilter) ([]DailyAggregateRow, error) {
	receipts, err := s.collection(ReceiptCollectionName)
	if err != nil {
		return nil, err
	}
	usageCondition := bson.M{"$and": bson.A{bson.M{"$gt": bson.A{"$credits", 0}}, bson.M{"$ne": bson.A{"$entryKind", "adjustment"}}}}
	pipeline := bson.A{
		bson.M{"$match": bson.M{
			"channelID": filter.ChannelID, "customerId": filter.CustomerID,
			"occurredAt": bson.M{"$gte": filter.Start, "$lt": filter.End},
			"expiresAt":  bson.M{"$gt": filter.Now},
		}},
		bson.M{"$group": bson.M{
			"_id": bson.M{
				"date":     bson.M{"$dateToString": bson.M{"date": "$occurredAt", "format": "%Y-%m-%d", "timezone": filter.TimeZone}},
				"category": "$category", "kind": "$entryKind",
				"adjustmentType": bson.M{"$ifNull": bson.A{"$adjustmentType", "other"}},
			},
			"spent":       bson.M{"$sum": bson.M{"$cond": bson.A{usageCondition, "$credits", 0}}},
			"granted":     bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$lt": bson.A{"$credits", 0}}, bson.M{"$multiply": bson.A{"$credits", -1}}, 0}}},
			"debited":     bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$and": bson.A{bson.M{"$gt": bson.A{"$credits", 0}}, bson.M{"$eq": bson.A{"$entryKind", "adjustment"}}}}, "$credits", 0}}},
			"count":       bson.M{"$sum": bson.M{"$cond": bson.A{usageCondition, 1, 0}}},
			"adjustments": bson.M{"$sum": bson.M{"$cond": bson.A{bson.M{"$or": bson.A{bson.M{"$eq": bson.A{"$entryKind", "adjustment"}}, bson.M{"$lt": bson.A{"$credits", 0}}}}, 1, 0}}},
		}},
	}
	cursor, err := receipts.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	rows := make([]DailyAggregateRow, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		idDoc := doc.Map(raw, "_id")
		rows = append(rows, DailyAggregateRow{
			Date: doc.String(idDoc, "date"), Category: doc.String(idDoc, "category"),
			EntryKind: doc.String(idDoc, "kind"), AdjustmentType: doc.String(idDoc, "adjustmentType"),
			Spent: doc.Float(raw, "spent"), Granted: doc.Float(raw, "granted"),
			Debited: doc.Float(raw, "debited"), Count: doc.Float(raw, "count"),
			Adjustments: doc.Float(raw, "adjustments"),
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return rows, nil
}

// FindDashboardByKey returns the cached dashboard or nil.
func (s *MongoStore) FindDashboardByKey(ctx context.Context, key string) (*DashboardDocument, error) {
	dashboards, err := s.collection(DashboardCollectionName)
	if err != nil {
		return nil, err
	}
	var document DashboardDocument
	err = dashboards.FindOne(ctx, bson.M{"key": key}).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &document, nil
}

// SaveDashboard implements the upsert in getAiUsageDashboard.
func (s *MongoStore) SaveDashboard(ctx context.Context, document DashboardDocument) error {
	dashboards, err := s.collection(DashboardCollectionName)
	if err != nil {
		return err
	}
	setFields := bson.M{
		"key": document.Key, "channelID": document.ChannelID, "customerId": document.CustomerID,
		"planTier": document.PlanTier, "request": document.Request, "data": document.Data,
		"dirty": document.Dirty, "refreshedAt": document.RefreshedAt, "expiresAt": document.ExpiresAt,
		"updated_at": document.UpdatedAt,
	}
	update := bson.M{"$set": setFields}
	if !document.CreatedAt.IsZero() {
		update["$setOnInsert"] = bson.M{"created_at": document.CreatedAt}
	}
	_, err = dashboards.UpdateOne(ctx, bson.M{"key": document.Key}, update, options.UpdateOne().SetUpsert(true))
	return err
}

// FindOpenDashboards mirrors the refreshAiUsageDashboards query.
func (s *MongoStore) FindOpenDashboards(ctx context.Context, now time.Time, limit int) ([]DashboardDocument, error) {
	dashboards, err := s.collection(DashboardCollectionName)
	if err != nil {
		return nil, err
	}
	filter := bson.M{
		"expiresAt": bson.M{"$gt": now},
		"$or": bson.A{
			bson.M{"dirty": true},
			bson.M{"refreshedAt": bson.M{"$lte": now.Add(-60 * time.Second)}},
		},
	}
	cursor, err := dashboards.Find(ctx, filter, options.Find().
		SetSort(bson.D{{Key: "refreshedAt", Value: 1}}).
		SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	documents := make([]DashboardDocument, 0)
	for cursor.Next(ctx) {
		var document DashboardDocument
		if err := cursor.Decode(&document); err != nil {
			return nil, err
		}
		documents = append(documents, document)
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return documents, nil
}

// UpdateDashboardData stores refreshed data by _id.
func (s *MongoStore) UpdateDashboardData(ctx context.Context, id any, data DashboardData, refreshedAt time.Time) error {
	dashboards, err := s.collection(DashboardCollectionName)
	if err != nil {
		return err
	}
	_, err = dashboards.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{
		"data": data, "dirty": false, "refreshedAt": refreshedAt, "updated_at": refreshedAt,
	}})
	return err
}
