package queue

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// LeaseDuration is DURABLE_CRON_LEASE_MS: how long a claim stays valid
// without renewal. Workers renew every minute.
const LeaseDuration = 5 * time.Minute

const (
	republishInterval = 30 * time.Second
	maxDateMillis     = 8.64e15
)

// Claim fences one processing attempt. Every transition must present the
// same owner and token before the lease expires.
type Claim struct {
	IntentID bson.ObjectID
	QueueKey string
	Owner    string
	Token    string
}

// ClaimStatus is the outcome of Claim.
type ClaimStatus string

const (
	Claimed  ClaimStatus = "claimed"
	Busy     ClaimStatus = "busy"     // queued but not due, or processing elsewhere
	Terminal ClaimStatus = "terminal" // completed, dead, uncertain or legacy accepted
)

// ClaimResult carries the canonical payload. Claim is set only when Status
// is Claimed; workers must process Job, not the physical payload.
type ClaimResult struct {
	Status ClaimStatus
	Job    Job
	Claim  Claim
}

// PrepareOptions are prepareDurableCronJob options.
type PrepareOptions struct {
	DedupeSeconds  int64
	AcceptanceKey  string // must equal AutomaticKey(job) when set
	LegacyAccepted bool   // an old Redis acceptance marker exists
}

// Prepared is the accepted intent state for a producer.
type Prepared struct {
	Job      Job
	Created  bool
	Accepted bool
	Status   Status
}

// RecoverResult counts one bounded recovery pass.
type RecoverResult struct {
	Examined  int
	Published int
	Uncertain int
}

// Full reports whether any phase hit the batch limit, so recovery should
// run again immediately (nextRecoveryAt = 0 in the workers).
func (r RecoverResult) Full(limit int) bool {
	limit = min(limit, maxRecoveryBatch)
	return r.Examined == limit || r.Uncertain == limit
}

// ErrClaimLost means a durable transition no longer matched the claim.
var ErrClaimLost = errors.New("queue: durable cron job claim lost")

// AutomaticKey is durableAutomaticAcceptanceKey: stream-offline jobs with
// a session and channel get a permanent acceptance identity.
func AutomaticKey(job Job) string {
	session := doc.Trimmed(job.Data, "sessionID")
	channel := doc.TrimSpace(job.ChannelID)
	if doc.String(job.Data, "source") != "stream_offline" || session == "" || channel == "" {
		return ""
	}
	return AcceptedPrefix + ":" + job.Job + ":" + channel + ":" + session
}

func activeKey(job Job, queueKey string) string {
	dedupe := job.DedupeKey
	if dedupe == "" {
		dedupe = "job:" + job.ID
	}
	return queueKey + "\x00" + dedupe
}

// DueAt is when job may run: max(now, data.notBeforeUnix seconds).
func DueAt(job Job, now time.Time) time.Time {
	unix := job.NotBeforeUnix()
	if !doc.IsFinite(unix) || unix <= 0 {
		return now
	}
	// JavaScript dates end at ±8.64e15 ms; clamp instead of overflowing.
	ms := math.Min(math.Trunc(unix*1000), maxDateMillis)
	if ms > float64(now.UnixMilli()) {
		return time.UnixMilli(int64(ms)).UTC()
	}
	return now
}

func checkJob(job Job, queueKey string) error {
	if job.ID == "" || job.Job == "" || queueKey == "" || job.RequestedAt == "" {
		return errors.New("queue: invalid durable cron job identity")
	}
	return nil
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// set adds the mongoose timestamps update to fields.
func set(at time.Time, fields bson.M) bson.M {
	out := bson.M{"updatedAt": at}
	for key, value := range fields {
		out[key] = value
	}
	return out
}

var unsetLease = bson.M{"owner": 1, "token": 1, "leaseUntil": 1}

func (q *Queue) identity(ctx context.Context, store IntentStore, job Job, queueKey string) (*Intent, error) {
	predicates := bson.A{bson.M{"jobID": job.ID}}
	if automatic := AutomaticKey(job); automatic != "" {
		predicates = append(predicates, bson.M{"automaticKey": automatic})
	}
	predicates = append(predicates, bson.M{"activeKey": activeKey(job, queueKey)})
	return store.FindOne(ctx, bson.M{"queueKey": queueKey, "$or": predicates})
}

// Prepare durably accepts job before any Redis write. An existing active,
// uncertain or automatic intent is returned instead (created=false). An
// ordinary terminal intent whose dedupe window ended releases its
// activeKey so new work can be accepted; history is kept.
func (q *Queue) Prepare(ctx context.Context, job Job, queueKey string, options PrepareOptions) (Prepared, error) {
	if err := checkJob(job, queueKey); err != nil {
		return Prepared{}, err
	}
	store, err := q.intents(ctx)
	if err != nil {
		return Prepared{}, err
	}
	automatic := AutomaticKey(job)
	if options.AcceptanceKey != "" && options.AcceptanceKey != automatic {
		return Prepared{}, errors.New("queue: invalid automatic acceptance key")
	}
	if options.DedupeSeconds <= 0 {
		return Prepared{}, errors.New("queue: invalid dedupe duration")
	}
	key := activeKey(job, queueKey)
	for range 5 {
		existing, err := q.identity(ctx, store, job, queueKey)
		if err != nil {
			return Prepared{}, err
		}
		at := q.now()
		if existing != nil {
			// Automatic acceptance stays authoritative forever; active or
			// uncertain work never expires.
			if automatic == "" && existing.ActiveKey == key && existing.Status.Terminal() &&
				!existing.DedupeUntil.After(at) && existing.JobID != job.ID {
				if _, _, err := store.UpdateOne(ctx, bson.M{
					"_id": existing.ID, "activeKey": key, "status": existing.Status, "dedupeUntil": bson.M{"$lte": at},
				}, bson.M{"$set": set(at, nil), "$unset": bson.M{"activeKey": 1}}); err != nil {
					return Prepared{}, err
				}
				continue
			}
			return Prepared{Job: existing.Payload, Created: false, Accepted: true, Status: existing.Status}, nil
		}
		status := StatusQueued
		if automatic != "" && options.LegacyAccepted {
			status = StatusLegacyAccepted
		}
		eligible := DueAt(job, at)
		intent := &Intent{
			ID: bson.NewObjectID(), JobID: job.ID, QueueKey: queueKey, Payload: job, Status: status,
			AutomaticKey: automatic, ActiveKey: key, DedupeUntil: at.Add(time.Duration(options.DedupeSeconds) * time.Second),
			DueAt: eligible, NextPublishAt: eligible, CreatedAt: at, UpdatedAt: at,
		}
		err = store.Insert(ctx, intent)
		if err == nil {
			return Prepared{Job: job, Created: true, Accepted: true, Status: status}, nil
		}
		if !errors.Is(err, ErrDuplicate) {
			return Prepared{}, err
		}
	}
	return Prepared{}, errors.New("queue: unable to resolve concurrent durable cron job acceptance")
}

func (q *Queue) publishIntent(ctx context.Context, intent *Intent) (bool, error) {
	client, err := q.redis(ctx)
	if err != nil {
		return false, err
	}
	keys := []string{intent.QueueKey}
	if intent.AutomaticKey != "" {
		keys = append(keys, intent.AutomaticKey)
	}
	reply, err := client.Eval(ctx, PublishDurable, keys, Serialize(intent.Payload), strconv.Itoa(publishScanLimit))
	if err != nil {
		return false, err
	}
	return replyInt(reply) == 1, nil
}

// Publish pushes the accepted payload of a due queued intent to Redis. It
// returns false when the intent is not queued, not due, or the payload is
// already near the head of the queue.
func (q *Queue) Publish(ctx context.Context, job Job, queueKey string) (bool, error) {
	store, err := q.intents(ctx)
	if err != nil {
		return false, err
	}
	intent, err := q.identity(ctx, store, job, queueKey)
	if err != nil || intent == nil || intent.Status != StatusQueued || intent.DueAt.After(q.now()) {
		return false, err
	}
	return q.publishIntent(ctx, intent)
}

// Claim fences one delivery of job. A Redis payload without an intent (an
// old producer) is adopted first. Duplicate deliveries of the same intent
// get Busy or Terminal; only one caller gets Claimed.
func (q *Queue) Claim(ctx context.Context, job Job, queueKey, owner string) (ClaimResult, error) {
	if err := checkJob(job, queueKey); err != nil {
		return ClaimResult{}, err
	}
	store, err := q.intents(ctx)
	if err != nil {
		return ClaimResult{}, err
	}
	if owner == "" {
		return ClaimResult{}, errors.New("queue: durable cron job owner is required")
	}
	legacy := PrepareOptions{DedupeSeconds: legacyDedupeSeconds(q.deps.Vars, job)}
	intent, err := q.identity(ctx, store, job, queueKey)
	if err != nil {
		return ClaimResult{}, err
	}
	if intent == nil {
		if _, err := q.Prepare(ctx, job, queueKey, legacy); err != nil {
			return ClaimResult{}, err
		}
		if intent, err = q.identity(ctx, store, job, queueKey); err != nil {
			return ClaimResult{}, err
		}
	}
	if intent == nil {
		return ClaimResult{}, errors.New("queue: durable cron job adoption failed")
	}
	automatic := AutomaticKey(job)
	if automatic == "" && intent.JobID != job.ID && (intent.Status == StatusCompleted || intent.Status == StatusDead) &&
		!intent.DedupeUntil.After(q.now()) {
		// A new old-producer payload may reuse an expired ordinary dedupe
		// key, but only if it was requested after that window: a delayed
		// alias of the old acceptance must never become fresh work.
		if requested, ok := job.RequestedTime(); ok && !requested.Before(intent.DedupeUntil) {
			if _, err := q.Prepare(ctx, job, queueKey, legacy); err != nil {
				return ClaimResult{}, err
			}
			if intent, err = q.identity(ctx, store, job, queueKey); err != nil {
				return ClaimResult{}, err
			}
			if intent == nil {
				return ClaimResult{}, errors.New("queue: durable cron job readoption failed")
			}
		}
	}
	if intent.Status == StatusLegacyAccepted && intent.AutomaticKey == automatic {
		// A real old transport payload proves there is work; a bare old
		// marker does not. The CAS lets one payload become canonical.
		at := q.now()
		due := DueAt(job, at)
		adopted, err := store.FindOneAndUpdate(ctx, bson.M{"_id": intent.ID, "status": StatusLegacyAccepted},
			bson.M{"$set": set(at, bson.M{"status": StatusQueued, "payload": job.parsedUpdate(), "dueAt": due, "nextPublishAt": due})}, nil)
		if err != nil {
			return ClaimResult{}, err
		}
		if adopted == nil {
			if adopted, err = store.FindOne(ctx, bson.M{"_id": intent.ID}); err != nil {
				return ClaimResult{}, err
			}
		}
		if adopted == nil {
			return ClaimResult{}, errors.New("queue: durable cron job intent disappeared")
		}
		intent = adopted
	}
	at := q.now()
	if intent.Status == StatusQueued && !intent.DueAt.After(at) {
		token := q.deps.UUID()
		claimed, err := store.FindOneAndUpdate(ctx,
			bson.M{"_id": intent.ID, "queueKey": queueKey, "status": StatusQueued, "dueAt": bson.M{"$lte": at}},
			bson.M{"$set": set(at, bson.M{"status": StatusProcessing, "owner": owner, "token": token, "leaseUntil": at.Add(LeaseDuration)})}, nil)
		if err != nil {
			return ClaimResult{}, err
		}
		if claimed != nil {
			return ClaimResult{Status: Claimed, Job: claimed.Payload,
				Claim: Claim{IntentID: claimed.ID, QueueKey: queueKey, Owner: owner, Token: token}}, nil
		}
		if intent, err = store.FindOne(ctx, bson.M{"_id": intent.ID}); err != nil {
			return ClaimResult{}, err
		}
	}
	if intent == nil {
		return ClaimResult{}, errors.New("queue: durable cron job intent disappeared")
	}
	if intent.Status == StatusQueued || intent.Status == StatusProcessing {
		return ClaimResult{Status: Busy, Job: intent.Payload}, nil
	}
	return ClaimResult{Status: Terminal, Job: intent.Payload}, nil
}

func claimFilter(claim Claim, at time.Time) bson.M {
	return bson.M{"_id": claim.IntentID, "queueKey": claim.QueueKey, "status": StatusProcessing,
		"owner": claim.Owner, "token": claim.Token, "leaseUntil": bson.M{"$gt": at}}
}

func (q *Queue) transition(ctx context.Context, claim Claim, status Status, reason string) (bool, error) {
	store, err := q.intents(ctx)
	if err != nil {
		return false, err
	}
	at := q.now()
	_, modified, err := store.UpdateOne(ctx, claimFilter(claim, at),
		bson.M{"$set": set(at, bson.M{"status": status, "reason": reason}), "$unset": unsetLease})
	return modified == 1, err
}

// Complete marks a claimed intent completed. False means the claim was lost.
func (q *Queue) Complete(ctx context.Context, claim Claim) (bool, error) {
	return q.transition(ctx, claim, StatusCompleted, "")
}

// Dead marks a claimed intent permanently failed.
func (q *Queue) Dead(ctx context.Context, claim Claim, reason string) (bool, error) {
	return q.transition(ctx, claim, StatusDead, reason)
}

// Uncertain records an ambiguous outcome (an external effect may have
// happened). Uncertain intents are never replayed automatically.
func (q *Queue) Uncertain(ctx context.Context, claim Claim, reason string) (bool, error) {
	return q.transition(ctx, claim, StatusUncertain, reason)
}

// Retry reschedules a claimed intent for due with an updated payload (for
// example a higher attempt). The payload must keep the claimed job's id,
// name, channel and automatic identity.
func (q *Queue) Retry(ctx context.Context, claim Claim, job Job, due time.Time) (bool, error) {
	if err := checkJob(job, claim.QueueKey); err != nil {
		return false, err
	}
	if due.IsZero() {
		return false, errors.New("queue: invalid retry time")
	}
	store, err := q.intents(ctx)
	if err != nil {
		return false, err
	}
	at := q.now()
	due = doc.JSTime(due)
	filter := claimFilter(claim, at)
	filter["payload.id"] = job.ID
	filter["payload.job"] = job.Job
	filter["payload.channelID"] = nullable(job.ChannelID)
	filter["automaticKey"] = nullable(AutomaticKey(job))
	var payload bson.D
	if claim.QueueKey == ClipQueueKey {
		payload = job.parsedUpdate()
	} else {
		payload = job.document()
	}
	_, modified, err := store.UpdateOne(ctx, filter, bson.M{
		"$set":   set(at, bson.M{"status": StatusQueued, "payload": payload, "dueAt": due, "nextPublishAt": due}),
		"$unset": unsetLease,
	})
	return modified == 1, err
}

// Renew extends the claim lease. False means it was lost or expired.
func (q *Queue) Renew(ctx context.Context, claim Claim) (bool, error) {
	store, err := q.intents(ctx)
	if err != nil {
		return false, err
	}
	at := q.now()
	matched, _, err := store.UpdateOne(ctx, claimFilter(claim, at),
		bson.M{"$set": set(at, bson.M{"leaseUntil": at.Add(LeaseDuration)})})
	return matched == 1, err
}

// Active reports whether the claim is still the live owner.
func (q *Queue) Active(ctx context.Context, claim Claim) (bool, error) {
	store, err := q.intents(ctx)
	if err != nil {
		return false, err
	}
	return store.Exists(ctx, claimFilter(claim, q.now()))
}

// Recover runs one bounded recovery pass for queueKey (limit is capped at
// 100). First, processing intents whose lease expired become uncertain:
// the old process may have caused an external effect, so they are never
// claimed or replayed. Then due queued intents are republished, each at
// most every 30 seconds, oldest publish time first. Call it only while
// holding the worker lock.
func (q *Queue) Recover(ctx context.Context, queueKey string, limit int) (RecoverResult, error) {
	var result RecoverResult
	if queueKey == "" || limit < 1 {
		return result, errors.New("queue: invalid recovery scope")
	}
	store, err := q.intents(ctx)
	if err != nil {
		return result, err
	}
	limit = min(limit, maxRecoveryBatch)
	for range limit {
		at := q.now()
		changed, err := store.FindOneAndUpdate(ctx,
			bson.M{"queueKey": queueKey, "status": StatusProcessing, "leaseUntil": bson.M{"$lte": at}},
			bson.M{"$set": set(at, bson.M{"status": StatusUncertain, "reason": "processing lease expired"}), "$unset": unsetLease},
			bson.D{{Key: "leaseUntil", Value: 1}, {Key: "_id", Value: 1}})
		if err != nil {
			return result, err
		}
		if changed == nil {
			break
		}
		result.Uncertain++
	}
	for range limit {
		at := q.now()
		item, err := store.FindOneAndUpdate(ctx,
			bson.M{"queueKey": queueKey, "status": StatusQueued, "dueAt": bson.M{"$lte": at}, "nextPublishAt": bson.M{"$lte": at}},
			bson.M{"$set": set(at, bson.M{"nextPublishAt": at.Add(republishInterval)})},
			bson.D{{Key: "nextPublishAt", Value: 1}, {Key: "_id", Value: 1}})
		if err != nil {
			return result, err
		}
		if item == nil {
			break
		}
		result.Examined++
		published, err := q.publishIntent(ctx, item)
		if err != nil {
			return result, fmt.Errorf("queue: republish %s: %w", item.JobID, err)
		}
		if published {
			result.Published++
		}
	}
	return result, nil
}
