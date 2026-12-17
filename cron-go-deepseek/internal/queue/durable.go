package queue

import (
	"context"
	"errors"
	"strconv"
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func assertDurableJob(job Job, queueKey string) error {
	if job.ID == "" || job.Job == "" || queueKey == "" || job.RequestedAt == "" {
		return errors.New("Invalid durable cron job identity")
	}
	return nil
}

func (c *Client) identity(ctx context.Context, job Job, queueKey string) (*intentDocument, error) {
	st, err := c.requireStore()
	if err != nil {
		return nil, err
	}
	automaticKey := durableAutomaticAcceptanceKey(job)
	predicates := bson.A{bson.M{"jobID": job.ID}}
	if automaticKey != "" {
		predicates = append(predicates, bson.M{"automaticKey": automaticKey})
	}
	predicates = append(predicates, bson.M{"activeKey": activeKey(job, queueKey)})
	raw, found, err := st.FindOne(ctx, bson.M{"queueKey": queueKey, "$or": predicates})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	decoded := decodeIntent(raw)
	return &decoded, nil
}

func (c *Client) prepare(ctx context.Context, job Job, queueKey string, options PrepareOptions) (Prepared, error) {
	if err := assertDurableJob(job, queueKey); err != nil {
		return Prepared{}, err
	}
	if err := c.ensureInitialized(ctx); err != nil {
		return Prepared{}, err
	}
	st, err := c.requireStore()
	if err != nil {
		return Prepared{}, err
	}
	automaticKey := durableAutomaticAcceptanceKey(job)
	if options.AcceptanceKey != "" && options.AcceptanceKey != automaticKey {
		return Prepared{}, errors.New("Invalid automatic acceptance key")
	}
	if options.DedupeSeconds <= 0 {
		return Prepared{}, errors.New("Invalid dedupe duration")
	}
	key := activeKey(job, queueKey)
	for attempt := 0; attempt < 5; attempt++ {
		existing, err := c.identity(ctx, job, queueKey)
		if err != nil {
			return Prepared{}, err
		}
		at := c.nowTime()
		if existing != nil {
			terminal := existing.Status == StatusCompleted || existing.Status == StatusDead || existing.Status == StatusLegacyAccepted
			if automaticKey == "" && existing.ActiveKey == key && terminal &&
				!existing.DedupeUntil.After(at) && existing.JobID != job.ID {
				_, _, err := st.UpdateOne(ctx,
					bson.M{
						"_id":         existing.ID,
						"activeKey":   key,
						"status":      existing.Status,
						"dedupeUntil": bson.M{"$lte": at},
					},
					bson.M{
						"$set":   bson.M{"updatedAt": at},
						"$unset": bson.M{"activeKey": ""},
					})
				if err != nil {
					return Prepared{}, err
				}
				continue
			}
			return Prepared{
				Job:      existing.Payload,
				Created:  false,
				Accepted: true,
				Status:   existing.Status,
			}, nil
		}
		eligible := dueAt(job, at)
		status := StatusQueued
		if automaticKey != "" && options.LegacyAccepted {
			status = StatusLegacyAccepted
		}
		document := bson.M{
			"jobID":         job.ID,
			"queueKey":      queueKey,
			"payload":       jobToBSON(job),
			"status":        status,
			"activeKey":     key,
			"dedupeUntil":   at.Add(time.Duration(options.DedupeSeconds) * time.Second),
			"dueAt":         eligible,
			"nextPublishAt": eligible,
			"createdAt":     at,
			"updatedAt":     at,
		}
		if automaticKey != "" {
			document["automaticKey"] = automaticKey
		}
		if err := st.Insert(ctx, document); err != nil {
			if isDuplicateKeyError(err) {
				continue
			}
			return Prepared{}, err
		}
		return Prepared{
			Job:      job,
			Created:  true,
			Accepted: true,
			Status:   status,
		}, nil
	}
	return Prepared{}, errors.New("Unable to resolve concurrent durable cron job acceptance")
}

func (c *Client) publish(ctx context.Context, job Job, queueKey string) (bool, error) {
	intent, err := c.identity(ctx, job, queueKey)
	if err != nil {
		return false, err
	}
	if intent == nil || intent.Status != StatusQueued || intent.DueAt.After(c.nowTime()) {
		return false, nil
	}
	return c.publishIntent(ctx, *intent)
}

func (c *Client) publishIntent(ctx context.Context, intent intentDocument) (bool, error) {
	redisClient, err := c.requireRedis()
	if err != nil {
		return false, err
	}
	serialized, err := Serialize(intent.Payload)
	if err != nil {
		return false, err
	}
	keys := []string{intent.QueueKey}
	if intent.AutomaticKey != "" {
		keys = append(keys, intent.AutomaticKey)
	}
	result, err := redisClient.Eval(ctx, PublishDurableCronJobLua, keys, []string{
		serialized,
		strconv.Itoa(queueScanLimit),
	})
	if err != nil {
		return false, err
	}
	return result == 1, nil
}

func requestedAtReached(requestedAt string, dedupeUntil time.Time) bool {
	millis, ok := parseRequestedAtMillis(requestedAt)
	if !ok {
		return false
	}
	return millis >= dedupeUntil.UnixMilli()
}

func (c *Client) claim(ctx context.Context, job Job, queueKey, owner string) (ClaimResult, error) {
	if err := assertDurableJob(job, queueKey); err != nil {
		return ClaimResult{}, err
	}
	if err := c.ensureInitialized(ctx); err != nil {
		return ClaimResult{}, err
	}
	st, err := c.requireStore()
	if err != nil {
		return ClaimResult{}, err
	}
	if owner == "" {
		return ClaimResult{}, errors.New("Durable cron job owner is required")
	}
	intent, err := c.identity(ctx, job, queueKey)
	if err != nil {
		return ClaimResult{}, err
	}
	if intent == nil {
		if _, err := c.prepare(ctx, job, queueKey, PrepareOptions{DedupeSeconds: legacyDedupeSeconds(job)}); err != nil {
			return ClaimResult{}, err
		}
		intent, err = c.identity(ctx, job, queueKey)
		if err != nil {
			return ClaimResult{}, err
		}
	}
	if intent == nil {
		return ClaimResult{}, errors.New("Durable cron job adoption failed")
	}
	automaticKey := durableAutomaticAcceptanceKey(job)
	if automaticKey == "" && intent.JobID != job.ID &&
		(intent.Status == StatusCompleted || intent.Status == StatusDead) &&
		!intent.DedupeUntil.After(c.nowTime()) &&
		requestedAtReached(job.RequestedAt, intent.DedupeUntil) {
		if _, err := c.prepare(ctx, job, queueKey, PrepareOptions{DedupeSeconds: legacyDedupeSeconds(job)}); err != nil {
			return ClaimResult{}, err
		}
		intent, err = c.identity(ctx, job, queueKey)
		if err != nil {
			return ClaimResult{}, err
		}
		if intent == nil {
			return ClaimResult{}, errors.New("Durable cron job readoption failed")
		}
	}
	if intent.Status == StatusLegacyAccepted && intent.AutomaticKey == automaticKey {
		firstDue := dueAt(job, c.nowTime())
		secondDue := dueAt(job, c.nowTime())
		raw, found, err := st.FindOneAndUpdate(ctx,
			bson.M{"_id": intent.ID, "status": StatusLegacyAccepted},
			bson.M{"$set": bson.M{
				"status":        StatusQueued,
				"payload":       jobToBSON(job),
				"dueAt":         firstDue,
				"nextPublishAt": secondDue,
				"updatedAt":     c.nowTime(),
			}},
			nil)
		if err != nil {
			return ClaimResult{}, err
		}
		if found {
			adopted := decodeIntent(raw)
			intent = &adopted
		} else {
			raw, found, err = st.FindByID(ctx, intent.ID)
			if err != nil {
				return ClaimResult{}, err
			}
			if found {
				existing := decodeIntent(raw)
				intent = &existing
			} else {
				intent = nil
			}
		}
	}
	at := c.nowTime()
	if intent != nil && intent.Status == StatusQueued && !intent.DueAt.After(at) {
		token := c.nextUUID()
		raw, found, err := st.FindOneAndUpdate(ctx,
			bson.M{
				"_id":      intent.ID,
				"queueKey": queueKey,
				"status":   StatusQueued,
				"dueAt":    bson.M{"$lte": at},
			},
			bson.M{"$set": bson.M{
				"status":     StatusProcessing,
				"owner":      owner,
				"token":      token,
				"leaseUntil": at.Add(time.Duration(DurableCronLeaseMS) * time.Millisecond),
				"updatedAt":  at,
			}},
			nil)
		if err != nil {
			return ClaimResult{}, err
		}
		if found {
			claimed := decodeIntent(raw)
			return ClaimResult{
				Status: ClaimStatusClaimed,
				Job:    claimed.Payload,
				Claim: &Claim{
					IntentID: doc.IDString(claimed.ID),
					QueueKey: queueKey,
					Owner:    owner,
					Token:    token,
				},
			}, nil
		}
		raw, found, err = st.FindByID(ctx, intent.ID)
		if err != nil {
			return ClaimResult{}, err
		}
		if found {
			existing := decodeIntent(raw)
			intent = &existing
		} else {
			intent = nil
		}
	}
	if intent == nil {
		return ClaimResult{}, errors.New("Durable cron job intent disappeared")
	}
	status := ClaimStatusTerminal
	if intent.Status == StatusQueued || intent.Status == StatusProcessing {
		status = ClaimStatusBusy
	}
	return ClaimResult{Status: status, Job: intent.Payload}, nil
}

func claimFilter(claim Claim, at time.Time) bson.M {
	var intentID any = claim.IntentID
	if id, ok := doc.ObjectIDFromValue(claim.IntentID); ok {
		intentID = id
	}
	return bson.M{
		"_id":        intentID,
		"queueKey":   claim.QueueKey,
		"status":     StatusProcessing,
		"owner":      claim.Owner,
		"token":      claim.Token,
		"leaseUntil": bson.M{"$gt": at},
	}
}

func (c *Client) transition(ctx context.Context, claim Claim, status, reason string) (bool, error) {
	st, err := c.requireStore()
	if err != nil {
		return false, err
	}
	at := c.nowTime()
	_, modified, err := st.UpdateOne(ctx, claimFilter(claim, at), bson.M{
		"$set": bson.M{
			"status":    status,
			"reason":    reason,
			"updatedAt": at,
		},
		"$unset": bson.M{
			"owner":      "",
			"token":      "",
			"leaseUntil": "",
		},
	})
	if err != nil {
		return false, err
	}
	return modified == 1, nil
}

func (c *Client) complete(ctx context.Context, claim Claim) (bool, error) {
	return c.transition(ctx, claim, StatusCompleted, "")
}

func (c *Client) dead(ctx context.Context, claim Claim, reason string) (bool, error) {
	return c.transition(ctx, claim, StatusDead, reason)
}

func (c *Client) uncertain(ctx context.Context, claim Claim, reason string) (bool, error) {
	return c.transition(ctx, claim, StatusUncertain, reason)
}

func (c *Client) retry(ctx context.Context, claim Claim, job Job, due time.Time) (bool, error) {
	if err := assertDurableJob(job, claim.QueueKey); err != nil {
		return false, err
	}
	if due.IsZero() {
		return false, errors.New("Invalid retry time")
	}
	st, err := c.requireStore()
	if err != nil {
		return false, err
	}
	at := c.nowTime()
	filter := claimFilter(claim, at)
	filter["payload.id"] = job.ID
	filter["payload.job"] = job.Job
	if job.ChannelID != "" {
		filter["payload.channelID"] = job.ChannelID
	} else {
		filter["payload.channelID"] = nil
	}
	automaticKey := durableAutomaticAcceptanceKey(job)
	if automaticKey != "" {
		filter["automaticKey"] = automaticKey
	} else {
		filter["automaticKey"] = nil
	}
	_, modified, err := st.UpdateOne(ctx, filter, bson.M{
		"$set": bson.M{
			"status":        StatusQueued,
			"payload":       jobToBSON(job),
			"dueAt":         due,
			"nextPublishAt": due,
			"updatedAt":     at,
		},
		"$unset": bson.M{
			"owner":      "",
			"token":      "",
			"leaseUntil": "",
		},
	})
	if err != nil {
		return false, err
	}
	return modified == 1, nil
}

func (c *Client) renew(ctx context.Context, claim Claim) (bool, error) {
	st, err := c.requireStore()
	if err != nil {
		return false, err
	}
	at := c.nowTime()
	matched, _, err := st.UpdateOne(ctx, claimFilter(claim, at), bson.M{
		"$set": bson.M{
			"leaseUntil": at.Add(time.Duration(DurableCronLeaseMS) * time.Millisecond),
			"updatedAt":  at,
		},
	})
	if err != nil {
		return false, err
	}
	return matched == 1, nil
}

func (c *Client) assertActive(ctx context.Context, claim Claim) (bool, error) {
	st, err := c.requireStore()
	if err != nil {
		return false, err
	}
	return st.Exists(ctx, claimFilter(claim, c.nowTime()))
}

func (c *Client) recover(ctx context.Context, queueKey string, options RecoverOptions) (RecoverResult, error) {
	if queueKey == "" || options.Limit < 1 {
		return RecoverResult{}, errors.New("Invalid recovery scope")
	}
	if err := c.ensureInitialized(ctx); err != nil {
		return RecoverResult{}, err
	}
	st, err := c.requireStore()
	if err != nil {
		return RecoverResult{}, err
	}
	limit := options.Limit
	if limit > maxRecoveryBatch {
		limit = maxRecoveryBatch
	}
	var result RecoverResult
	for i := 0; i < limit; i++ {
		at := c.nowTime()
		_, found, err := st.FindOneAndUpdate(ctx,
			bson.M{
				"queueKey":   queueKey,
				"status":     StatusProcessing,
				"leaseUntil": bson.M{"$lte": at},
			},
			bson.M{
				"$set": bson.M{
					"status":    StatusUncertain,
					"reason":    "processing lease expired",
					"updatedAt": at,
				},
				"$unset": bson.M{
					"owner":      "",
					"token":      "",
					"leaseUntil": "",
				},
			},
			bson.D{{Key: "leaseUntil", Value: 1}, {Key: "_id", Value: 1}})
		if err != nil {
			return RecoverResult{}, err
		}
		if !found {
			break
		}
		result.Uncertain++
	}
	for i := 0; i < limit; i++ {
		at := c.nowTime()
		raw, found, err := st.FindOneAndUpdate(ctx,
			bson.M{
				"queueKey":      queueKey,
				"status":        StatusQueued,
				"dueAt":         bson.M{"$lte": at},
				"nextPublishAt": bson.M{"$lte": at},
			},
			bson.M{
				"$set": bson.M{
					"nextPublishAt": at.Add(republishIntervalMS * time.Millisecond),
					"updatedAt":     at,
				},
			},
			bson.D{{Key: "nextPublishAt", Value: 1}, {Key: "_id", Value: 1}})
		if err != nil {
			return RecoverResult{}, err
		}
		if !found {
			break
		}
		result.Examined++
		item := decodeIntent(raw)
		published, err := c.publishIntent(ctx, item)
		if err != nil {
			return RecoverResult{}, err
		}
		if published {
			result.Published++
		}
	}
	return result, nil
}
