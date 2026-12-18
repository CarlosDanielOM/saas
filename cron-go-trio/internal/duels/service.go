package duels

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"dimacron/internal/widgetfeed"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var errPassPartial = errors.New("duel pass had item failures")

type Service struct {
	env     *core.Env
	store   store
	roles   moderation
	chat    ast.ChatSender
	now     func() float64
	log     core.Logger
	ended   func(context.Context, string, *battle)
	pending widgetfeed.Pending
}

func New(db *mongo.Database, env *core.Env, chat ast.ChatSender) *Service {
	s := &Service{env: env, store: mongoStore{db.Collection("duel_widgets"), db.Collection("duel_results"), db.Collection("duel_moderator_restores")},
		roles: provider{twitch.New(env), env.Redis}, chat: chat, now: func() float64 { return float64(env.Clock.Now().UnixMilli()) }, log: env.Log}
	s.ended = s.notifyEnded(widgetfeed.Redis(env.Redis, "duel-widget"))
	return s
}

func msTime(ms float64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(ms)).UTC()
}

func msPtrTime(ms *float64) time.Time {
	if ms == nil {
		return time.Time{}
	}
	return msTime(*ms)
}

func (s *Service) notifyEnded(publish widgetfeed.Publish) func(context.Context, string, *battle) {
	return func(ctx context.Context, id string, b *battle) {
		s.pending.Send(ctx, publish, event(id, b, s.now()))
	}
}

func event(id string, b *battle, now float64) core.Fields {
	winner, loser := b.players()
	return core.Fields{"channel": id, "type": "duel", "timestamp": now, "data": core.Fields{
		"id": b.ID, "phase": "ended", "challenger": b.Challenger, "opponent": b.Opponent, "mode": b.Mode,
		"winner": winner, "loser": loser, "at": now, "endsAt": b.EndsAt, "test": false,
	}}
}

func (s *Service) Flush() { _ = s.pending.Close(context.Background()) }

func (s *Service) Pass(ctx, stop context.Context) (err error) {
	endPass := core.BeginWorkerPass(s.env)
	items := 0
	partial := false
	defer func() {
		switch {
		case err != nil:
			endPass(0, err)
		case partial:
			endPass(0, errPassPartial)
		default:
			endPass(items, nil)
		}
	}()
	now := s.now()
	rows, err := s.store.due(ctx, now)
	if err != nil {
		return err
	}
	for _, candidate := range rows {
		if stop.Err() != nil {
			return nil
		}
		row, err := s.store.claim(ctx, candidate.ID, now)
		if err != nil {
			return err
		}
		if row != nil {
			items++
			failed, err := s.settleOne(ctx, row, now)
			if failed {
				partial = true
			}
			if err != nil {
				return err
			}
		}
	}
	if stop.Err() != nil {
		return nil
	}
	restores, err := s.store.restores(ctx, s.now())
	if err != nil {
		return err
	}
	for _, r := range restores {
		if stop.Err() != nil {
			return nil
		}
		claimed, failed, err := s.restoreOne(ctx, r)
		if claimed {
			items++
		}
		if failed {
			partial = true
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) report(ctx context.Context, id string, b *battle, field string, cause error) error {
	_, err := s.store.update(ctx, bson.M{"_id": id, "run.id": b.ID}, bson.M{"run." + field: doc.LimitRunes(cause.Error(), 300)}, bson.M{"revision": 1})
	if s.log != nil {
		s.log.Error("duel-completion", core.Fields{"channelId": id, "runId": b.ID, "field": field})
	}
	return err
}

func (s *Service) announce(ctx context.Context, id string, b *battle, text string) error {
	sent, err := s.chat.Send(ctx, id, text, ast.ChatDelivery{Origin: "system"})
	if err != nil {
		return s.report(ctx, id, b, "announcementError", errors.New("Internal server error"))
	}
	if sent.Error {
		return s.report(ctx, id, b, "announcementError", errors.New(sent.Message))
	}
	return nil
}

func (s *Service) settle(ctx context.Context, row *channel, now float64) error {
	_, err := s.settleOne(ctx, row, now)
	return err
}

func (s *Service) settleOne(ctx context.Context, row *channel, now float64) (failed bool, err error) {
	endItem := core.BeginWorkerItem(s.env, msPtrTime(row.DueAt))
	var itemErr error
	defer func() {
		if itemErr == nil {
			itemErr = err
		}
		endItem(itemErr)
	}()
	id, b := row.ID, row.Run
	defer func() {
		// A slow provider must never release the lease of a newer worker.
		_, release := s.store.update(ctx, bson.M{"_id": id, "leaseUntil": row.Lease}, bson.M{"leaseUntil": 0}, nil)
		err = errors.Join(err, release)
	}()
	rev := bson.M{"revision": 1}
	if c := row.Challenge; c != nil && c.Expires <= now {
		_, err = s.store.update(ctx, bson.M{"_id": id, "challenge.id": c.ID}, bson.M{"challenge": nil, "dueAt": nil}, rev)
		return false, err
	}
	if b == nil || b.CompletedAt != nil {
		_, err = s.store.update(ctx, bson.M{"_id": id, "leaseUntil": row.Lease}, bson.M{"dueAt": nil}, nil)
		return false, err
	}
	// Save the next deadline and claim before chat. A lost send response
	// must not replay a phrase, even if a stale lease is reclaimed.
	if now < b.EndsAt {
		i := b.PhraseIndex
		if i < 0 || i >= len(b.Phrases) || b.Phrases[i].At > now {
			return false, nil
		}
		due := b.EndsAt
		if i+1 < len(b.Phrases) {
			due = b.Phrases[i+1].At
		}
		claimed, err := s.store.update(ctx, bson.M{"_id": id, "run.id": b.ID, "run.phraseIndex": i},
			bson.M{"run.phraseIndex": i + 1, "dueAt": due}, rev)
		if err != nil || !claimed {
			return false, err
		}
		return false, s.announce(ctx, id, b, b.Phrases[i].Text)
	}
	attempt := func(field string) (bool, error) {
		return s.store.update(ctx, bson.M{"_id": id, "run.id": b.ID, field: false}, bson.M{field: true}, rev)
	}
	if !b.AnnouncementAttempted {
		claimed, err := attempt("run.announcementAttempted")
		if err != nil {
			return false, err
		}
		if claimed {
			if err := s.announce(ctx, id, b, b.message()); err != nil {
				return false, err
			}
		}
	}
	if !b.TimeoutAttempted {
		claimed, err := attempt("run.timeoutAttempted")
		if err != nil {
			return false, err
		}
		if claimed {
			if cause := s.timeout(ctx, id, b); cause != nil {
				if err := s.report(ctx, id, b, "timeoutError", cause); err != nil {
					return false, err
				}
			}
		}
	}
	stats := 0
	if b.tracks() {
		if err := s.store.record(ctx, id, b); err != nil {
			itemErr = err
			core.WorkerRetry(s.env)
			if s.log != nil {
				s.log.Error("duel-record-result", core.Fields{"channelId": id, "runId": b.ID})
			}
			return true, nil // leave the deadline due; attempts are already receipted
		}
		stats = 1
	}
	done, err := s.store.update(ctx, bson.M{"_id": id, "run.id": b.ID, "run.completedAt": nil},
		bson.M{"run.completedAt": s.now(), "dueAt": nil}, bson.M{"revision": 1, "statsRevision": stats})
	if err == nil && done {
		s.ended(ctx, id, b)
	}
	return false, err
}
