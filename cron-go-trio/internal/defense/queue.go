package defense

import (
	"context"
	"errors"
	"fmt"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/raids"
	"github.com/redis/go-redis/v9"
)

var errMaintenancePartial = errors.New("follow defense maintenance had item failures")

func queueEventDue(event, payload M) time.Time {
	if at := date(event["enqueuedAt"]); !at.IsZero() {
		return at
	}
	switch event["type"] {
	case "follow":
		if at := date(payload["followedAt"]); !at.IsZero() {
			return at
		}
	case "manual_attack":
		if at := msTime(integer(payload["triggeredAt"])); !at.IsZero() {
			return at
		}
	}
	return time.Time{}
}

// The worker lock excludes other drainers. Compare payloads too so a late
// acknowledgement cannot drop a rewritten queue entry.
const ackEvent = `
local raw = redis.call('GET', KEYS[2])
if (raw or '') ~= ARGV[2] then return 0 end
redis.call('ZREM', KEYS[1], ARGV[1])
if raw then redis.call('DEL', KEYS[2]) end
return 1
`

func (s *service) processQueue(ctx context.Context) (int, error) {
	processed, _, err := s.processQueueCount(ctx)
	return processed, err
}

func (s *service) processQueueCount(ctx context.Context) (int, int, error) {
	limit := config(s.env, "QUEUE_BATCH_SIZE", 250, 25)
	ids, err := s.cache.ZRangeByScore(ctx, queue, &redis.ZRangeBy{Min: "0", Max: decimal(s.ms()), Count: limit}).Result()
	if err != nil {
		return 0, 0, err
	}
	processed, failed := 0, 0
	for _, id := range ids {
		if stop := s.stopping(ctx); stop != nil {
			return processed, failed, stop
		}
		data := queue + ":data:" + id
		raw, err := get(ctx, s.cache, data)
		if err != nil {
			return processed, failed, err
		}
		event := parse(raw)
		f := doc.Map(event, "payload")
		var endItem func(error)
		if event != nil {
			endItem = core.BeginWorkerItem(s.env, queueEventDue(event, f))
		}
		switch event["type"] {
		case "follow", "manual_attack":
			if f == nil {
				err = errors.New("Missing follow defense queue payload")
			} else if event["type"] == "follow" {
				err = s.handleFollow(ctx, f, nil, false)
			} else {
				err = s.manual(ctx, f)
			}
		}
		if err == nil {
			var removed int64
			removed, err = s.cache.Eval(ctx, ackEvent, []string{queue, data}, id, raw).Int64()
			if err == nil && removed == 1 && event != nil {
				processed++
			}
		}
		if err != nil {
			if event == nil {
				return processed, failed, err
			}
			if retry := s.cache.ZAdd(ctx, queue, redis.Z{Score: float64(s.ms() + 5000), Member: id}).Err(); retry != nil {
				endItem(retry)
				return processed, failed + 1, retry
			}
			core.WorkerRetry(s.env)
			failed++
			endItem(err)
			s.logBoth(ctx, "error", "Follow defense queue event failed", core.Fields{"function": "processFollowDefenseQueue.event", "eventID": id, "eventType": event["type"], "channelID": f["channelID"], "errorCode": fmt.Sprintf("%T", err)})
		} else if endItem != nil {
			endItem(nil)
		}
	}
	return processed, failed, nil
}

func (s *service) expire(ctx context.Context) (int, error) {
	expired, _, err := s.expireCount(ctx)
	return expired, err
}

func (s *service) expireCount(ctx context.Context) (int, int, error) {
	now := s.ms()
	ids, err := s.cache.ZRangeByScore(ctx, activeChannels, &redis.ZRangeBy{Min: "0", Max: decimal(now)}).Result()
	if err != nil {
		return 0, 0, err
	}
	expired, failed := 0, 0
	for _, channel := range ids {
		if stop := s.stopping(ctx); stop != nil {
			return expired, failed, stop
		}
		p, err := raids.ProjectFollowDefenseState(ctx, s.env, channel, nil)
		if err != nil {
			return expired, failed, err
		}
		if p.State == nil || integer(p.State["expiresAt"]) > now {
			continue
		}
		endItem := core.BeginWorkerItem(s.env, msTime(integer(p.State["expiresAt"])))
		if err = s.persist(ctx, p.State); err == nil {
			var reset raids.Projection
			reset, err = raids.ProjectFollowDefenseState(ctx, s.env, channel, M{"type": "reset", "token": p.Token})
			if err == nil && reset.Changed {
				expired++
			}
		}
		if err != nil {
			core.WorkerRetry(s.env)
			failed++
			endItem(err)
			s.logBoth(ctx, "warn", "Follow defense mode expiry failed", core.Fields{"function": "expireFollowDefenseModes", "channelID": channel, "errorCode": fmt.Sprintf("%T", err)})
		} else {
			endItem(nil)
		}
	}
	return expired, failed, nil
}

type Maintenance struct{ *service }

func NewMaintenance(ctx context.Context, env *core.Env, send SendChat) (*Maintenance, error) {
	s, err := open(ctx, env, "follow_defense")
	if err != nil {
		return nil, err
	}
	if err = s.connectCache(ctx); err != nil {
		return nil, err
	}
	s.send = send
	s.stop = ctx
	return &Maintenance{s}, nil
}

func (m *Maintenance) Tick(ctx context.Context) error {
	endPass := core.BeginWorkerPass(m.env)
	summariesClaimed, summariesFailed, err := m.sendSummariesCount(ctx)
	if err != nil {
		endPass(0, err)
		return err
	}
	processed, queueFailed, err := m.processQueueCount(ctx)
	if err != nil {
		endPass(0, err)
		return err
	}
	expired, expireFailed, err := m.expireCount(ctx)
	if err != nil {
		endPass(0, err)
		return err
	}
	if summariesFailed+queueFailed+expireFailed > 0 {
		endPass(0, errMaintenancePartial)
	} else {
		endPass(summariesClaimed+processed+expired, nil)
	}
	if processed > 0 || expired > 0 {
		m.env.Log.Info("Processed follow defense tick", core.Fields{"worker": "follow_defense", "processed": processed, "expired": expired})
	}
	return nil
}
