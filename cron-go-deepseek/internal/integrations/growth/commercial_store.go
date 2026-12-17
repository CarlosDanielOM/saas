package growth

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"sync"
	"time"

	"dimacron/internal/collections"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// MongoDB adapters for the commercial sync. Importing this file opens nothing;
// callers open the store after the Mongo connection is configured.
//
// Read only: domain_events (topic domain, source polar-webhook),
// ai_usage_receipts, users and growth_delivery_preferences.
// Written: only growth_commercial_state, one document per source holding the
// first-run cutoff, cursors, counters and delivery status.

const (
	commercialJournalCollection = collections.DomainEvents
	commercialReceiptCollection = "ai_usage_receipts"
	commercialUsersCollection   = "users"
	commercialGatesCollection   = "growth_delivery_preferences"

	commercialReadTimeoutMs      = int64(5_000)
	commercialCountTimeoutMs     = int64(1_500)
	commercialHealthTimeoutMs    = int64(1_500)
	commercialScanWriteTimeoutMs = int64(3_000)
	commercialGateReadTimeoutMs  = int64(2_000)
	commercialOwnerCacheDefault  = int64(60_000)
)

var commercialTotalsKeyPattern = regexp.MustCompile(`^[a-z_]{1,40}$`)

type commercialStoreHealth struct {
	Rejected int64
	Unowned  int64
	Vetoed   int64
	Invalid  int64
	Accepted int64
	Failures int64
	Halted   bool
}

type commercialOwnerCacheEntry struct {
	owner *commercialOwner
	until int64
}

type commercialMongoStore struct {
	db           *mongo.Database
	state        *mongo.Collection
	stateDurable *mongo.Collection
	journal      *mongo.Collection
	receipts     *mongo.Collection
	users        *mongo.Collection
	gates        *mongo.Collection
	now          func() time.Time
	ownerCacheMs int64
	ownerCacheMu sync.Mutex
	ownerCache   map[string]commercialOwnerCacheEntry
}

func commercialOpenStore(ctx context.Context, env *platform.Env, now func() time.Time, ownerCacheMs *int64) (*commercialMongoStore, error) {
	if env == nil || env.Mongo == nil {
		return nil, newGrowthError("growth database unavailable")
	}
	db, err := env.Mongo.Database(ctx, "growth-commercial")
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, newGrowthError("growth database unavailable")
	}
	if now == nil {
		if env != nil && env.Clock != nil {
			now = env.Clock.Now
		} else {
			now = time.Now
		}
	}
	cacheMs := commercialOwnerCacheDefault
	if ownerCacheMs != nil {
		cacheMs = *ownerCacheMs
	}
	journal := true
	durableOpts := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &journal})
	return &commercialMongoStore{
		db:           db,
		state:        db.Collection(commercialStateCollection),
		stateDurable: db.Collection(commercialStateCollection, durableOpts),
		journal:      db.Collection(commercialJournalCollection),
		receipts:     db.Collection(commercialReceiptCollection),
		users:        db.Collection(commercialUsersCollection),
		gates:        db.Collection(commercialGatesCollection),
		now:          now,
		ownerCacheMs: cacheMs,
		ownerCache:   map[string]commercialOwnerCacheEntry{},
	}, nil
}

func (s *commercialMongoStore) nowMs() int64 { return s.now().UnixMilli() }

func (s *commercialMongoStore) nowTime() time.Time {
	return time.UnixMilli(s.nowMs()).UTC()
}

func commercialIncrements(totals map[string]int64) bson.M {
	inc := bson.M{}
	for name, value := range totals {
		if !commercialTotalsKeyPattern.MatchString(name) || value <= 0 {
			continue
		}
		if value > 9007199254740991 {
			continue
		}
		inc["totals."+name] = value
	}
	return inc
}

// --- state -----------------------------------------------------------------

func (s *commercialMongoStore) Open(ctx context.Context, source string, cutoff commercialCutoff) (commercialLaneState, error) {
	at := s.nowTime()
	fresh := bson.M{
		"cutoff_at":  cutoff.At,
		"cursor":     cutoff.ID,
		"trail":      cutoff.ID,
		"created_at": at,
		"updated_at": at,
		"failures":   int64(0),
		"halted":     false,
	}
	var document bson.M
	err := s.stateDurable.FindOneAndUpdate(ctx,
		bson.M{"_id": source},
		bson.M{"$setOnInsert": fresh},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After),
	).Decode(&document)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			document = nil
			err = s.state.FindOne(ctx, bson.M{"_id": source}).Decode(&document)
			if errors.Is(err, mongo.ErrNoDocuments) {
				return commercialLaneState{}, newGrowthError("commercial state unavailable")
			}
		}
		if err != nil {
			return commercialLaneState{}, err
		}
	}
	if document == nil {
		return commercialLaneState{}, newGrowthError("commercial state unavailable")
	}
	cutoffAt := doc.Time(document, "cutoff_at")
	return commercialLaneState{
		Cursor:   doc.String(document, "cursor"),
		Trail:    doc.String(document, "trail"),
		CutoffAt: cutoffAt,
	}, nil
}

func (s *commercialMongoStore) Advance(ctx context.Context, source, lane, from, to string, totals map[string]int64) (bool, error) {
	filter := bson.M{"_id": source}
	if lane == commercialLaneCursor {
		filter["cursor"] = from
	} else {
		filter["trail"] = from
	}
	set := bson.M{
		lane:         to,
		"updated_at": s.nowTime(),
	}
	update := bson.M{"$set": set}
	inc := commercialIncrements(totals)
	if len(inc) > 0 {
		update["$inc"] = inc
	}
	result, err := s.stateDurable.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.MatchedCount == 1, nil
}

func (s *commercialMongoStore) Note(ctx context.Context, source string, totals map[string]int64, status *commercialDeliveryStatus) error {
	inc := commercialIncrements(totals)
	set := bson.M{"updated_at": s.nowTime()}
	if status != nil {
		set["failures"] = status.Failures
		var lastError any
		if status.LastError != nil {
			lastError = *status.LastError
		}
		set["last_error"] = lastError
		set["halted"] = status.Halted
		if status.Failures == 0 && !status.Halted {
			set["last_ok_at"] = s.nowTime()
		}
	}
	if len(inc) == 0 && status == nil {
		return nil
	}
	update := bson.M{"$set": set}
	if len(inc) > 0 {
		update["$inc"] = inc
	}
	_, err := s.state.UpdateOne(ctx, bson.M{"_id": source}, update)
	return err
}

func (s *commercialMongoStore) Scanned(ctx context.Context, source string, at, through time.Time) error {
	writeCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialScanWriteTimeoutMs)*time.Millisecond)
	defer cancel()
	_, err := s.state.UpdateOne(writeCtx, bson.M{"_id": source}, bson.M{
		"$set": bson.M{"last_scan_at": at.UTC(), "scanned_through": through.UTC()},
	})
	return err
}

func commercialHealthNumber(v any) int64 {
	if v == nil {
		return 0
	}
	f, ok := commercialFiniteNumber(v)
	if !ok || f <= 0 {
		return 0
	}
	if f > 9007199254740991 {
		return 9007199254740991
	}
	return int64(math.Floor(f))
}

func (s *commercialMongoStore) Health(ctx context.Context) (commercialStoreHealth, error) {
	readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialHealthTimeoutMs)*time.Millisecond)
	defer cancel()
	cursor, err := s.state.Find(readCtx,
		bson.M{"_id": bson.M{"$in": []string{commercialSourcePolar, commercialSourceUsage}}},
		options.Find().SetProjection(bson.M{"_id": 1, "totals": 1, "failures": 1, "halted": 1}),
	)
	if err != nil {
		return commercialStoreHealth{}, err
	}
	defer cursor.Close(ctx)
	var documents []bson.M
	if err := cursor.All(readCtx, &documents); err != nil {
		return commercialStoreHealth{}, err
	}
	sum := func(name string) int64 {
		var total int64
		for _, document := range documents {
			total += commercialHealthNumber(commercialNumericDocValue(doc.Get(document, "totals", name)))
		}
		return total
	}
	health := commercialStoreHealth{
		Rejected: sum("rejected"),
		Unowned:  sum("skip_unowned"),
		Vetoed:   sum("skip_vetoed"),
		Invalid:  sum("skip_invalid"),
		Accepted: sum("accepted"),
	}
	for _, document := range documents {
		failures := commercialHealthNumber(document["failures"])
		if failures > health.Failures {
			health.Failures = failures
		}
		if document["halted"] == true {
			health.Halted = true
		}
	}
	return health, nil
}

func commercialNumericDocValue(v any) any {
	switch n := v.(type) {
	case int:
		return int64(n)
	case int8:
		return int64(n)
	case int16:
		return int64(n)
	case int32:
		return int64(n)
	case uint:
		return uint64(n)
	case uint8:
		return int64(n)
	case uint16:
		return int64(n)
	case uint32:
		return uint64(n)
	default:
		return v
	}
}

// --- owners and vetoes -----------------------------------------------------

func commercialVetoKey(ref string) string {
	return growthGateKey(ref)
}

func commercialIDString(v any) string {
	switch id := v.(type) {
	case string:
		return id
	case bson.ObjectID:
		return id.Hex()
	case *bson.ObjectID:
		if id != nil {
			return id.Hex()
		}
		return ""
	case nil:
		return ""
	default:
		return fmt.Sprint(id)
	}
}

func commercialObjectID(v any) (bson.ObjectID, bool) {
	switch id := v.(type) {
	case bson.ObjectID:
		return id, true
	case *bson.ObjectID:
		if id != nil {
			return *id, true
		}
		return bson.ObjectID{}, false
	case string:
		parsed, err := bson.ObjectIDFromHex(id)
		return parsed, err == nil
	default:
		return bson.ObjectID{}, false
	}
}

func commercialOwnerFromUser(user bson.M) *commercialOwner {
	id := commercialIDString(user["_id"])
	plan := "unknown"
	if tier, ok := user["plan_tier"].(string); ok {
		switch tier {
		case "free", "premium", "pro":
			plan = tier
		}
	}
	return &commercialOwner{ID: id, Plan: plan}
}

func commercialUniqueStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func (s *commercialMongoStore) Resolve(ctx context.Context, keys []commercialOwnerKey) (map[string]*commercialOwner, error) {
	out := map[string]*commercialOwner{}
	at := s.nowMs()
	s.ownerCacheMu.Lock()
	var misses []commercialOwnerKey
	for _, key := range keys {
		id := commercialOwnerKeyID(key)
		if entry, ok := s.ownerCache[id]; ok && entry.until > at {
			out[id] = entry.owner
		} else {
			misses = append(misses, key)
		}
	}
	s.ownerCacheMu.Unlock()

	var customers []commercialOwnerKey
	var channels []commercialOwnerKey
	for _, key := range misses {
		if key.Kind == "customer" {
			customers = append(customers, key)
		} else if key.Kind == "channel" {
			channels = append(channels, key)
		} else {
			out[commercialOwnerKeyID(key)] = nil
		}
	}

	readTimeout := time.Duration(commercialReadTimeoutMs) * time.Millisecond

	if len(customers) > 0 {
		customerIDs := make([]string, 0, len(customers))
		ownerIDs := make([]string, 0, len(customers))
		for _, key := range customers {
			customerIDs = append(customerIDs, key.CustomerID)
			if key.OwnerUserID != "" {
				ownerIDs = append(ownerIDs, key.OwnerUserID)
			}
		}
		customerIDs = commercialUniqueStrings(customerIDs)
		ownerIDs = commercialUniqueStrings(ownerIDs)
		or := bson.A{bson.M{"polar_sh_customer_id": bson.M{"$in": customerIDs}}}
		if len(ownerIDs) > 0 {
			objectIDs := make([]bson.ObjectID, 0, len(ownerIDs))
			for _, ownerID := range ownerIDs {
				if oid, ok := commercialObjectID(ownerID); ok {
					objectIDs = append(objectIDs, oid)
				}
			}
			or = append(or, bson.M{"_id": bson.M{"$in": objectIDs}})
		}
		readCtx, cancel := context.WithTimeout(ctx, readTimeout)
		cursor, err := s.users.Find(readCtx,
			bson.M{"$or": or},
			options.Find().SetProjection(bson.M{"_id": 1, "polar_sh_customer_id": 1, "plan_tier": 1}),
		)
		if err != nil {
			cancel()
			return nil, err
		}
		var users []bson.M
		err = cursor.All(readCtx, &users)
		cursor.Close(ctx)
		cancel()
		if err != nil {
			return nil, err
		}
		for _, key := range customers {
			var linked []bson.M
			for _, user := range users {
				if customer, ok := user["polar_sh_customer_id"].(string); ok && customer == key.CustomerID {
					linked = append(linked, user)
				}
			}
			var owner *commercialOwner
			if len(linked) <= 1 {
				if key.OwnerUserID != "" {
					var user bson.M
					for _, candidate := range users {
						if commercialIDString(candidate["_id"]) == key.OwnerUserID {
							user = candidate
							break
						}
					}
					if user != nil && (len(linked) == 0 || commercialIDString(linked[0]["_id"]) == key.OwnerUserID) {
						rawCustomer, hasCustomer := user["polar_sh_customer_id"]
						customerText, customerIsString := rawCustomer.(string)
						unlinked := !hasCustomer || rawCustomer == nil || (customerIsString && customerText == "")
						if unlinked || (customerIsString && customerText == key.CustomerID) {
							owner = commercialOwnerFromUser(user)
						}
					}
				} else if len(linked) == 1 {
					owner = commercialOwnerFromUser(linked[0])
				}
			}
			out[commercialOwnerKeyID(key)] = owner
		}
	}

	if len(channels) > 0 {
		channelIDs := make([]string, 0, len(channels))
		for _, key := range channels {
			channelIDs = append(channelIDs, key.ChannelID)
		}
		channelIDs = commercialUniqueStrings(channelIDs)
		readCtx, cancel := context.WithTimeout(ctx, readTimeout)
		cursor, err := s.users.Find(readCtx,
			bson.M{"accounts": bson.M{"$elemMatch": bson.M{
				"type":         "twitch",
				"id":           bson.M{"$in": channelIDs},
				"account_role": bson.M{"$ne": "bot"},
			}}},
			options.Find().SetProjection(bson.M{
				"_id": 1, "polar_sh_customer_id": 1, "plan_tier": 1,
				"accounts.type": 1, "accounts.id": 1, "accounts.account_role": 1,
			}),
		)
		if err != nil {
			cancel()
			return nil, err
		}
		var users []bson.M
		err = cursor.All(readCtx, &users)
		cursor.Close(ctx)
		cancel()
		if err != nil {
			return nil, err
		}
		for _, key := range channels {
			var candidates []bson.M
			for _, user := range users {
				for _, rawAccount := range doc.Array(user, "accounts") {
					account, ok := commercialRecord(rawAccount)
					if !ok {
						continue
					}
					accountType, _ := account["type"].(string)
					accountID, _ := account["id"].(string)
					role, roleIsString := account["account_role"].(string)
					if accountType == "twitch" && accountID == key.ChannelID && (!roleIsString || role != "bot") {
						candidates = append(candidates, user)
						break
					}
				}
			}
			var owner *commercialOwner
			if len(candidates) == 1 {
				customer, ok := candidates[0]["polar_sh_customer_id"].(string)
				if ok && customer == key.CustomerID {
					owner = commercialOwnerFromUser(candidates[0])
				}
			}
			out[commercialOwnerKeyID(key)] = owner
		}
	}

	s.ownerCacheMu.Lock()
	if len(s.ownerCache) > 10_000 {
		s.ownerCache = map[string]commercialOwnerCacheEntry{}
	}
	for _, key := range misses {
		id := commercialOwnerKeyID(key)
		s.ownerCache[id] = commercialOwnerCacheEntry{owner: out[id], until: at + s.ownerCacheMs}
	}
	s.ownerCacheMu.Unlock()
	return out, nil
}

func (s *commercialMongoStore) Vetoed(ctx context.Context, refs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(refs) == 0 {
		return out, nil
	}
	byKey := map[string]string{}
	keys := make([]string, 0, len(refs))
	for _, ref := range refs {
		key := commercialVetoKey(ref)
		if _, exists := byKey[key]; !exists {
			byKey[key] = ref
			keys = append(keys, key)
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialGateReadTimeoutMs)*time.Millisecond)
	defer cancel()
	cursor, err := s.gates.Find(readCtx,
		bson.M{"_id": bson.M{"$in": keys}, "blocked": true},
		options.Find().SetProjection(bson.M{"_id": 1}),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var documents []bson.M
	if err := cursor.All(readCtx, &documents); err != nil {
		return nil, err
	}
	for _, document := range documents {
		id := commercialIDString(document["_id"])
		if ref, ok := byKey[id]; ok {
			out[ref] = true
		}
	}
	return out, nil
}

// --- sources ---------------------------------------------------------------

type commercialPolarHead struct {
	oid bson.ObjectID
	id  string
	typ string
}

func (s *commercialMongoStore) findPolarHeads(ctx context.Context, filter bson.M, limit int, sortAsc bool) ([]commercialPolarHead, error) {
	readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialReadTimeoutMs)*time.Millisecond)
	defer cancel()
	opts := options.Find().SetProjection(bson.M{"_id": 1, "type": 1})
	if sortAsc {
		opts.SetSort(bson.D{{Key: "_id", Value: 1}})
	}
	if limit > 0 {
		opts.SetLimit(int64(limit))
	}
	cursor, err := s.journal.Find(readCtx, filter, opts)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(readCtx)
	var documents []bson.M
	if err := cursor.All(readCtx, &documents); err != nil {
		return nil, err
	}
	heads := make([]commercialPolarHead, 0, len(documents))
	for _, document := range documents {
		oid, ok := commercialObjectID(document["_id"])
		if !ok {
			continue
		}
		heads = append(heads, commercialPolarHead{oid: oid, id: oid.Hex(), typ: doc.String(document, "type")})
	}
	return heads, nil
}

func (s *commercialMongoStore) polarRows(ctx context.Context, heads []commercialPolarHead) ([]commercialRow, error) {
	wanted := make([]bson.ObjectID, 0, len(heads))
	for _, head := range heads {
		if containsString(commercialPolarCommercialTypes, head.typ) {
			wanted = append(wanted, head.oid)
		}
	}
	fullByID := map[string]bson.M{}
	if len(wanted) > 0 {
		readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialReadTimeoutMs)*time.Millisecond)
		cursor, err := s.journal.Find(readCtx,
			bson.M{"_id": bson.M{"$in": wanted}},
			options.Find().SetProjection(bson.M{
				"_id": 1, "eventKey": 1, "type": 1, "occurredAt": 1,
				"ownerUserId": 1, "subject": 1, "payload": 1,
			}),
		)
		if err != nil {
			cancel()
			return nil, err
		}
		var documents []bson.M
		err = cursor.All(readCtx, &documents)
		cursor.Close(ctx)
		cancel()
		if err != nil {
			return nil, err
		}
		for _, document := range documents {
			fullByID[commercialIDString(document["_id"])] = document
		}
	}
	rows := make([]commercialRow, 0, len(heads))
	for _, head := range heads {
		row := commercialPolarJournalRow{ID: head.id, Type: head.typ}
		if document, ok := fullByID[head.id]; ok {
			row.Type = doc.String(document, "type")
			row.EventKey = doc.String(document, "eventKey")
			if value, exists := document["occurredAt"]; exists {
				row.OccurredAt = value
			}
			if value, exists := document["ownerUserId"]; exists {
				row.OwnerUserID = value
			}
			if value, exists := document["subject"]; exists {
				row.Subject = value
			}
			if value, exists := document["payload"]; exists {
				row.Payload = value
			}
		}
		rows = append(rows, commercialRow{ID: head.id, Data: row})
	}
	return rows, nil
}

func (s *commercialMongoStore) polarRangeFilter(after, before string) (bson.M, error) {
	afterID, err := bson.ObjectIDFromHex(after)
	if err != nil {
		return nil, err
	}
	beforeID, err := bson.ObjectIDFromHex(before)
	if err != nil {
		return nil, err
	}
	return bson.M{
		"topic":  "domain",
		"source": "polar-webhook",
		"_id":    bson.M{"$gt": afterID, "$lt": beforeID},
	}, nil
}

func (s *commercialMongoStore) polarSource() commercialSource {
	return commercialSource{
		Name: commercialSourcePolar,
		Read: func(ctx context.Context, after, before string, limit int) ([]commercialRow, error) {
			filter, err := s.polarRangeFilter(after, before)
			if err != nil {
				return nil, err
			}
			heads, err := s.findPolarHeads(ctx, filter, limit, true)
			if err != nil {
				return nil, err
			}
			return s.polarRows(ctx, heads)
		},
		IDs: func(ctx context.Context, after, before string, limit int) ([]string, error) {
			filter, err := s.polarRangeFilter(after, before)
			if err != nil {
				return nil, err
			}
			heads, err := s.findPolarHeads(ctx, filter, limit, true)
			if err != nil {
				return nil, err
			}
			ids := make([]string, len(heads))
			for i, head := range heads {
				ids[i] = head.id
			}
			return ids, nil
		},
		ByIDs: func(ctx context.Context, ids []string) ([]commercialRow, error) {
			if len(ids) == 0 {
				return []commercialRow{}, nil
			}
			objectIDs := make([]bson.ObjectID, 0, len(ids))
			for _, id := range ids {
				oid, err := bson.ObjectIDFromHex(id)
				if err != nil {
					return nil, err
				}
				objectIDs = append(objectIDs, oid)
			}
			heads, err := s.findPolarHeads(ctx, bson.M{
				"topic": "domain", "source": "polar-webhook", "_id": bson.M{"$in": objectIDs},
			}, 0, false)
			if err != nil {
				return nil, err
			}
			return s.polarRows(ctx, heads)
		},
		Count: func(ctx context.Context, after, before string, cap int) (int64, error) {
			filter, err := s.polarRangeFilter(after, before)
			if err != nil {
				return 0, err
			}
			readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialCountTimeoutMs)*time.Millisecond)
			defer cancel()
			return s.journal.CountDocuments(readCtx, filter, options.Count().SetLimit(int64(cap)))
		},
		Project: func(row commercialRow, cutoffAt time.Time) commercialProjection {
			typed, _ := row.Data.(commercialPolarJournalRow)
			return commercialProjectPolarRow(typed, cutoffAt)
		},
	}
}

func commercialReceiptFromDoc(document bson.M) commercialUsageReceiptRow {
	row := commercialUsageReceiptRow{
		ID:             commercialIDString(document["_id"]),
		ChannelID:      doc.String(document, "channelID"),
		CustomerID:     doc.String(document, "customerId"),
		EntryID:        doc.String(document, "entryId"),
		EntryKind:      doc.String(document, "entryKind"),
		Category:       doc.String(document, "category"),
		Operation:      doc.String(document, "operation"),
		Source:         doc.String(document, "source"),
		AdjustmentType: doc.String(document, "adjustmentType"),
		Provider:       doc.String(document, "provider"),
		Model:          doc.String(document, "model"),
	}
	if value, ok := document["occurredAt"]; ok {
		row.OccurredAt = value
	}
	if value, ok := document["credits"]; ok {
		row.Credits = value
	}
	if value, ok := document["costUsd"]; ok {
		row.CostUSD = value
	}
	return row
}

func commercialReceiptFields() bson.M {
	return bson.M{
		"_id": 1, "channelID": 1, "customerId": 1, "entryId": 1, "occurredAt": 1,
		"entryKind": 1, "category": 1, "operation": 1, "source": 1, "adjustmentType": 1,
		"provider": 1, "model": 1, "credits": 1, "costUsd": 1,
	}
}

func (s *commercialMongoStore) usageRangeFilter(after, before string) (bson.M, error) {
	afterID, err := bson.ObjectIDFromHex(after)
	if err != nil {
		return nil, err
	}
	beforeID, err := bson.ObjectIDFromHex(before)
	if err != nil {
		return nil, err
	}
	return bson.M{"_id": bson.M{"$gt": afterID, "$lt": beforeID}}, nil
}

func (s *commercialMongoStore) usageSource() commercialSource {
	return commercialSource{
		Name: commercialSourceUsage,
		Read: func(ctx context.Context, after, before string, limit int) ([]commercialRow, error) {
			filter, err := s.usageRangeFilter(after, before)
			if err != nil {
				return nil, err
			}
			readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialReadTimeoutMs)*time.Millisecond)
			defer cancel()
			cursor, err := s.receipts.Find(readCtx, filter,
				options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit)).SetProjection(commercialReceiptFields()),
			)
			if err != nil {
				return nil, err
			}
			defer cursor.Close(ctx)
			var documents []bson.M
			if err := cursor.All(readCtx, &documents); err != nil {
				return nil, err
			}
			rows := make([]commercialRow, 0, len(documents))
			for _, document := range documents {
				row := commercialReceiptFromDoc(document)
				rows = append(rows, commercialRow{ID: row.ID, Data: row})
			}
			return rows, nil
		},
		IDs: func(ctx context.Context, after, before string, limit int) ([]string, error) {
			filter, err := s.usageRangeFilter(after, before)
			if err != nil {
				return nil, err
			}
			readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialReadTimeoutMs)*time.Millisecond)
			defer cancel()
			cursor, err := s.receipts.Find(readCtx, filter,
				options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit)).SetProjection(bson.M{"_id": 1}),
			)
			if err != nil {
				return nil, err
			}
			defer cursor.Close(ctx)
			var documents []bson.M
			if err := cursor.All(readCtx, &documents); err != nil {
				return nil, err
			}
			ids := make([]string, 0, len(documents))
			for _, document := range documents {
				ids = append(ids, commercialIDString(document["_id"]))
			}
			return ids, nil
		},
		ByIDs: func(ctx context.Context, ids []string) ([]commercialRow, error) {
			if len(ids) == 0 {
				return []commercialRow{}, nil
			}
			objectIDs := make([]bson.ObjectID, 0, len(ids))
			for _, id := range ids {
				oid, err := bson.ObjectIDFromHex(id)
				if err != nil {
					return nil, err
				}
				objectIDs = append(objectIDs, oid)
			}
			readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialReadTimeoutMs)*time.Millisecond)
			defer cancel()
			cursor, err := s.receipts.Find(readCtx,
				bson.M{"_id": bson.M{"$in": objectIDs}},
				options.Find().SetProjection(commercialReceiptFields()),
			)
			if err != nil {
				return nil, err
			}
			defer cursor.Close(ctx)
			var documents []bson.M
			if err := cursor.All(readCtx, &documents); err != nil {
				return nil, err
			}
			rows := make([]commercialRow, 0, len(documents))
			for _, document := range documents {
				row := commercialReceiptFromDoc(document)
				rows = append(rows, commercialRow{ID: row.ID, Data: row})
			}
			sort.SliceStable(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
			return rows, nil
		},
		Count: func(ctx context.Context, after, before string, cap int) (int64, error) {
			filter, err := s.usageRangeFilter(after, before)
			if err != nil {
				return 0, err
			}
			readCtx, cancel := context.WithTimeout(ctx, time.Duration(commercialCountTimeoutMs)*time.Millisecond)
			defer cancel()
			return s.receipts.CountDocuments(readCtx, filter, options.Count().SetLimit(int64(cap)))
		},
		Project: func(row commercialRow, cutoffAt time.Time) commercialProjection {
			typed, _ := row.Data.(commercialUsageReceiptRow)
			return commercialProjectUsageReceipt(typed, cutoffAt)
		},
	}
}

func (s *commercialMongoStore) sources() []commercialSource {
	return []commercialSource{s.polarSource(), s.usageSource()}
}
