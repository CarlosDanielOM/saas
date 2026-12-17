package growth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	httpx "dimacron/internal/adapters/http"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	OutboxMaxBatchEvents = 100
	OutboxMaxBatchBytes  = 64 * 1024
	growthMaxEventBytes  = 2048
	outboxEnvelopeBytes  = 13 // len(`{"events":[]}`)
	DeadAtMs             = int64(8.64e15)
	outboxDefaultTTLMs   = int64(7 * 86_400_000)
	outboxMaxTTLMs       = int64(365 * 86_400_000)
	outboxMinTTLMs       = int64(60_000)
)

// DeadAt returns the BSON-date sentinel used to park dead rows.
func DeadAt() time.Time { return time.UnixMilli(DeadAtMs).UTC() }

// ErrOutboxDuplicateKey is returned by Outbox.UpdateOne on a duplicate _id.
var ErrOutboxDuplicateKey = errors.New("growth outbox duplicate key")

// OutboxDoc is one durable growth event row.
type OutboxDoc struct {
	ID         string    `bson:"_id"`
	Body       string    `bson:"body"`
	CreatorRef string    `bson:"creator_ref,omitempty"`
	AnonRef    string    `bson:"anon_ref,omitempty"`
	Attempts   int64     `bson:"attempts"`
	NextAt     time.Time `bson:"next_at"`
	ExpiresAt  time.Time `bson:"expires_at"`
	Lease      *string   `bson:"lease"`
	Dead       string    `bson:"dead,omitempty"`
}

// OutboxFindOptions mirrors the small projection/sort/limit surface used by
// the TS outbox.
type OutboxFindOptions struct {
	Projection any
	Sort       any
	Limit      int64
}

// Outbox is the narrow collection interface the outbox needs. Tests provide an
// isolated in-memory implementation.
type Outbox interface {
	CreateIndexes(ctx context.Context, indexes []mongo.IndexModel) error
	UpdateOne(ctx context.Context, filter, update any, upsert bool) (upserted int64, err error)
	UpdateMany(ctx context.Context, filter, update any) error
	DeleteMany(ctx context.Context, filter any) (deleted int64, err error)
	FindOne(ctx context.Context, filter, projection any) (*OutboxDoc, error)
	Find(ctx context.Context, filter any, opts OutboxFindOptions) ([]OutboxDoc, error)
}

type mongoOutbox struct {
	coll *mongo.Collection
}

func newMongoOutbox(coll *mongo.Collection) *mongoOutbox {
	return &mongoOutbox{coll: coll}
}

func (o *mongoOutbox) CreateIndexes(ctx context.Context, indexes []mongo.IndexModel) error {
	_, err := o.coll.Indexes().CreateMany(ctx, indexes)
	return err
}

func (o *mongoOutbox) UpdateOne(ctx context.Context, filter, update any, upsert bool) (int64, error) {
	res, err := o.coll.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(upsert))
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return 0, ErrOutboxDuplicateKey
		}
		return 0, err
	}
	return res.UpsertedCount, nil
}

func (o *mongoOutbox) UpdateMany(ctx context.Context, filter, update any) error {
	_, err := o.coll.UpdateMany(ctx, filter, update)
	return err
}

func (o *mongoOutbox) DeleteMany(ctx context.Context, filter any) (int64, error) {
	res, err := o.coll.DeleteMany(ctx, filter)
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}

func (o *mongoOutbox) FindOne(ctx context.Context, filter, projection any) (*OutboxDoc, error) {
	opts := options.FindOne()
	if projection != nil {
		opts.SetProjection(projection)
	}
	var doc OutboxDoc
	err := o.coll.FindOne(ctx, filter, opts).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

func (o *mongoOutbox) Find(ctx context.Context, filter any, opts OutboxFindOptions) ([]OutboxDoc, error) {
	fo := options.Find()
	if opts.Projection != nil {
		fo.SetProjection(opts.Projection)
	}
	if opts.Sort != nil {
		fo.SetSort(opts.Sort)
	}
	if opts.Limit > 0 {
		fo.SetLimit(opts.Limit)
	}
	cur, err := o.coll.Find(ctx, filter, fo)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var docs []OutboxDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	return docs, nil
}

// GrowthOutboxIndexes returns the idempotent claim/scrub/TTL indexes.
func GrowthOutboxIndexes() []mongo.IndexModel {
	asc := int32(1)
	return []mongo.IndexModel{
		{Keys: bson.D{{Key: "next_at", Value: asc}}, Options: options.Index().SetName("next_at")},
		{Keys: bson.D{{Key: "next_at", Value: asc}, {Key: "expires_at", Value: asc}}, Options: options.Index().SetName("next_at_expiry")},
		{Keys: bson.D{{Key: "lease", Value: asc}}, Options: options.Index().SetName("lease")},
		{Keys: bson.D{{Key: "creator_ref", Value: asc}}, Options: options.Index().SetName("creator_ref").SetSparse(true)},
		{Keys: bson.D{{Key: "anon_ref", Value: asc}}, Options: options.Index().SetName("anon_ref").SetSparse(true)},
		{Keys: bson.D{{Key: "expires_at", Value: asc}}, Options: options.Index().SetName("expires_at_ttl").SetExpireAfterSeconds(0)},
	}
}

// EnsureGrowthOutboxIndexes creates the outbox indexes.
func EnsureGrowthOutboxIndexes(ctx context.Context, outbox Outbox) error {
	return outbox.CreateIndexes(ctx, GrowthOutboxIndexes())
}

// EnqueueOptions controls outbox insertion.
type EnqueueOptions struct {
	Role  string // "" or "runtime", or "product"
	TTLMs int64  // invalid or zero values fall back to 7 days
	Now   func() int64
}

// EnqueueGrowthEvent validates and snapshots an event, then inserts it once.
func EnqueueGrowthEvent(ctx context.Context, outbox Outbox, event Event, opts EnqueueOptions) (string, error) {
	serialized, err := SerializeEvent(event)
	if err != nil {
		return "", err
	}
	isProduct := serialized.Type() == "product_action"
	if isProduct != (opts.Role == "product") || serializedHasProductAction(serialized, "credit_pack_purchased") {
		return "", validationFail("type", "wrong outbox role")
	}
	body, err := serialized.Body()
	if err != nil {
		return "", err
	}
	if len([]byte(body)) > growthMaxEventBytes {
		return "", validationFail("event", "too large")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixMilli() }
	}
	at := nowFn()
	ttlMs := opts.TTLMs
	if ttlMs < outboxMinTTLMs || ttlMs > outboxMaxTTLMs {
		ttlMs = outboxDefaultTTLMs
	}
	id := serialized.EventID()
	row := bson.M{
		"body":       body,
		"attempts":   int64(0),
		"next_at":    time.UnixMilli(at).UTC(),
		"expires_at": time.UnixMilli(at + ttlMs).UTC(),
		"lease":      nil,
	}
	if ref, ok := serialized.CreatorRef(); ok {
		row["creator_ref"] = ref
	}
	if ref, ok := serialized.AnonRef(); ok {
		row["anon_ref"] = ref
	}
	filter := bson.M{"_id": id}
	update := bson.M{"$setOnInsert": row}
	for tries := 0; tries < 3; tries++ {
		writeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		upserted, err := outbox.UpdateOne(writeCtx, filter, update, true)
		cancel()
		if err != nil && !errors.Is(err, ErrOutboxDuplicateKey) {
			return "", err
		}
		if err == nil && upserted == 1 {
			return "queued", nil
		}
		existing, err := outbox.FindOne(ctx, bson.M{"_id": id}, bson.M{"body": 1})
		if err != nil {
			return "", err
		}
		if existing != nil {
			if existing.Body == body {
				return "duplicate", nil
			}
			return "conflict", nil
		}
	}
	return "duplicate", nil
}

func serializedHasProductAction(serialized SerializedEvent, action string) bool {
	if serialized.Type() != "product_action" {
		return false
	}
	v, ok := serialized.StringField("product_action")
	return ok && v == action
}

// DeliveryOutcome is the engine's verdict for one batch.
type DeliveryOutcome string

const (
	DeliveryOK       DeliveryOutcome = "ok"
	DeliveryRejected DeliveryOutcome = "rejected"
	DeliveryRetry    DeliveryOutcome = "retry"
	DeliveryHalt     DeliveryOutcome = "halt"
)

// GrowthDelivery sends one batch of serialized events.
type GrowthDelivery func(ctx context.Context, bodies []string) (DeliveryOutcome, error)

// PassOptions carries millisecond options; nil fields use TS defaults.
type PassOptions struct {
	BatchSize     *int64
	MaxBatches    *int64
	MaxRequests   *int64
	BudgetMs      *int64
	LeaseMs       *int64
	MaxAttempts   *int64
	BackoffBaseMs *int64
	BackoffMaxMs  *int64
	HaltDelayMs   *int64
	Now           func() int64
}

// PassReport matches the TS PassReport counters.
type PassReport struct {
	Claimed   int
	Sent      int
	Rejected  int
	Retried   int
	Exhausted int
	Deferred  int
	Requests  int
	Halted    bool
}

func growthOptInt64(v *int64, min, max, fallback int64) int64 {
	if v == nil {
		return fallback
	}
	if *v < min || *v > max {
		return fallback
	}
	return *v
}

func growthRandomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

const (
	verdictOK       = "ok"
	verdictRejected = "rejected"
	verdictRetry    = "retry"
)

// DeliverGrowthOutbox runs one bounded delivery pass. Several workers may run
// passes at once; every post-delivery write is fenced by the lease token.
func DeliverGrowthOutbox(ctx context.Context, outbox Outbox, deliver GrowthDelivery, opts PassOptions) (PassReport, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixMilli() }
	}
	batchSize := growthOptInt64(opts.BatchSize, 1, OutboxMaxBatchEvents, OutboxMaxBatchEvents)
	maxBatches := growthOptInt64(opts.MaxBatches, 1, 1_000, 10)
	maxRequests := growthOptInt64(opts.MaxRequests, 1, 10_000, 50)
	budgetMs := growthOptInt64(opts.BudgetMs, 1, 600_000, 30_000)
	defaultLease := 2 * budgetMs
	if defaultLease < 120_000 {
		defaultLease = 120_000
	}
	leaseMs := growthOptInt64(opts.LeaseMs, budgetMs+1, 3_600_000, defaultLease)
	maxAttempts := growthOptInt64(opts.MaxAttempts, 1, 100, 8)
	backoffBaseMs := growthOptInt64(opts.BackoffBaseMs, 0, 3_600_000, 5_000)
	backoffMaxMs := growthOptInt64(opts.BackoffMaxMs, 0, 7*86_400_000, 3_600_000)
	haltDelayMs := growthOptInt64(opts.HaltDelayMs, 0, 86_400_000, 300_000)

	r := PassReport{}
	deadline := nowFn() + budgetMs
	delivered := false
	stalled := false

	canSend := func(top bool) bool {
		return !r.Halted && !(top && stalled) && int64(r.Requests) < maxRequests && nowFn() < deadline
	}

	var send func(docs []OutboxDoc, verdicts map[string]string, top bool)
	send = func(docs []OutboxDoc, verdicts map[string]string, top bool) {
		if !canSend(top) {
			return
		}
		r.Requests++
		bodies := make([]string, len(docs))
		for i, d := range docs {
			bodies[i] = d.Body
		}
		var outcome DeliveryOutcome
		if deliver == nil {
			outcome = DeliveryRetry
		} else if got, err := deliver(ctx, bodies); err != nil {
			outcome = DeliveryRetry
		} else {
			outcome = got
		}
		switch outcome {
		case DeliveryOK:
			delivered = true
			for _, d := range docs {
				verdicts[d.ID] = verdictOK
			}
			return
		case DeliveryHalt:
			r.Halted = true
			for _, d := range docs {
				delete(verdicts, d.ID)
			}
			return
		case DeliveryRetry:
			for _, d := range docs {
				verdicts[d.ID] = verdictRetry
			}
			if !delivered {
				stalled = true
				return
			}
		default:
			if len(docs) == 1 {
				verdicts[docs[0].ID] = verdictRejected
				return
			}
		}
		shouldSplit := len(docs) > 1 && (outcome == DeliveryRejected || outboxSomeRetried(docs))
		if shouldSplit {
			mid := (len(docs) + 1) / 2
			send(docs[:mid], verdicts, false)
			send(docs[mid:], verdicts, false)
		}
	}

	for b := int64(0); b < maxBatches && canSend(true); b++ {
		token, err := growthRandomToken()
		if err != nil {
			return PassReport{}, err
		}
		docs, err := outboxClaim(ctx, outbox, token, batchSize, nowFn(), leaseMs)
		if err != nil {
			return PassReport{}, err
		}
		if len(docs) == 0 {
			break
		}
		r.Claimed += len(docs)
		verdicts := map[string]string{}
		for _, chunk := range outboxByBytes(docs) {
			if !canSend(true) {
				break
			}
			if len(chunk) > 1 && outboxSomeRetried(chunk) {
				mid := (len(chunk) + 1) / 2
				left := chunk[:mid]
				send(left, verdicts, false)
				revisit := !delivered && len(left) > 1 && outboxAllVerdict(left, verdicts, verdictRetry)
				send(chunk[mid:], verdicts, false)
				if revisit && delivered {
					send(left, verdicts, false)
				}
			} else {
				send(chunk, verdicts, true)
			}
		}
		if r.Halted {
			for id, result := range verdicts {
				if result == verdictRetry {
					delete(verdicts, id)
				}
			}
		}
		if err := outboxSettle(ctx, outbox, nowFn, token, docs, verdicts, &r, maxAttempts, backoffBaseMs, backoffMaxMs, haltDelayMs); err != nil {
			return PassReport{}, err
		}
		if int64(len(docs)) < batchSize {
			break
		}
	}
	return r, nil
}

func outboxSomeRetried(docs []OutboxDoc) bool {
	for _, d := range docs {
		if d.Attempts > 1 {
			return true
		}
	}
	return false
}

func outboxAllVerdict(docs []OutboxDoc, verdicts map[string]string, verdict string) bool {
	for _, d := range docs {
		if verdicts[d.ID] != verdict {
			return false
		}
	}
	return true
}

func outboxClaim(ctx context.Context, outbox Outbox, token string, limit, at, leaseMs int64) ([]OutboxDoc, error) {
	atTime := time.UnixMilli(at).UTC()
	due := bson.M{"next_at": bson.M{"$lte": atTime}, "expires_at": bson.M{"$gt": atTime}}
	candidates, err := outbox.Find(ctx, due, OutboxFindOptions{
		Sort:       bson.D{{Key: "next_at", Value: 1}},
		Limit:      limit,
		Projection: bson.M{"_id": 1},
	})
	if err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.ID
	}
	claimFilter := bson.M{
		"next_at":    bson.M{"$lte": atTime},
		"expires_at": bson.M{"$gt": atTime},
		"_id":        bson.M{"$in": ids},
	}
	update := bson.M{
		"$set": bson.M{"lease": token, "next_at": time.UnixMilli(at + leaseMs).UTC()},
		"$inc": bson.M{"attempts": int64(1)},
	}
	if err := outbox.UpdateMany(ctx, claimFilter, update); err != nil {
		return nil, err
	}
	return outbox.Find(ctx, bson.M{"lease": token}, OutboxFindOptions{})
}

func outboxByBytes(docs []OutboxDoc) [][]OutboxDoc {
	var out [][]OutboxDoc
	var cur []OutboxDoc
	bytes := outboxEnvelopeBytes
	for _, d := range docs {
		size := len([]byte(d.Body))
		if len(cur) > 0 && bytes+1+size > OutboxMaxBatchBytes {
			out = append(out, cur)
			cur = nil
			bytes = outboxEnvelopeBytes
		}
		bytes += size
		if len(cur) > 0 {
			bytes++
		}
		cur = append(cur, d)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func outboxBackoffWait(base, max, attempts int64) int64 {
	if base == 0 || attempts <= 1 {
		if base > max {
			return max
		}
		return base
	}
	wait := math.Min(float64(max), float64(base)*math.Pow(2, float64(attempts-1)))
	if math.IsInf(wait, 1) || wait > float64(max) {
		return max
	}
	return int64(wait)
}

func outboxSettle(ctx context.Context, outbox Outbox, nowFn func() int64, token string, docs []OutboxDoc, verdicts map[string]string, r *PassReport, maxAttempts, backoffBaseMs, backoffMaxMs, haltDelayMs int64) error {
	at := nowFn()
	mine := func(list []OutboxDoc) bson.M {
		ids := make([]string, len(list))
		for i, d := range list {
			ids[i] = d.ID
		}
		return bson.M{"_id": bson.M{"$in": ids}, "lease": token}
	}
	of := func(v string) []OutboxDoc {
		var list []OutboxDoc
		for _, d := range docs {
			if verdicts[d.ID] == v {
				list = append(list, d)
			}
		}
		return list
	}
	ok := of(verdictOK)
	rejected := of(verdictRejected)
	retry := of(verdictRetry)
	var unsent []OutboxDoc
	for _, d := range docs {
		if _, has := verdicts[d.ID]; !has {
			unsent = append(unsent, d)
		}
	}
	var exhausted, waitRetry []OutboxDoc
	for _, d := range retry {
		if d.Attempts >= maxAttempts {
			exhausted = append(exhausted, d)
		} else {
			waitRetry = append(waitRetry, d)
		}
	}
	r.Sent += len(ok)
	r.Rejected += len(rejected)
	r.Exhausted += len(exhausted)
	r.Retried += len(retry) - len(exhausted)
	r.Deferred += len(unsent)

	if len(ok) > 0 {
		if _, err := outbox.DeleteMany(ctx, mine(ok)); err != nil {
			return err
		}
	}
	if len(rejected) > 0 {
		update := bson.M{"$set": bson.M{"lease": nil, "next_at": DeadAt(), "dead": "rejected"}}
		if err := outbox.UpdateMany(ctx, mine(rejected), update); err != nil {
			return err
		}
	}
	if len(exhausted) > 0 {
		update := bson.M{"$set": bson.M{"lease": nil, "next_at": DeadAt(), "dead": "attempts"}}
		if err := outbox.UpdateMany(ctx, mine(exhausted), update); err != nil {
			return err
		}
	}
	waits := map[int64][]OutboxDoc{}
	for _, d := range waitRetry {
		wait := outboxBackoffWait(backoffBaseMs, backoffMaxMs, d.Attempts)
		waits[wait] = append(waits[wait], d)
	}
	for wait, list := range waits {
		update := bson.M{"$set": bson.M{"lease": nil, "next_at": time.UnixMilli(at + wait).UTC()}}
		if err := outbox.UpdateMany(ctx, mine(list), update); err != nil {
			return err
		}
	}
	if len(unsent) > 0 {
		delay := int64(0)
		if r.Halted {
			delay = haltDelayMs
		}
		update := bson.M{
			"$set": bson.M{"lease": nil, "next_at": time.UnixMilli(at + delay).UTC()},
			"$inc": bson.M{"attempts": int64(-1)},
		}
		if err := outbox.UpdateMany(ctx, mine(unsent), update); err != nil {
			return err
		}
	}
	return nil
}

// ScrubGrowthOutboxCreator removes a creator's queued/dead rows plus queued
// rows of visitors linked to that creator by a queued row.
func ScrubGrowthOutboxCreator(ctx context.Context, outbox Outbox, creatorRef string) (int64, error) {
	if !growthHex(creatorRef, 64) {
		return 0, errors.New("creatorRef must be 64 lowercase hex characters")
	}
	linked, err := outbox.Find(ctx, bson.M{"creator_ref": creatorRef, "anon_ref": bson.M{"$exists": true}}, OutboxFindOptions{Projection: bson.M{"anon_ref": 1}})
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	var visitors []string
	for _, d := range linked {
		if d.AnonRef != "" && !seen[d.AnonRef] {
			seen[d.AnonRef] = true
			visitors = append(visitors, d.AnonRef)
		}
	}
	var filter any
	if len(visitors) > 0 {
		filter = bson.M{"$or": []bson.M{
			{"creator_ref": creatorRef},
			{"anon_ref": bson.M{"$in": visitors}},
		}}
	} else {
		filter = bson.M{"creator_ref": creatorRef}
	}
	return outbox.DeleteMany(ctx, filter)
}

// ---------------------------------------------------------------------------
// Delivery over HTTP to the private engine (POST /v1/events).

type growthHTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// FetchDeliveryConfig configures HTTP outbox delivery.
type FetchDeliveryConfig struct {
	Role      string // "runtime" (default) or "product"
	URL       string
	IngestKey string
	TimeoutMs int64
	Doer      growthHTTPDoer
	OnAck     func(accepted, deduplicated int64)
}

func growthPrivateEventsURL(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("growth url is invalid")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("growth url is invalid")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("growth url must be a plain http(s) URL")
	}
	host := strings.ToLower(u.Hostname())
	if !growthIsPrivateHost(host) {
		return "", errors.New("growth url must name a private host")
	}
	path := strings.TrimRight(u.EscapedPath(), "/")
	return u.Scheme + "://" + u.Host + path + "/v1/events", nil
}

var (
	growthSingleLabelHost = regexp.MustCompile(`^[a-z0-9]([a-z0-9_-]*[a-z0-9])?$`)
	growthIPv4Host        = regexp.MustCompile(`^(\d+)\.(\d+)\.\d+\.\d+$`)
	growthULAIPv6         = regexp.MustCompile(`^f[cd][0-9a-f]{2}:`)
)

func growthIsPrivateHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".internal") || growthSingleLabelHost.MatchString(host) {
		return true
	}
	if m := growthIPv4Host.FindStringSubmatch(host); m != nil {
		a, errA := strconv.Atoi(m[1])
		b, errB := strconv.Atoi(m[2])
		if errA == nil && errB == nil {
			return a == 10 || a == 127 || (a == 172 && b >= 16 && b <= 31) || (a == 192 && b == 168)
		}
		return false
	}
	v6 := strings.ToLower(host)
	if strings.HasPrefix(v6, "[") && strings.HasSuffix(v6, "]") {
		v6 = v6[1 : len(v6)-1]
	}
	return v6 == "::1" || growthULAIPv6.MatchString(v6)
}

// NewFetchDelivery creates the HTTP delivery function used by DrainRuntime.
func NewFetchDelivery(config FetchDeliveryConfig) (GrowthDelivery, error) {
	endpoint, err := growthPrivateEventsURL(config.URL)
	if err != nil {
		return nil, err
	}
	if config.Role == "product" {
		endpoint = strings.TrimSuffix(endpoint, "events") + "product-events"
	}
	if !ValidRoleToken(config.IngestKey) {
		return nil, errors.New("growth ingest key is invalid")
	}
	authorization := "Bearer " + config.IngestKey
	timeoutMs := config.TimeoutMs
	if timeoutMs < 1 || timeoutMs > 60_000 {
		timeoutMs = 5_000
	}
	doer := config.Doer
	if doer == nil {
		return nil, errors.New("growth http client is unavailable")
	}
	return func(ctx context.Context, bodies []string) (DeliveryOutcome, error) {
		if len(bodies) == 0 {
			return DeliveryOK, nil
		}
		body := `{"events":[` + strings.Join(bodies, ",") + `]}`
		requestCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
		defer cancel()
		requestCtx = httpx.WithManualRedirect(requestCtx)
		req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, strings.NewReader(body))
		if err != nil {
			return DeliveryRetry, nil
		}
		req.Header.Set("authorization", authorization)
		req.Header.Set("content-type", "application/json")
		res, err := doer.Do(req)
		if err != nil || res == nil {
			return DeliveryRetry, nil
		}
		if res.Body != nil {
			defer res.Body.Close()
		}
		if res.StatusCode == http.StatusOK {
			if res.Body == nil {
				return DeliveryRetry, nil
			}
			var decoded map[string]any
			reader := io.LimitReader(res.Body, 1<<20)
			dec := json.NewDecoder(reader)
			dec.UseNumber()
			if err := dec.Decode(&decoded); err != nil {
				return DeliveryRetry, nil
			}
			var trailing any
			if err := dec.Decode(&trailing); err != io.EOF {
				return DeliveryRetry, nil
			}
			accepted, okA := growthSafeInteger(decoded["accepted"])
			deduplicated, okD := growthSafeInteger(decoded["deduplicated"])
			if !okA || !okD || accepted < 0 || deduplicated < 0 || accepted+deduplicated != int64(len(bodies)) {
				return DeliveryRetry, nil
			}
			if config.OnAck != nil {
				func() {
					defer func() { _ = recover() }()
					config.OnAck(accepted, deduplicated)
				}()
			}
			return DeliveryOK, nil
		}
		if res.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		}
		switch {
		case res.StatusCode == 400 || res.StatusCode == 409 || res.StatusCode == 413:
			return DeliveryRejected, nil
		case res.StatusCode == 408 || res.StatusCode == 429 || res.StatusCode >= 500:
			return DeliveryRetry, nil
		default:
			return DeliveryHalt, nil
		}
	}, nil
}
