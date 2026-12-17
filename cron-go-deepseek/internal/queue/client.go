package queue

import (
	"context"
	"errors"
	"strconv"
	"time"
)

func (c *Client) nowTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return defaultNow()
}

func (c *Client) nextUUID() string {
	if c != nil && c.uuid != nil {
		return c.uuid()
	}
	return newUUID()
}

func (c *Client) requireStore() (store, error) {
	if c == nil || c.store == nil {
		return nil, errors.New("queue: Mongo database is required")
	}
	return c.store, nil
}

func (c *Client) requireRedis() (queueRedis, error) {
	if c == nil || c.redis == nil {
		return nil, errors.New("queue: Redis client is required")
	}
	return c.redis, nil
}

func (c *Client) ensureInitialized(ctx context.Context) error {
	st, err := c.requireStore()
	if err != nil {
		return err
	}
	c.initMu.Lock()
	defer c.initMu.Unlock()
	if c.initialized {
		return nil
	}
	if err := st.Init(ctx); err != nil {
		return err
	}
	c.initialized = true
	return nil
}

func (c *Client) enqueue(ctx context.Context, input EnqueueInput) (EnqueueResult, error) {
	normalizedJob := normalizeValue(input.Job)
	if normalizedJob == "" {
		return EnqueueResult{
			Enqueued: false,
			Message:  "Invalid cron job name",
			Job: Job{
				ID:          c.nextUUID(),
				Job:         "",
				RequestedAt: formatISO(c.nowTime()),
			},
		}, nil
	}

	job := Job{
		ID:          c.nextUUID(),
		Job:         normalizedJob,
		RequestedAt: formatISO(c.nowTime()),
		RequestedBy: normalizeValue(input.RequestedBy),
		UserID:      normalizeValue(input.UserID),
		AccountID:   normalizeValue(input.AccountID),
		ChannelID:   normalizeValue(input.ChannelID),
		Data:        input.Data,
	}

	dedupeToken := normalizeValue(input.DedupeToken)
	if dedupeToken == "" {
		dedupeToken = buildDefaultDedupeToken(input.Job, input.ChannelID, input.UserID, input.AccountID)
	}

	dedupeSeconds := input.DedupeSeconds
	if dedupeSeconds == 0 {
		configured, err := defaultDedupeSeconds()
		if err != nil {
			return EnqueueResult{}, err
		}
		dedupeSeconds = configured
	} else if dedupeSeconds < 60 {
		dedupeSeconds = 60
	}

	queueKey := normalizeValue(input.QueueKey)
	if queueKey == "" {
		queueKey = CronJobsQueueKey
	}

	durableQueue := (queueKey == StreamMemoryQueueKey &&
		(normalizedJob == "stream-memory-summary" ||
			normalizedJob == "memory-maintenance-weekly" ||
			normalizedJob == "memory-maintenance-monthly")) ||
		(queueKey == ClipRecommendationsQueueKey && normalizedJob == "clip-recommendation-analysis")

	if durableQueue {
		if dedupeToken != "" {
			job.DedupeKey = cronJobDedupeKey(dedupeToken)
		}
		acceptanceKey := durableAutomaticAcceptanceKey(job)
		legacyAccepted := false
		if acceptanceKey != "" {
			redisClient, err := c.requireRedis()
			if err != nil {
				return EnqueueResult{}, err
			}
			exists, err := redisClient.Exists(ctx, acceptanceKey)
			if err != nil {
				return EnqueueResult{}, err
			}
			legacyAccepted = exists > 0
		}
		prepared, err := c.Prepare(ctx, job, queueKey, PrepareOptions{
			DedupeSeconds:  dedupeSeconds,
			AcceptanceKey:  acceptanceKey,
			LegacyAccepted: legacyAccepted,
		})
		if err != nil {
			return EnqueueResult{}, err
		}
		if prepared.Status == StatusQueued {
			if _, err := c.Publish(ctx, prepared.Job, queueKey); err != nil {
				return EnqueueResult{}, err
			}
		}
		enqueued := prepared.Created && prepared.Status == StatusQueued
		message := "Cron job already accepted"
		if enqueued {
			message = "Cron job durably accepted"
		}
		return EnqueueResult{
			Enqueued: enqueued,
			Message:  message,
			Job:      prepared.Job,
		}, nil
	}

	redisClient, err := c.requireRedis()
	if err != nil {
		return EnqueueResult{}, err
	}

	if dedupeToken != "" {
		dedupeKey := cronJobDedupeKey(dedupeToken)
		job.DedupeKey = dedupeKey
		acceptanceKey := enqueueAcceptanceKey(normalizedJob, job)
		serialized, err := Serialize(job)
		if err != nil {
			return EnqueueResult{}, err
		}
		keys := []string{dedupeKey, queueKey}
		if acceptanceKey != "" {
			keys = append(keys, acceptanceKey)
		}
		result, err := redisClient.Eval(ctx, EnqueueDeduplicatedJobLua, keys, []string{
			strconv.Itoa(dedupeSeconds),
			serialized,
		})
		if err != nil {
			return EnqueueResult{}, err
		}
		if result == 0 {
			return EnqueueResult{
				Enqueued: false,
				Message:  "Cron job already queued recently",
				Job:      job,
			}, nil
		}
	} else {
		serialized, err := Serialize(job)
		if err != nil {
			return EnqueueResult{}, err
		}
		if err := redisClient.LPush(ctx, queueKey, serialized); err != nil {
			return EnqueueResult{}, err
		}
	}

	return EnqueueResult{
		Enqueued: true,
		Message:  "Cron job queued",
		Job:      job,
	}, nil
}

func (c *Client) clearDedupe(ctx context.Context, dedupeKey string) error {
	key := normalizeValue(dedupeKey)
	if key == "" {
		return nil
	}
	redisClient, err := c.requireRedis()
	if err != nil {
		return err
	}
	return redisClient.Del(ctx, key)
}
