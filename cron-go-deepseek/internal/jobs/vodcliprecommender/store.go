package vodcliprecommender

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	redisadapter "dimacron/internal/adapters/redis"
	"dimacron/internal/clips"
	"dimacron/internal/doc"
	"dimacron/internal/integrations/email"
	"dimacron/internal/platform"
	"dimacron/internal/queue"
)

const defaultClipFrom = "DomDimaBot <noreply@notifications.domdimabot.com>"

type store struct {
	env          *platform.Env
	cfg          Config
	db           *mongo.Database
	cache        redis.UniversalClient
	recs         *mongo.Collection
	configs      *mongo.Collection
	users        *mongo.Collection
	qclient      *queue.Client
	s3           *clips.S3Client
	credits      *clips.CreditReader
	billing      *clips.BillingService
	openRouter   *clips.OpenRouterClient
	media        *clips.VodMedia
	notification *clips.NotificationService
	runner       *clips.Runner
}

func newStore(env *platform.Env, cfg Config, db *mongo.Database, cache redis.UniversalClient) *store {
	s := &store{
		env:     env,
		cfg:     cfg,
		db:      db,
		cache:   cache,
		recs:    db.Collection(clips.ClipRecommendationCollection),
		configs: db.Collection(clips.ClipConfigCollection),
		users:   db.Collection(clips.UsersCollection),
		qclient: queue.New(db, cache),
		s3:      clips.NewS3Client(env),
	}
	vars := envVars(env)
	s.credits = &clips.CreditReader{
		Cache:          &redisCreditCache{client: cache},
		GetCurrentPlan: s.getCurrentPlan,
		GetState:       clips.NewPolarCustomerStateGetter(env),
		Clock:          s.Clock(),
		Log:            s,
	}
	var polar platform.Polar
	if env != nil {
		polar = env.Polar
	}
	s.billing = clips.NewBillingService(s.credits, polar)
	s.openRouter = &clips.OpenRouterClient{
		Doer:  httpDoer(env),
		Vars:  vars,
		Log:   s,
		Clock: s.Clock(),
		Cache: &redisCheckpointCache{client: cache},
	}
	s.media = &clips.VodMedia{Config: cfg.workflowConfig()}
	dashboardBase := vars.Get("DASHBOARD_URL")
	if dashboardBase == "" {
		dashboardBase = "https://domdimabot.com"
	}
	s.notification = &clips.NotificationService{
		Render:           s.renderClipEmail,
		Send:             s.sendRenderedEmail,
		Save:             s.SaveRecommendation,
		Clock:            s.Clock(),
		RetryDelay:       cfg.NotificationRetryDelay,
		DashboardBaseURL: dashboardBase,
	}
	s.runner = clips.NewRunner(clips.WorkflowDependencies{
		Store:    s,
		Users:    s,
		Billing:  s.billing,
		AI:       s.openRouter,
		Media:    s.media,
		Previews: s,
		Notifier: s.notification,
		Log:      s,
	}, cfg.workflowConfig())
	return s
}

func envVars(env *platform.Env) platform.Vars {
	if env != nil && env.Vars != nil {
		return env.Vars
	}
	return platform.OSVars{}
}

func httpDoer(env *platform.Env) platform.Doer {
	if env != nil && env.HTTP != nil {
		return env.HTTP
	}
	return nil
}

func (s *store) Clock() platform.Clock {
	if s != nil && s.env != nil && s.env.Clock != nil {
		return s.env.Clock
	}
	return platform.RealClock{}
}

func (s *store) Now() time.Time {
	return s.Clock().Now()
}

func (s *store) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	if s == nil || s.env == nil || s.env.Log == nil {
		return nil
	}
	return s.env.Log.Log(ctx, level, worker, message, fields, opt)
}

func (s *store) renderClipEmail(ctx context.Context, input clips.RenderClipEmailInput) (*clips.NotificationPayload, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	from := envVars(s.env).Get("EMAIL_FROM")
	if from == "" {
		from = defaultClipFrom
	}
	return clips.RenderClipEmailPayload(input, from), nil
}

func (s *store) sendRenderedEmail(ctx context.Context, payload *clips.NotificationPayload, idempotencyKey string) (clips.SendResult, error) {
	_ = idempotencyKey
	if payload == nil {
		return clips.SendResult{Error: true, Message: "No recipient email provided"}, nil
	}
	if len(payload.To) == 0 {
		return clips.SendResult{Error: true, Message: "No recipient email provided"}, nil
	}
	for _, recipient := range payload.To {
		if recipient == "" {
			return clips.SendResult{Error: true, Message: "No recipient email provided"}, nil
		}
	}
	if err := email.Send(ctx, s.env, payload.To[0], payload.Subject, payload.HTML); err != nil {
		return clips.SendResult{Error: true, Message: err.Error()}, nil
	}
	return clips.SendResult{Error: false, Message: "Email sent successfully"}, nil
}

// serviceDependencies wires the store's Redis/Mongo/queue adapters into the
// worker service.
func (s *store) serviceDependencies(requestStop func()) Dependencies {
	transport := &redisClaimTransport{
		client:        s.cache,
		lockKey:       s.cfg.LockKey,
		processingKey: clips.ClipRecommendationsProcessingKey,
		deadLetterKey: clips.ClipRecommendationsDeadLetterKey,
		queueKey:      clips.ClipRecommendationsQueueKey,
	}
	batchSize := int64(25)
	if s.cfg.ReconciliationBatchSize > 500 {
		batchSize = 500
	} else if s.cfg.ReconciliationBatchSize >= 1 {
		batchSize = s.cfg.ReconciliationBatchSize
	}
	return Dependencies{
		Clock:     s.Clock(),
		Lease:     &redisLease{client: s.cache},
		Transport: transport,
		Durable:   &durableAdapter{client: s.qclient},
		Workflow:  s.runner,
		FetchLatestVod: func(ctx context.Context, channelID string) (*clips.TwitchVodInfo, error) {
			var twitch platform.Twitch
			if s.env != nil {
				twitch = s.env.Twitch
			}
			return clips.FetchLatestVodForChannel(ctx, twitch, channelID)
		},
		Reconcile: func(ctx context.Context, shouldContinue func() bool) (int, error) {
			return clips.ReconcileClipRecommendations(ctx, clips.ReconcileDeps{
				Now:                 s.Now,
				FindDue:             s.FindDueRecommendations,
				UpdateRetryDeadline: s.UpdateRetryDeadline,
				Enqueue: func(ctx context.Context, input queue.EnqueueInput) (queue.EnqueueResult, error) {
					return s.qclient.Enqueue(ctx, input)
				},
			}, clips.ReconcileOptions{
				BatchSize:      int(batchSize),
				Interval:       s.cfg.ReconciliationInterval,
				ShouldContinue: shouldContinue,
			})
		},
		Log:         s,
		RequestStop: requestStop,
	}
}

// --- Redis adapters ---

type redisCreditCache struct{ client redis.UniversalClient }

func (c *redisCreditCache) Get(ctx context.Context, key string) (string, error) {
	if c == nil || c.client == nil {
		return "", errors.New("cache client is not configured")
	}
	value, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return value, err
}

func (c *redisCreditCache) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("cache client is not configured")
	}
	return c.client.Eval(ctx, script, keys, args...).Result()
}

func (c *redisCreditCache) Exists(ctx context.Context, key string) (int64, error) {
	if c == nil || c.client == nil {
		return 0, errors.New("cache client is not configured")
	}
	return c.client.Exists(ctx, key).Result()
}

type redisCheckpointCache struct{ client redis.UniversalClient }

func (c *redisCheckpointCache) Get(ctx context.Context, key string) (string, error) {
	if c == nil || c.client == nil {
		return "", errors.New("cache client is not configured")
	}
	value, err := c.client.Get(ctx, key).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return value, err
}

func (c *redisCheckpointCache) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if c == nil || c.client == nil {
		return errors.New("cache client is not configured")
	}
	return c.client.Set(ctx, key, value, ttl).Err()
}

type redisLease struct{ client redis.UniversalClient }

func (l *redisLease) Acquire(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redisadapter.AcquireLease(ctx, l.client, key, token, ttl)
}

func (l *redisLease) Renew(ctx context.Context, key, token string, ttl time.Duration) (bool, error) {
	return redisadapter.RenewLease(ctx, l.client, key, token, ttl)
}

func (l *redisLease) Release(ctx context.Context, key, token string) error {
	return redisadapter.ReleaseLease(ctx, l.client, key, token)
}

func redisResultInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int64:
		return typed, true
	case int:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case uint64:
		return int64(typed), true
	case float64:
		return int64(typed), true
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		return parsed, err == nil
	case []byte:
		parsed, err := strconv.ParseInt(strings.TrimSpace(string(typed)), 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

type redisClaimTransport struct {
	client        redis.UniversalClient
	lockKey       string
	processingKey string
	deadLetterKey string
	queueKey      string
}

func (t *redisClaimTransport) requireClient() (redis.UniversalClient, error) {
	if t == nil || t.client == nil {
		return nil, errors.New("cache client is not configured")
	}
	return t.client, nil
}

func (t *redisClaimTransport) Acknowledge(ctx context.Context, owner, raw string) (int64, bool, error) {
	client, err := t.requireClient()
	if err != nil {
		return 0, false, err
	}
	result, err := client.Eval(ctx, clips.ClipClaimAcknowledgeLua, []string{t.lockKey, t.processingKey}, owner, raw).Result()
	if err != nil {
		return 0, false, err
	}
	value, ok := redisResultInt(result)
	if !ok {
		return 0, true, nil
	}
	if value == -1 {
		return value, false, nil
	}
	return value, true, nil
}

func (t *redisClaimTransport) Requeue(ctx context.Context, owner, raw, replacement string) (int64, bool, error) {
	client, err := t.requireClient()
	if err != nil {
		return 0, false, err
	}
	result, err := client.Eval(ctx, clips.ClipClaimRequeueLua, []string{t.lockKey, t.processingKey, t.queueKey}, owner, raw, replacement).Result()
	if err != nil {
		return 0, false, err
	}
	value, ok := redisResultInt(result)
	if !ok {
		return 0, true, nil
	}
	if value == -1 {
		return value, false, nil
	}
	return value, true, nil
}

func (t *redisClaimTransport) DeadLetter(ctx context.Context, owner, raw, deadPayload string) (int64, bool, error) {
	client, err := t.requireClient()
	if err != nil {
		return 0, false, err
	}
	result, err := client.Eval(ctx, clips.ClipClaimDeadLetterLua, []string{t.lockKey, t.processingKey, t.deadLetterKey}, owner, raw, deadPayload).Result()
	if err != nil {
		return 0, false, err
	}
	value, ok := redisResultInt(result)
	if !ok {
		return 0, true, nil
	}
	if value == -1 {
		return value, false, nil
	}
	return value, true, nil
}

func (t *redisClaimTransport) RecoverOne(ctx context.Context, owner string) (string, bool, error) {
	client, err := t.requireClient()
	if err != nil {
		return "", false, err
	}
	result, err := client.Eval(ctx, clips.ClipClaimRecoverLua, []string{t.lockKey, t.processingKey, t.queueKey}, owner).Result()
	if err != nil {
		return "", false, err
	}
	if result == nil {
		return "", true, nil
	}
	if value, ok := redisResultInt(result); ok {
		if value == -1 {
			return "", false, nil
		}
		return "", true, nil
	}
	switch typed := result.(type) {
	case string:
		return typed, true, nil
	case []byte:
		return string(typed), true, nil
	case bool:
		if typed {
			return "1", true, nil
		}
		return "", true, nil
	default:
		return "", true, nil
	}
}

func (t *redisClaimTransport) PushDeadLetter(ctx context.Context, payload string) error {
	client, err := t.requireClient()
	if err != nil {
		return err
	}
	return client.RPush(ctx, t.deadLetterKey, payload).Err()
}

func (t *redisClaimTransport) BLMove(ctx context.Context, timeout time.Duration) (string, error) {
	client, err := t.requireClient()
	if err != nil {
		return "", err
	}
	// Server timeout keeps the exact integer seconds from the worker config;
	// the extra read margin avoids a client-read race at the timeout boundary.
	result, err := client.BLMove(ctx, t.queueKey, t.processingKey, "RIGHT", "LEFT", timeout+500*time.Millisecond).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return result, nil
}

// --- Durable queue adapter ---

type durableAdapter struct{ client *queue.Client }

func (d *durableAdapter) Claim(ctx context.Context, job queue.Job, owner string) (queue.ClaimResult, error) {
	return d.client.Claim(ctx, job, clips.ClipRecommendationsQueueKey, owner)
}

func (d *durableAdapter) Complete(ctx context.Context, claim queue.Claim) (bool, error) {
	return d.client.Complete(ctx, claim)
}

func (d *durableAdapter) Retry(ctx context.Context, claim queue.Claim, job queue.Job, due time.Time) (bool, error) {
	return d.client.Retry(ctx, claim, job, due)
}

func (d *durableAdapter) Dead(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	return d.client.Dead(ctx, claim, reason)
}

func (d *durableAdapter) Uncertain(ctx context.Context, claim queue.Claim, reason string) (bool, error) {
	return d.client.Uncertain(ctx, claim, reason)
}

func (d *durableAdapter) Renew(ctx context.Context, claim queue.Claim) (bool, error) {
	return d.client.Renew(ctx, claim)
}

func (d *durableAdapter) AssertActive(ctx context.Context, claim queue.Claim) (bool, error) {
	return d.client.AssertActive(ctx, claim)
}

func (d *durableAdapter) Recover(ctx context.Context) (queue.RecoverResult, error) {
	return d.client.Recover(ctx, clips.ClipRecommendationsQueueKey, queue.RecoverOptions{Limit: 100})
}

// --- Mongo enrichment/decoding ---

func mongoID(id string) any {
	if oid, err := bson.ObjectIDFromHex(id); err == nil {
		return oid
	}
	return id
}

func idString(value any) string {
	switch typed := value.(type) {
	case bson.ObjectID:
		return typed.Hex()
	case string:
		return typed
	case nil:
		return ""
	default:
		return ""
	}
}

func timeValue(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}

func timePtrValue(value any) *time.Time {
	switch typed := value.(type) {
	case nil:
		return nil
	case time.Time:
		copyTime := typed
		return &copyTime
	case *time.Time:
		if typed == nil {
			return nil
		}
		copyTime := *typed
		return &copyTime
	case bson.DateTime:
		copyTime := typed.Time()
		return &copyTime
	case string:
		if typed == "" {
			return nil
		}
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, typed); err == nil {
				return &parsed
			}
		}
		return nil
	default:
		return nil
	}
}

func recommendationFromDoc(raw bson.M) *clips.Recommendation {
	if raw == nil {
		return nil
	}
	rec := &clips.Recommendation{
		ID:                        idString(doc.Get(raw, "_id")),
		ChannelID:                 doc.String(raw, "channelID"),
		Channel:                   doc.String(raw, "channel"),
		SessionID:                 doc.String(raw, "sessionID"),
		StreamID:                  doc.String(raw, "streamID"),
		VodID:                     doc.String(raw, "vodID"),
		VodURL:                    doc.String(raw, "vodUrl"),
		Source:                    doc.String(raw, "source"),
		Status:                    doc.String(raw, "status"),
		RequestedBy:               doc.String(raw, "requestedBy"),
		QueueJobID:                doc.String(raw, "queueJobID"),
		ModelID:                   doc.String(raw, "modelID"),
		VodDurationMinutes:        doc.Float(raw, "vodDurationMinutes"),
		CostCredits:               doc.Float(raw, "costCredits"),
		BillingStatus:             doc.String(raw, "billingStatus"),
		ChargeError:               doc.String(raw, "chargeError"),
		ChargedAt:                 timePtrValue(doc.Get(raw, "chargedAt")),
		AnalysisCompletedAt:       timePtrValue(doc.Get(raw, "analysisCompletedAt")),
		BillingAttemptCount:       doc.Float(raw, "billingAttemptCount"),
		BillingLastAttemptAt:      timePtrValue(doc.Get(raw, "billingLastAttemptAt")),
		BillingNextRetryAt:        timePtrValue(doc.Get(raw, "billingNextRetryAt")),
		NotificationStatus:        doc.String(raw, "notificationStatus"),
		NotificationError:         doc.String(raw, "notificationError"),
		NotificationLastAttempt:   timePtrValue(doc.Get(raw, "notificationLastAttemptAt")),
		NotificationNextRetryAt:   timePtrValue(doc.Get(raw, "notificationNextRetryAt")),
		NotifiedAt:                timePtrValue(doc.Get(raw, "notifiedAt")),
		PreviewCleanupPending:     doc.Bool(raw, "previewCleanupPending"),
		PreviewCleanupError:       doc.String(raw, "previewCleanupError"),
		PreviewCleanupNextRetryAt: timePtrValue(doc.Get(raw, "previewCleanupNextRetryAt")),
		CandidateCount:            doc.Float(raw, "candidateCount"),
		ApprovedCount:             doc.Float(raw, "approvedCount"),
		ErrorMessage:              doc.String(raw, "errorMessage"),
		StartedAt:                 timePtrValue(doc.Get(raw, "startedAt")),
		CompletedAt:               timePtrValue(doc.Get(raw, "completedAt")),
		CreatedAt:                 doc.Time(raw, "created_at"),
		UpdatedAt:                 doc.Time(raw, "updated_at"),
		Candidates:                []clips.Candidate{},
	}
	if payloadMap := doc.Map(raw, "notificationPayload"); payloadMap != nil {
		to := make([]string, 0)
		if values := doc.Array(payloadMap, "to"); values != nil {
			for _, item := range values {
				if text, ok := item.(string); ok {
					to = append(to, text)
				}
			}
		}
		rec.NotificationPayload = &clips.NotificationPayload{
			From:    doc.String(payloadMap, "from"),
			To:      to,
			Subject: doc.String(payloadMap, "subject"),
			HTML:    doc.String(payloadMap, "html"),
			Text:    doc.String(payloadMap, "text"),
		}
	}
	if candidates := doc.Array(raw, "candidates"); candidates != nil {
		for _, item := range candidates {
			candidateMap := doc.Map(item)
			if candidateMap == nil {
				continue
			}
			rec.Candidates = append(rec.Candidates, clips.Candidate{
				ID:              idString(doc.Get(candidateMap, "_id")),
				StartSeconds:    doc.Float(candidateMap, "startSeconds"),
				EndSeconds:      doc.Float(candidateMap, "endSeconds"),
				Reason:          doc.String(candidateMap, "reason"),
				AudioConfidence: doc.Float(candidateMap, "audioConfidence"),
				VideoApproved:   doc.Bool(candidateMap, "videoApproved"),
				VideoWhy:        doc.String(candidateMap, "videoWhy"),
				S3Key:           doc.String(candidateMap, "s3Key"),
				PreviewURL:      doc.String(candidateMap, "previewUrl"),
				Status:          doc.String(candidateMap, "status"),
				TwitchClipID:    doc.String(candidateMap, "twitchClipID"),
				CreatedAt:       doc.Time(candidateMap, "created_at"),
			})
		}
	}
	return rec
}

func recommendationToDoc(rec *clips.Recommendation) bson.M {
	document := bson.M{
		"_id":                       mongoID(rec.ID),
		"channelID":                 rec.ChannelID,
		"channel":                   rec.Channel,
		"sessionID":                 rec.SessionID,
		"streamID":                  rec.StreamID,
		"vodID":                     rec.VodID,
		"vodUrl":                    rec.VodURL,
		"source":                    rec.Source,
		"status":                    rec.Status,
		"requestedBy":               rec.RequestedBy,
		"modelID":                   rec.ModelID,
		"vodDurationMinutes":        rec.VodDurationMinutes,
		"costCredits":               rec.CostCredits,
		"billingStatus":             rec.BillingStatus,
		"chargeError":               rec.ChargeError,
		"chargedAt":                 timeValue(rec.ChargedAt),
		"analysisCompletedAt":       timeValue(rec.AnalysisCompletedAt),
		"billingAttemptCount":       rec.BillingAttemptCount,
		"billingLastAttemptAt":      timeValue(rec.BillingLastAttemptAt),
		"billingNextRetryAt":        timeValue(rec.BillingNextRetryAt),
		"notificationStatus":        rec.NotificationStatus,
		"notificationError":         rec.NotificationError,
		"notificationLastAttemptAt": timeValue(rec.NotificationLastAttempt),
		"notificationNextRetryAt":   timeValue(rec.NotificationNextRetryAt),
		"notifiedAt":                timeValue(rec.NotifiedAt),
		"previewCleanupPending":     rec.PreviewCleanupPending,
		"previewCleanupError":       rec.PreviewCleanupError,
		"previewCleanupNextRetryAt": timeValue(rec.PreviewCleanupNextRetryAt),
		"candidateCount":            rec.CandidateCount,
		"approvedCount":             rec.ApprovedCount,
		"errorMessage":              rec.ErrorMessage,
		"startedAt":                 timeValue(rec.StartedAt),
		"completedAt":               timeValue(rec.CompletedAt),
		"created_at":                rec.CreatedAt,
		"updated_at":                rec.UpdatedAt,
	}
	if rec.QueueJobID != "" {
		document["queueJobID"] = rec.QueueJobID
	}
	if rec.NotificationPayload != nil {
		to := rec.NotificationPayload.To
		if to == nil {
			to = []string{}
		}
		document["notificationPayload"] = bson.M{
			"from":    rec.NotificationPayload.From,
			"to":      to,
			"subject": rec.NotificationPayload.Subject,
			"html":    rec.NotificationPayload.HTML,
			"text":    rec.NotificationPayload.Text,
		}
	}
	candidates := make(bson.A, 0, len(rec.Candidates))
	for _, candidate := range rec.Candidates {
		candidates = append(candidates, bson.M{
			"_id":             mongoID(candidate.ID),
			"startSeconds":    candidate.StartSeconds,
			"endSeconds":      candidate.EndSeconds,
			"reason":          candidate.Reason,
			"audioConfidence": candidate.AudioConfidence,
			"videoApproved":   candidate.VideoApproved,
			"videoWhy":        candidate.VideoWhy,
			"s3Key":           candidate.S3Key,
			"previewUrl":      candidate.PreviewURL,
			"status":          candidate.Status,
			"twitchClipID":    candidate.TwitchClipID,
			"created_at":      candidate.CreatedAt,
		})
	}
	document["candidates"] = candidates
	return document
}

func userFromDoc(raw bson.M) *clips.User {
	if raw == nil {
		return nil
	}
	planTier := doc.String(raw, "plan_tier")
	if planTier == "" {
		planTier = "free"
	}
	user := &clips.User{
		Name:            doc.String(raw, "name"),
		Email:           doc.String(raw, "email"),
		Language:        doc.String(raw, "language"),
		PolarCustomerID: doc.String(raw, "polar_sh_customer_id"),
		PlanTier:        planTier,
		PlanEventAt:     timePtrValue(doc.Get(raw, "polar_plan_event_at")),
		PlanEventKey:    doc.String(raw, "polar_plan_event_key"),
		Accounts:        []clips.UserAccount{},
	}
	if accounts := doc.Array(raw, "accounts"); accounts != nil {
		for _, item := range accounts {
			accountMap := doc.Map(item)
			if accountMap == nil {
				continue
			}
			user.Accounts = append(user.Accounts, clips.UserAccount{
				Type:  doc.String(accountMap, "type"),
				ID:    doc.String(accountMap, "id"),
				Name:  doc.String(accountMap, "name"),
				Email: doc.String(accountMap, "email"),
			})
		}
	}
	return user
}

// --- clips.RecommendationStore / clips.UserStore ---

func (s *store) FindRecommendationByQueueJobID(ctx context.Context, queueJobID string) (*clips.Recommendation, error) {
	var raw bson.M
	err := s.recs.FindOne(ctx, bson.M{"queueJobID": queueJobID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return recommendationFromDoc(raw), nil
}

func (s *store) CreateRecommendation(ctx context.Context, rec *clips.Recommendation) error {
	if rec.ID == "" {
		rec.ID = clips.NewRecommendationID()
	}
	now := s.Now()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}
	_, err := s.recs.InsertOne(ctx, recommendationToDoc(rec))
	return err
}

func (s *store) SaveRecommendation(ctx context.Context, rec *clips.Recommendation) error {
	if rec == nil || rec.ID == "" {
		return errors.New("clip recommendation ID is required")
	}
	rec.UpdatedAt = s.Now()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = rec.UpdatedAt
	}
	result, err := s.recs.ReplaceOne(ctx, bson.M{"_id": mongoID(rec.ID)}, recommendationToDoc(rec))
	if err != nil {
		return err
	}
	if result.MatchedCount == 0 {
		return errors.New("Clip recommendation document not found")
	}
	return nil
}

func (s *store) SetZeroCandidatesFailed(ctx context.Context, recommendationID, message string, completedAt time.Time) error {
	_, err := s.recs.UpdateOne(ctx, bson.M{"_id": mongoID(recommendationID)}, bson.M{
		"$set": bson.M{
			"status":       "failed",
			"errorMessage": message,
			"completedAt":  completedAt,
			"updated_at":   s.Now(),
		},
	})
	return err
}

func (s *store) MarkNotificationFailedIfUnsent(ctx context.Context, recommendationID, message string, nextRetryAt time.Time) error {
	_, err := s.recs.UpdateOne(ctx, bson.M{
		"_id":                mongoID(recommendationID),
		"notificationStatus": bson.M{"$nin": bson.A{"sent", "not_required"}},
	}, bson.M{
		"$set": bson.M{
			"notificationStatus":      "failed",
			"notificationError":       message,
			"notificationNextRetryAt": nextRetryAt,
			"updated_at":              s.Now(),
		},
	})
	return err
}

func (s *store) SetBillingFailed(ctx context.Context, recommendationID, message string, nextRetryAt time.Time) error {
	_, err := s.recs.UpdateOne(ctx, bson.M{"_id": mongoID(recommendationID)}, bson.M{
		"$set": bson.M{
			"billingStatus":      "failed",
			"chargeError":        message,
			"billingNextRetryAt": nextRetryAt,
			"updated_at":         s.Now(),
		},
	})
	return err
}

func (s *store) FindAndMarkPreAnalysisFailed(ctx context.Context, recommendationID, message string, completedAt, nextRetryAt time.Time) (*clips.Recommendation, error) {
	var raw bson.M
	err := s.recs.FindOneAndUpdate(ctx, bson.M{
		"_id":                 mongoID(recommendationID),
		"analysisCompletedAt": nil,
		"billingStatus":       bson.M{"$ne": "charged"},
	}, bson.M{
		"$set": bson.M{
			"status":                    "failed",
			"errorMessage":              message,
			"completedAt":               completedAt,
			"previewCleanupPending":     true,
			"previewCleanupNextRetryAt": nextRetryAt,
			"updated_at":                s.Now(),
		},
	}, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return recommendationFromDoc(raw), nil
}

func (s *store) CreateFailedRecommendation(ctx context.Context, rec *clips.Recommendation) error {
	if rec.ID == "" {
		rec.ID = clips.NewRecommendationID()
	}
	now := s.Now()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}
	_, err := s.recs.InsertOne(ctx, recommendationToDoc(rec))
	return err
}

func (s *store) UpdateLastAnalyzedAt(ctx context.Context, channelID string, now time.Time) error {
	_, err := s.configs.UpdateOne(ctx, bson.M{"channelID": channelID}, bson.M{
		"$set": bson.M{
			"lastAnalyzedAt": now,
			"updated_at":     now,
		},
		"$setOnInsert": bson.M{
			"channelID":          channelID,
			"autoAnalyzeEnabled": false,
			"created_at":         now,
		},
	}, options.UpdateOne().SetUpsert(true))
	return err
}

func (s *store) FindUserByChannelID(ctx context.Context, channelID string) (*clips.User, error) {
	var raw bson.M
	err := s.users.FindOne(ctx, bson.M{
		"accounts": bson.M{"$elemMatch": bson.M{"id": channelID, "type": "twitch"}},
	}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return userFromDoc(raw), nil
}

func (s *store) getCurrentPlan(ctx context.Context, channelID, customerID string) (*clips.User, error) {
	filter := bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}}
	if customerID != "" {
		filter["polar_sh_customer_id"] = customerID
	}
	projection := bson.D{
		{Key: "_id", Value: 1},
		{Key: "plan_tier", Value: 1},
		{Key: "polar_sh_customer_id", Value: 1},
		{Key: "polar_plan_event_at", Value: 1},
		{Key: "polar_plan_event_key", Value: 1},
	}
	var raw bson.M
	err := s.users.FindOne(ctx, filter, options.FindOne().SetProjection(projection)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return userFromDoc(raw), nil
}

// --- Reconciliation store ---

func (s *store) FindDueRecommendations(ctx context.Context, now time.Time, limit int64) ([]clips.RecommendationSnapshot, error) {
	dueOr := func(field string) bson.A {
		return bson.A{
			bson.M{field: nil},
			bson.M{field: bson.M{"$lte": now}},
		}
	}
	filter := bson.M{
		"queueJobID": bson.M{"$type": "string", "$ne": ""},
		"$or": bson.A{
			bson.M{
				"status":              "completed",
				"analysisCompletedAt": bson.M{"$ne": nil},
				"$or": bson.A{
					bson.M{
						"billingStatus": bson.M{"$in": bson.A{"pending", "failed"}},
						"$or":           dueOr("billingNextRetryAt"),
					},
					bson.M{
						"billingStatus":      "charged",
						"notificationStatus": bson.M{"$in": bson.A{"pending", "failed"}},
						"$or":                dueOr("notificationNextRetryAt"),
					},
				},
			},
			bson.M{
				"status":                "failed",
				"analysisCompletedAt":   nil,
				"billingStatus":         bson.M{"$ne": "charged"},
				"previewCleanupPending": true,
				"$or":                   dueOr("previewCleanupNextRetryAt"),
			},
		},
	}
	projection := bson.D{
		{Key: "queueJobID", Value: 1},
		{Key: "channelID", Value: 1},
		{Key: "channel", Value: 1},
		{Key: "sessionID", Value: 1},
		{Key: "streamID", Value: 1},
		{Key: "vodID", Value: 1},
		{Key: "vodUrl", Value: 1},
		{Key: "vodDurationMinutes", Value: 1},
		{Key: "source", Value: 1},
		{Key: "status", Value: 1},
		{Key: "billingStatus", Value: 1},
		{Key: "notificationStatus", Value: 1},
		{Key: "billingNextRetryAt", Value: 1},
		{Key: "notificationNextRetryAt", Value: 1},
		{Key: "previewCleanupNextRetryAt", Value: 1},
	}
	cursor, err := s.recs.Find(ctx, filter, options.Find().
		SetSort(bson.D{{Key: "updated_at", Value: 1}}).
		SetLimit(limit).
		SetProjection(projection))
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = cursor.Close(closeCtx)
	}()
	snapshots := make([]clips.RecommendationSnapshot, 0)
	for cursor.Next(ctx) {
		var raw bson.M
		if err := cursor.Decode(&raw); err != nil {
			return nil, err
		}
		snapshots = append(snapshots, clips.RecommendationSnapshot{
			ID:                        idString(doc.Get(raw, "_id")),
			QueueJobID:                doc.String(raw, "queueJobID"),
			ChannelID:                 doc.String(raw, "channelID"),
			Channel:                   doc.String(raw, "channel"),
			SessionID:                 doc.String(raw, "sessionID"),
			StreamID:                  doc.String(raw, "streamID"),
			VodID:                     doc.String(raw, "vodID"),
			VodURL:                    doc.String(raw, "vodUrl"),
			VodDurationMinutes:        doc.Float(raw, "vodDurationMinutes"),
			Source:                    doc.String(raw, "source"),
			Status:                    doc.String(raw, "status"),
			BillingStatus:             doc.String(raw, "billingStatus"),
			NotificationStatus:        doc.String(raw, "notificationStatus"),
			BillingNextRetryAt:        timePtrValue(doc.Get(raw, "billingNextRetryAt")),
			NotificationNextRetryAt:   timePtrValue(doc.Get(raw, "notificationNextRetryAt")),
			PreviewCleanupNextRetryAt: timePtrValue(doc.Get(raw, "previewCleanupNextRetryAt")),
		})
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	return snapshots, nil
}

func (s *store) UpdateRetryDeadline(ctx context.Context, id, status, billingStatus, retryField string, expected *time.Time, next time.Time) error {
	var expectedValue any
	if expected != nil {
		expectedValue = *expected
	}
	filter := bson.M{
		"_id":           mongoID(id),
		"status":        status,
		"billingStatus": billingStatus,
		retryField:      expectedValue,
	}
	_, err := s.recs.UpdateOne(ctx, filter, bson.M{
		"$set": bson.M{
			retryField:   next,
			"updated_at": s.Now(),
		},
	})
	return err
}

// --- clips.PreviewOperations ---

func (s *store) UploadPreviewClip(ctx context.Context, channelID, recommendationID, candidateID, filePath string) (clips.PreviewUpload, error) {
	body, err := os.ReadFile(filePath)
	if err != nil {
		return clips.PreviewUpload{}, err
	}
	key := "clip-recommendations/" + channelID + "/" + recommendationID + "/" + candidateID + ".mp4"
	if err := s.s3.PutObject(ctx, key, body, "video/mp4", "public-read", "private, max-age=86400"); err != nil {
		return clips.PreviewUpload{}, err
	}
	return clips.PreviewUpload{Key: key, URL: s.s3.PublicObjectURL(key)}, nil
}

func (s *store) DeleteClipRecommendationPreviews(ctx context.Context, rec *clips.Recommendation) error {
	return clips.DeleteClipRecommendationPreviews(ctx, clips.PreviewRecordFromRecommendation(rec), func(ctx context.Context, keys []string) (*clips.DeleteObjectsResult, error) {
		return s.s3.DeleteObjects(ctx, keys)
	})
}
