package usage

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/core"
	"dimacron/internal/doc"
)

// Ledger owns the Mongo receipt ledger, its daily rollups and derived
// dashboards. Every write holds the channel and customer lock.
type Ledger struct {
	DB    *mongo.Database
	Cache Cache
	Clock core.Clock
}

// NewLedger shares one process database and cache client.
func NewLedger(db *mongo.Database, cache Cache, clock core.Clock) *Ledger {
	return &Ledger{DB: db, Cache: cache, Clock: clock}
}

func (l *Ledger) now() time.Time { return doc.JSTime(l.Clock.Now()) }

func (l *Ledger) coll(name string) *mongo.Collection { return l.DB.Collection(name) }

// Persist results.
const (
	Inserted  = "inserted"
	Duplicate = "duplicate"
	Expired   = "expired"
)

func (l *Ledger) markDashboardsDirty(ctx context.Context, channelID, customerID string) error {
	_, err := l.coll(DashboardsCollection).UpdateMany(ctx,
		bson.D{{Key: "channelID", Value: channelID}, {Key: "customerId", Value: customerID}, {Key: "dirty", Value: bson.M{"$ne": true}}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "dirty", Value: true}}}})
	return err
}

// enrichmentFields are filled only where a stored receipt still lacks them.
var enrichmentFields = []string{"actorId", "actorLogin", "actorName", "voice", "model", "costUsd", "discount", "listCredits"}

// enrichmentPipeline is fillReceiptEnrichment's update; nil when empty. Every
// value is wrapped in $literal so it is data, never an expression.
func enrichmentPipeline(document bson.D, receiptSource *string, now time.Time) bson.A {
	fill := bson.D{}
	if receiptSource != nil && *receiptSource != "" {
		fill = append(fill, bson.E{Key: "source", Value: bson.D{{Key: "$literal", Value: *receiptSource}}})
	}
	for _, field := range enrichmentFields {
		if value := doc.Get(document, field); value != nil {
			fill = append(fill, bson.E{Key: field, Value: bson.D{{Key: "$ifNull", Value: bson.A{"$" + field, bson.D{{Key: "$literal", Value: value}}}}}})
		}
	}
	if len(fill) == 0 {
		return nil
	}
	// Mongoose appends the updated_at stage to pipeline updates.
	return bson.A{bson.D{{Key: "$set", Value: fill}}, bson.D{{Key: "$set", Value: bson.D{{Key: "updated_at", Value: now}}}}}
}

// BackfillInput is the input of backfillAiUsageLedger.
type BackfillInput struct {
	ChannelID, CustomerID string
	PlanTier              string
	CoverageStart         time.Time
	RebuildStart          time.Time // zero means CoverageStart
	Transactions          []Transaction
	Now                   time.Time
}

const receiptBatchSize = 500

// backfillModels is the bulk write of one backfill batch: Polar history is
// inserted once and keeps what a live receipt recorded, and Polar's source
// fills receipts stored before sources were recorded.
func backfillModels(receipts []QueuedReceipt, planTier string, now time.Time) ([]mongo.WriteModel, error) {
	token := NewUUID()
	models := make([]mongo.WriteModel, 0, 2*len(receipts))
	for _, receipt := range receipts {
		filter := receiptFilter(receipt)
		document, adjustment, _, err := receiptDocument(receipt, planTier)
		if err != nil {
			return nil, err
		}
		insert := pendingInsert(withoutKey(document, "adjustmentType"), token, doc.Time(document, "occurredAt").Format(time.DateOnly), now)
		models = append(models, mongo.NewUpdateOneModel().SetFilter(filter).SetUpsert(true).SetUpdate(bson.D{
			{Key: "$setOnInsert", Value: insert},
			{Key: "$set", Value: bson.D{{Key: "adjustmentType", Value: adjustment}, {Key: "updated_at", Value: now}}},
		}))
		if source := doc.Get(document, "source"); source != nil {
			models = append(models, mongo.NewUpdateOneModel().
				SetFilter(append(append(bson.D{}, filter...), bson.E{Key: "source", Value: nil})).
				SetUpdate(bson.D{
					{Key: "$set", Value: bson.D{{Key: "source", Value: source}, {Key: "updated_at", Value: now}}},
					{Key: "$setOnInsert", Value: bson.D{{Key: "created_at", Value: now}}},
				}))
		}
	}
	return models, nil
}

// Backfill is backfillAiUsageLedger: it writes Polar history inside the
// retention floor, rebuilds the affected daily rollups and advances the
// ledger state (coverage only ever moves earlier).
func (l *Ledger) Backfill(ctx context.Context, in BackfillInput) error {
	_, err := WithLock(ctx, l.Cache, l.Clock, in.ChannelID, in.CustomerID, func(ctx context.Context) (struct{}, error) {
		// The history fetch runs outside the lease. A new customer or plan
		// requires a fresh window before we can advance coverage.
		owner, err := FindChannelUser(ctx, l.DB, in.ChannelID)
		if err != nil {
			return struct{}{}, err
		}
		if owner == nil || owner.CustomerID != in.CustomerID || ValidTier(owner.PlanTier) != ValidTier(in.PlanTier) {
			return struct{}{}, errors.New("AI usage owner or plan changed during backfill")
		}
		if err := l.markDashboardsDirty(ctx, in.ChannelID, in.CustomerID); err != nil {
			return struct{}{}, err
		}
		planTier := ValidTier(in.PlanTier)
		now := in.Now
		if now.IsZero() {
			now = l.now()
		}
		now = doc.JSTime(now)
		floor := now.UnixMilli() - int64(RetentionDays(planTier))*dayMS
		days := make(map[time.Time]struct{})
		rebuildStart := in.RebuildStart
		if rebuildStart.IsZero() {
			rebuildStart = in.CoverageStart
		}
		// Include dates missing both markers and summaries after a legacy crash.
		// Even the longest plan cannot retain a receipt older than this.
		first := now.AddDate(0, 0, -RetentionDays(TierPro))
		if rebuildStart.After(first) {
			first = rebuildStart
		}
		for day := utcDayStart(first); !day.After(now); day = day.AddDate(0, 0, 1) {
			days[day] = struct{}{}
		}
		receipts := make([]QueuedReceipt, 0, len(in.Transactions))
		for _, transaction := range in.Transactions {
			at, ok := ParseDate(transaction.OccurredAt)
			if ok && at.UnixMilli() >= floor {
				days[utcDayStart(at)] = struct{}{}
				receipts = append(receipts, QueuedReceipt{Transaction: transaction, ChannelID: in.ChannelID, CustomerID: in.CustomerID})
			}
		}
		for batch := range slices.Chunk(receipts, receiptBatchSize) {
			writeNow := l.now()
			models, err := backfillModels(batch, planTier, writeNow)
			if err != nil {
				return struct{}{}, err
			}
			res, err := l.coll(ReceiptsCollection).BulkWrite(ctx, models, options.BulkWrite().SetOrdered(true))
			if err != nil {
				return struct{}{}, err
			}
			if res.UpsertedCount < int64(len(batch)) {
				ids := make([]string, len(batch))
				for i, r := range batch {
					ids[i] = r.ID
				}
				stored, err := l.storedDays(ctx, in.ChannelID, in.CustomerID, ids)
				if err != nil {
					return struct{}{}, err
				}
				for _, day := range stored {
					days[day] = struct{}{}
				}
			}
		}
		// Share the indexed header and marker reads across historical days.
		// Each scan and publication remains guarded by its own revision.
		dates := slices.SortedFunc(maps.Keys(days), time.Time.Compare)
		for batch := range slices.Chunk(dates, receiptBatchSize) {
			snapshots := make(map[string]*dayWrite, len(batch))
			for _, day := range batch {
				snapshots[day.Format(time.DateOnly)] = &dayWrite{start: day}
			}
			if err := l.readDays(ctx, in.ChannelID, in.CustomerID, snapshots); err != nil {
				return struct{}{}, err
			}
			for _, day := range batch {
				date := day.Format(time.DateOnly)
				if err := l.publishDay(ctx, in.ChannelID, in.CustomerID, planTier, date, snapshots[date], "", false); err != nil {
					return struct{}{}, err
				}
			}
		}
		writeNow := l.now()
		_, err = l.coll(LedgerStatesCollection).UpdateOne(ctx,
			bson.D{{Key: "channelID", Value: in.ChannelID}, {Key: "customerId", Value: in.CustomerID}},
			bson.D{
				{Key: "$min", Value: bson.D{{Key: "coverageStart", Value: doc.JSTime(in.CoverageStart)}}},
				{Key: "$set", Value: bson.D{{Key: "backfilledAt", Value: now}, {Key: "reportVersion", Value: int32(ReportVersion)}, {Key: "updated_at", Value: writeNow}}},
				{Key: "$setOnInsert", Value: bson.D{{Key: "channelID", Value: in.ChannelID}, {Key: "customerId", Value: in.CustomerID}, {Key: "created_at", Value: writeNow}}},
			}, options.UpdateOne().SetUpsert(true))
		return struct{}{}, err
	})
	return err
}

// DailyGroup is one $group row of the daily rebuild aggregation.
type DailyGroup struct {
	ID struct {
		Date     string `bson:"date"`
		Category any    `bson:"category"`
	} `bson:"_id"`
	Spent     float64   `bson:"spent"`
	Granted   float64   `bson:"granted"`
	Debited   float64   `bson:"debited"`
	Count     float64   `bson:"count"`
	ExpiresAt time.Time `bson:"expiresAt"`
}

// DailyRow is one stored ai_usage_dailies document before insertion.
type DailyRow struct {
	Date                                  string
	SpentCredits, GrantedCredits, Debited float64
	TransactionCount                      float64
	Categories                            Object // category -> {credits, transactionCount}
	ExpiresAt                             time.Time
}

func usageCondition() bson.D {
	return bson.D{{Key: "$and", Value: bson.A{
		bson.D{{Key: "$gt", Value: bson.A{"$credits", int32(0)}}},
		bson.D{{Key: "$ne", Value: bson.A{"$entryKind", "adjustment"}}},
	}}}
}

func grantedSum() bson.D {
	return bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{
		bson.D{{Key: "$lt", Value: bson.A{"$credits", int32(0)}}},
		bson.D{{Key: "$multiply", Value: bson.A{"$credits", int32(-1)}}}, int32(0)}}}}}
}

func debitedSum() bson.D {
	return bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{
		bson.D{{Key: "$and", Value: bson.A{
			bson.D{{Key: "$gt", Value: bson.A{"$credits", int32(0)}}},
			bson.D{{Key: "$eq", Value: bson.A{"$entryKind", "adjustment"}}},
		}}},
		"$credits", int32(0)}}}}}
}

func dateToString(timeZone string) bson.D {
	return bson.D{{Key: "$dateToString", Value: bson.D{{Key: "date", Value: "$occurredAt"}, {Key: "format", Value: "%Y-%m-%d"}, {Key: "timezone", Value: timeZone}}}}
}

// BuildDailyRows folds group rows into one row per day, in first-seen order.
func BuildDailyRows(groups []DailyGroup) []DailyRow {
	rows := []DailyRow{}
	index := map[string]int{}
	for _, group := range groups {
		i, ok := index[group.ID.Date]
		if !ok {
			i = len(rows)
			index[group.ID.Date] = i
			rows = append(rows, DailyRow{Date: group.ID.Date, Categories: Object{}, ExpiresAt: group.ExpiresAt})
		}
		row := &rows[i]
		row.SpentCredits += group.Spent
		row.GrantedCredits += group.Granted
		row.Debited += group.Debited
		row.TransactionCount += group.Count
		if group.ExpiresAt.After(row.ExpiresAt) {
			row.ExpiresAt = group.ExpiresAt
		}
		if group.Count != 0 && !math.IsNaN(group.Count) {
			row.Categories.Set(safeCategory(group.ID.Category), Object{{"credits", group.Spent}, {"transactionCount", group.Count}})
		}
	}
	return rows
}

func (r DailyRow) document(channelID, customerID, planTier string, now time.Time) (bson.D, error) {
	dayStart, ok := ParseDate(r.Date + "T00:00:00.000Z")
	if !ok {
		return nil, errInvalidTime
	}
	return bson.D{
		{Key: "_id", Value: bson.NewObjectID()},
		{Key: "channelID", Value: channelID},
		{Key: "customerId", Value: customerID},
		{Key: "date", Value: r.Date},
		{Key: "dayStart", Value: dayStart},
		{Key: "spentCredits", Value: doc.NumberValue(r.SpentCredits)},
		{Key: "grantedCredits", Value: doc.NumberValue(r.GrantedCredits)},
		{Key: "netConsumedCredits", Value: doc.NumberValue(r.SpentCredits + r.Debited - r.GrantedCredits)},
		{Key: "transactionCount", Value: doc.NumberValue(r.TransactionCount)},
		{Key: "categories", Value: toBSON(r.Categories)},
		{Key: "retentionTier", Value: planTier},
		{Key: "expiresAt", Value: r.ExpiresAt},
		{Key: "created_at", Value: now},
		{Key: "updated_at", Value: now},
		{Key: "__v", Value: int32(0)},
	}, nil
}

// LedgerState is one ai_usage_ledger_states document.
type LedgerState struct {
	CoverageStart time.Time
	BackfilledAt  time.Time
	ReportVersion float64
}

type ledgerStateDoc struct {
	CoverageStart *time.Time `bson:"coverageStart"`
	BackfilledAt  *time.Time `bson:"backfilledAt"`
	ReportVersion any        `bson:"reportVersion"`
}

// State is getAiUsageLedgerState; nil when the channel was never synced.
func (l *Ledger) State(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
	var document ledgerStateDoc
	err := l.coll(LedgerStatesCollection).FindOne(ctx,
		bson.D{{Key: "channelID", Value: channelID}, {Key: "customerId", Value: customerID}},
		options.FindOne().SetProjection(bson.D{{Key: "coverageStart", Value: 1}, {Key: "backfilledAt", Value: 1}, {Key: "reportVersion", Value: 1}}),
	).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if document.CoverageStart == nil || document.BackfilledAt == nil {
		return nil, errors.New("malformed AI usage ledger state")
	}
	version, _ := numberOf(document.ReportVersion)
	if math.IsNaN(version) {
		version = 0
	}
	return &LedgerState{CoverageStart: doc.JSTime(*document.CoverageStart), BackfilledAt: doc.JSTime(*document.BackfilledAt), ReportVersion: version}, nil
}

// LedgerStatus is AiUsageLedgerStatus.
type LedgerStatus struct {
	Status                 string // ready or pending
	CoverageStart          *string
	LastSyncedAt           *string
	RequestedCoverageStart string
}

// Status is getAiUsageLedgerStatus.
func (l *Ledger) Status(ctx context.Context, channelID, customerID string, startsAt time.Time) (LedgerStatus, error) {
	state, err := l.State(ctx, channelID, customerID)
	if err != nil {
		return LedgerStatus{}, err
	}
	status := LedgerStatus{Status: "pending", RequestedCoverageStart: ISO(startsAt)}
	if state != nil {
		status.CoverageStart, status.LastSyncedAt = strPtr(ISO(state.CoverageStart)), strPtr(ISO(state.BackfilledAt))
		if !state.CoverageStart.After(startsAt) && state.ReportVersion >= ReportVersion {
			status.Status = "ready"
		}
	}
	return status, nil
}

// HasCoverage is hasAiUsageLedgerCoverage.
func (l *Ledger) HasCoverage(ctx context.Context, channelID, customerID string, startsAt time.Time) (bool, error) {
	err := l.coll(LedgerStatesCollection).FindOne(ctx, bson.D{
		{Key: "channelID", Value: channelID}, {Key: "customerId", Value: customerID},
		{Key: "coverageStart", Value: bson.D{{Key: "$lte", Value: doc.JSTime(startsAt)}}},
		{Key: "reportVersion", Value: bson.D{{Key: "$gte", Value: int32(ReportVersion)}}},
	}, options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

// PacingHistory is AiUsagePacingHistory; the optional fields are nil when the
// history came from daily rollups.
type PacingHistory struct {
	AverageDailyCredits, TotalSpentCredits, DayCount float64
	From, To                                         string
	ActiveDayCount, CoefficientOfVariation           *float64
	RecentAverageDailyCredits, RecentDayCount        *float64
}

func (h *PacingHistory) object() any {
	if h == nil {
		return nil
	}
	o := Object{{"averageDailyCredits", h.AverageDailyCredits}, {"totalSpentCredits", h.TotalSpentCredits}, {"dayCount", h.DayCount}, {"from", h.From}, {"to", h.To}}
	for _, f := range []struct {
		key string
		v   *float64
	}{{"activeDayCount", h.ActiveDayCount}, {"coefficientOfVariation", h.CoefficientOfVariation}, {"recentAverageDailyCredits", h.RecentAverageDailyCredits}, {"recentDayCount", h.RecentDayCount}} {
		if f.v != nil {
			o = append(o, Field{f.key, *f.v})
		}
	}
	return o
}

// LoadPacingHistory is loadAiUsagePacingHistory over the daily rollups; nil
// when the ledger does not yet cover the history window.
func (l *Ledger) LoadPacingHistory(ctx context.Context, channelID, customerID, planTier string, accountCreatedAt time.Time, now time.Time) (*PacingHistory, error) {
	if now.IsZero() {
		now = l.now()
	}
	now = doc.JSTime(now)
	retentionDays := RetentionDays(planTier)
	retentionStart := utcDayStart(now).AddDate(0, 0, -(retentionDays - 1))
	historyStart := retentionStart
	if !accountCreatedAt.IsZero() && accountCreatedAt.After(retentionStart) {
		historyStart = doc.JSTime(accountCreatedAt)
	}
	state, err := l.State(ctx, channelID, customerID)
	if err != nil || state == nil || state.CoverageStart.After(historyStart) {
		return nil, err
	}
	from, to := dayLabel(historyStart), dayLabel(now)
	cursor, err := l.coll(DailyCollection).Aggregate(ctx, bson.A{
		bson.D{{Key: "$match", Value: bson.D{
			{Key: "channelID", Value: channelID}, {Key: "customerId", Value: customerID},
			{Key: "date", Value: bson.D{{Key: "$gte", Value: from}, {Key: "$lte", Value: to}}},
			{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: now}}},
		}}},
		bson.D{{Key: "$group", Value: bson.D{{Key: "_id", Value: nil}, {Key: "totalSpentCredits", Value: bson.D{{Key: "$sum", Value: "$spentCredits"}}}}}},
	})
	if err != nil {
		return nil, err
	}
	var totals []struct {
		Total any `bson:"totalSpentCredits"`
	}
	if err := cursor.All(ctx, &totals); err != nil {
		return nil, err
	}
	total := 0.0
	if len(totals) > 0 {
		if n, ok := numberOf(totals[0].Total); ok && n != 0 && !math.IsNaN(n) {
			total = n
		}
	}
	total = math.Max(0, total)
	elapsed := math.Max(1, float64(now.Sub(historyStart).Milliseconds())/float64(dayMS))
	dayCount := math.Min(float64(retentionDays), elapsed)
	return &PacingHistory{AverageDailyCredits: total / dayCount, TotalSpentCredits: total, DayCount: dayCount, From: from, To: to}, nil
}

type receiptRecord struct {
	EntryID        string    `bson:"entryId"`
	RequestID      *string   `bson:"requestId"`
	OccurredAt     time.Time `bson:"occurredAt"`
	EntryKind      string    `bson:"entryKind"`
	Category       any       `bson:"category"`
	Operation      string    `bson:"operation"`
	Source         *string   `bson:"source"`
	AdjustmentType *string   `bson:"adjustmentType"`
	Provider       string    `bson:"provider"`
	Model          *string   `bson:"model"`
	Quantity       *float64  `bson:"quantity"`
	Unit           *string   `bson:"unit"`
	Credits        float64   `bson:"credits"`
	ResourceType   *string   `bson:"resourceType"`
	ResourceID     *string   `bson:"resourceId"`
	Itemized       bool      `bson:"itemized"`
	ActorID        *string   `bson:"actorId"`
	ActorLogin     *string   `bson:"actorLogin"`
	ActorName      *string   `bson:"actorName"`
	Voice          *string   `bson:"voice"`
	CostUSD        *float64  `bson:"costUsd"`
	Discount       any       `bson:"discount"`
	ListCredits    any       `bson:"listCredits"`
}

func (r receiptRecord) transaction(includeCost bool) Transaction {
	source := r.Source
	if source != nil && *source == "" {
		source = nil
	}
	adjustment := r.AdjustmentType
	if adjustment == nil || *adjustment == "" {
		adjustment = ClassifyAdjustment(AdjustmentInput{EntryKind: r.EntryKind, Operation: r.Operation, Source: ptrValue(r.Source), AdjustmentType: ptrValue(r.AdjustmentType)})
	}
	t := Transaction{
		ID: r.EntryID, RequestID: r.RequestID, OccurredAt: ISO(r.OccurredAt), EntryKind: r.EntryKind,
		Category: safeCategory(r.Category), Operation: r.Operation, Source: source, AdjustmentType: adjustment,
		Provider: r.Provider, Model: r.Model, Quantity: r.Quantity, Unit: r.Unit, Credits: r.Credits,
		ResourceType: r.ResourceType, ResourceID: r.ResourceID, Itemized: r.Itemized,
		ActorID: r.ActorID, ActorLogin: r.ActorLogin, ActorName: r.ActorName, Voice: r.Voice,
	}
	t.Discount, t.ListCredits = receiptDiscount(r.Discount, r.ListCredits, r.Credits)
	if includeCost {
		t.CostUSD = r.CostUSD
	}
	return t
}

// LoadTransactions is loadAiUsageLedgerTransactions: newest first. Provider
// cost is owner-only and returned only with includeCost.
func (l *Ledger) LoadTransactions(ctx context.Context, channelID, customerID string, window Window, includeCost bool) ([]Transaction, error) {
	cursor, err := l.coll(ReceiptsCollection).Find(ctx, bson.D{
		{Key: "channelID", Value: channelID}, {Key: "customerId", Value: customerID},
		{Key: "occurredAt", Value: bson.D{{Key: "$gte", Value: doc.JSTime(window.Start)}, {Key: "$lt", Value: doc.JSTime(window.End)}}},
		{Key: "expiresAt", Value: bson.D{{Key: "$gt", Value: l.now()}}},
	}, options.Find().SetSort(bson.D{{Key: "occurredAt", Value: -1}, {Key: "entryId", Value: -1}}))
	if err != nil {
		return nil, err
	}
	var records []receiptRecord
	if err := cursor.All(ctx, &records); err != nil {
		return nil, err
	}
	out := make([]Transaction, len(records))
	for i, record := range records {
		out[i] = record.transaction(includeCost)
	}
	return out, nil
}

// BumpGeneration invalidates the channel's cached usage reads.
func BumpGeneration(ctx context.Context, cache Cache, channelID string) error {
	return cache.Incr(ctx, GenerationKey(channelID)).Err()
}
