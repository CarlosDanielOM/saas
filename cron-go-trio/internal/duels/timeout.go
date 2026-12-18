package duels

import (
	"context"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/twitch"
)

type moderation interface {
	editor(context.Context, string, string) (bool, error)
	lookup(context.Context, string) (string, error)
	moderator(context.Context, string, string) (bool, error)
	remove(context.Context, string, string) error
	ban(context.Context, string, string, int) error
	add(context.Context, string, string) error
}

func (s *Service) timeout(ctx context.Context, id string, b *battle) error {
	on, err := s.store.enabled(ctx, id)
	if err != nil || !on || !b.TimeoutEnabled || b.upset() {
		return err
	}
	_, login := b.players()
	editor, err := s.roles.editor(ctx, id, login)
	if err != nil || editor {
		return err
	}
	user, err := s.roles.lookup(ctx, login)
	if err != nil || user == id || user == twitch.BotAccountID {
		return err
	}
	mod, err := s.roles.moderator(ctx, id, user)
	if err != nil {
		return err
	}
	duration := float64(b.TimeoutSeconds) * 1000
	reschedule := func(delay float64, cause error) error {
		if mod {
			if err := s.store.reschedule(ctx, b.ID, s.now()+delay); err != nil {
				return err
			}
		}
		return cause
	}
	if mod {
		// Persist the recovery job before any possible role change.
		if err := s.store.insert(ctx, restore{ID: b.ID, Channel: id, User: user, DueAt: s.now() + duration + 30000}); err != nil {
			return err
		}
		op, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = s.roles.remove(op, id, user)
		cancel()
		if err != nil {
			return reschedule(0, err)
		}
	}
	on, err = s.store.enabled(ctx, id)
	if err != nil {
		return err
	}
	if !on {
		return reschedule(0, nil)
	}
	op, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = s.roles.ban(op, id, user, b.TimeoutSeconds)
	cancel()
	if err != nil {
		return reschedule(0, err)
	}
	return reschedule(duration+10000, nil)
}

func (s *Service) restore(ctx context.Context, r restore) error {
	_, _, err := s.restoreOne(ctx, r)
	return err
}

func (s *Service) restoreOne(ctx context.Context, r restore) (bool, bool, error) {
	now := s.now()
	r.Lease = now + 30000
	claimed, err := s.store.lock(ctx, r, now)
	if err != nil || !claimed {
		return false, false, err
	}
	endItem := core.BeginWorkerItem(s.env, msTime(r.DueAt))
	// A previous add may have succeeded even if its response was lost.
	exists, err := s.roles.moderator(ctx, r.Channel, r.User)
	if err == nil && !exists {
		err = s.roles.add(ctx, r.Channel, r.User)
	}
	if err == nil {
		err = s.store.ack(ctx, r)
	}
	if err == nil {
		endItem(nil)
		return true, false, nil
	}
	core.WorkerRetry(s.env)
	if s.log != nil {
		s.log.Error("duel-restore-moderator", core.Fields{"channelId": r.Channel, "userId": r.User})
	}
	retryErr := s.store.retry(ctx, r, s.now()+30000)
	endItem(err)
	return true, true, retryErr
}
