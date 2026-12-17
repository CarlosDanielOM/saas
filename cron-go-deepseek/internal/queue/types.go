package queue

import (
	"context"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	// CronJobsQueueKey is the shared cron queue list key.
	CronJobsQueueKey = "cron:jobs:queue"
	// CronJobsDeadLetterKey is the shared cron dead-letter list key.
	CronJobsDeadLetterKey = "cron:jobs:dead-letter"
	// CronJobsDedupePrefix prefixes short-lived dedupe markers.
	CronJobsDedupePrefix = "cron:jobs:dedupe"
	// QueueKey and DeadLetterKey are short aliases for the default keys.
	QueueKey      = CronJobsQueueKey
	DeadLetterKey = CronJobsDeadLetterKey

	// StreamMemoryQueueKey and ClipRecommendationsQueueKey select the durable path.
	StreamMemoryQueueKey        = "cron:stream-memory:queue"
	ClipRecommendationsQueueKey = "cron:clip-recommendations:queue"

	// CollectionName is the Mongoose pluralized name of cron_job_intent.
	CollectionName = "cron_job_intents"

	// DurableCronLeaseMS mirrors DURABLE_CRON_LEASE_MS (milliseconds).
	DurableCronLeaseMS int64 = 5 * 60_000
	// DurableCronLease is DurableCronLeaseMS as a duration.
	DurableCronLease time.Duration = 5 * time.Minute

	republishIntervalMS = 30_000
	maxRecoveryBatch    = 100
	queueScanLimit      = 1000
)

const (
	StatusQueued         = "queued"
	StatusProcessing     = "processing"
	StatusCompleted      = "completed"
	StatusDead           = "dead"
	StatusUncertain      = "uncertain"
	StatusLegacyAccepted = "legacy_accepted"
)

const (
	ClaimStatusClaimed  = "claimed"
	ClaimStatusBusy     = "busy"
	ClaimStatusTerminal = "terminal"
)

// Job mirrors CronQueueJob in cron_jobs_queue.ts.
type Job struct {
	ID          string         `json:"id" bson:"id"`
	Job         string         `json:"job" bson:"job"`
	RequestedAt string         `json:"requestedAt" bson:"requestedAt"`
	RequestedBy string         `json:"requestedBy,omitempty" bson:"requestedBy,omitempty"`
	UserID      string         `json:"userID,omitempty" bson:"userID,omitempty"`
	AccountID   string         `json:"accountID,omitempty" bson:"accountID,omitempty"`
	ChannelID   string         `json:"channelID,omitempty" bson:"channelID,omitempty"`
	Data        map[string]any `json:"data,omitempty" bson:"data,omitempty"`
	DedupeKey   string         `json:"dedupeKey,omitempty" bson:"dedupeKey,omitempty"`
}

// EnqueueInput mirrors EnqueueCronJobInput.
type EnqueueInput struct {
	Job           string
	RequestedBy   string
	UserID        string
	AccountID     string
	ChannelID     string
	Data          map[string]any
	DedupeToken   string
	DedupeSeconds int
	QueueKey      string
}

// EnqueueResult mirrors EnqueueCronJobResult.
type EnqueueResult struct {
	Enqueued bool
	Message  string
	Job      Job
}

// PrepareOptions mirrors PrepareDurableCronJobOptions.
type PrepareOptions struct {
	DedupeSeconds  int
	AcceptanceKey  string
	LegacyAccepted bool
}

// Prepared mirrors PreparedDurableCronJob.
type Prepared struct {
	Job      Job
	Created  bool
	Accepted bool
	Status   string
}

// Claim mirrors DurableCronJobClaim.
type Claim struct {
	IntentID string `json:"intentId"`
	QueueKey string `json:"queueKey"`
	Owner    string `json:"owner"`
	Token    string `json:"token"`
}

// ClaimResult mirrors DurableClaimResult; Claim is non-nil only when Status is claimed.
type ClaimResult struct {
	Status string
	Job    Job
	Claim  *Claim
}

// RecoverOptions mirrors the options object of recoverDurableCronJobs.
type RecoverOptions struct {
	Limit int
}

// RecoverResult mirrors the recovery result object.
type RecoverResult struct {
	Examined  int
	Published int
	Uncertain int
}

// Client is the shared cron queue and durable job intent store.
type Client struct {
	store store
	redis queueRedis
	now   func() time.Time
	uuid  func() string

	initMu      sync.Mutex
	initialized bool
}

// New creates a client backed by the supplied Mongo database and Redis client.
func New(db *mongo.Database, r redis.UniversalClient) *Client {
	var st store
	if db != nil {
		st = newMongoStore(db)
	}
	var rd queueRedis
	if r != nil {
		rd = &redisAdapter{client: r}
	}
	return &Client{
		store: st,
		redis: rd,
		now:   defaultNow,
		uuid:  newUUID,
	}
}

// Parse mirrors parseCronQueueJob.
func Parse(payload string) (Job, bool) {
	return parseJob(payload, defaultNow, newUUID)
}

// Serialize mirrors serializeCronQueueJob.
func Serialize(job Job) (string, error) {
	b, err := marshalJSON(job)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// CronJobDedupeKey mirrors getCronJobDedupeKey.
func CronJobDedupeKey(token string) string {
	return cronJobDedupeKey(token)
}

// AutomaticAcceptanceKey mirrors durableAutomaticAcceptanceKey.
func AutomaticAcceptanceKey(job Job) string {
	return durableAutomaticAcceptanceKey(job)
}

// Enqueue mirrors enqueueCronJob.
func (c *Client) Enqueue(ctx context.Context, input EnqueueInput) (EnqueueResult, error) {
	return c.enqueue(ctx, input)
}

// ClearDedupe mirrors clearCronJobDedupeByKey.
func (c *Client) ClearDedupe(ctx context.Context, dedupeKey string) error {
	return c.clearDedupe(ctx, dedupeKey)
}

// Prepare mirrors prepareDurableCronJob.
func (c *Client) Prepare(ctx context.Context, job Job, queueKey string, options PrepareOptions) (Prepared, error) {
	return c.prepare(ctx, job, queueKey, options)
}

// Publish mirrors publishDurableCronJob.
func (c *Client) Publish(ctx context.Context, job Job, queueKey string) (bool, error) {
	return c.publish(ctx, job, queueKey)
}

// Claim mirrors claimDurableCronJob.
func (c *Client) Claim(ctx context.Context, job Job, queueKey, owner string) (ClaimResult, error) {
	return c.claim(ctx, job, queueKey, owner)
}

// Complete mirrors completeDurableCronJob.
func (c *Client) Complete(ctx context.Context, claim Claim) (bool, error) {
	return c.complete(ctx, claim)
}

// Retry mirrors retryDurableCronJob.
func (c *Client) Retry(ctx context.Context, claim Claim, job Job, due time.Time) (bool, error) {
	return c.retry(ctx, claim, job, due)
}

// Dead mirrors deadDurableCronJob.
func (c *Client) Dead(ctx context.Context, claim Claim, reason string) (bool, error) {
	return c.dead(ctx, claim, reason)
}

// Uncertain mirrors uncertainDurableCronJob.
func (c *Client) Uncertain(ctx context.Context, claim Claim, reason string) (bool, error) {
	return c.uncertain(ctx, claim, reason)
}

// Renew mirrors renewDurableCronJobClaim.
func (c *Client) Renew(ctx context.Context, claim Claim) (bool, error) {
	return c.renew(ctx, claim)
}

// AssertActive mirrors assertDurableCronJobClaim.
func (c *Client) AssertActive(ctx context.Context, claim Claim) (bool, error) {
	return c.assertActive(ctx, claim)
}

// Recover mirrors recoverDurableCronJobs.
func (c *Client) Recover(ctx context.Context, queueKey string, options RecoverOptions) (RecoverResult, error) {
	return c.recover(ctx, queueKey, options)
}
