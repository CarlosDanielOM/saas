package freecreditreset

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/freereset"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type polar interface {
	freereset.Reader
	GrantCredits(context.Context, billing.Grant) error
	InvalidateCredits(context.Context, string) error
}

type scanner struct {
	env      *core.Env
	ledger   ledger
	polar    polar
	ownsLock func(context.Context) bool
}

var errLost = errors.New("free credit reset lock lost")
var errGrant = errors.New("Polar credit reset failed, pending grant will retry")
var errComplete = errors.New("Polar accepted reset but ledger completion failed, stable event ID will protect retry")
var errScanPartial = errors.New("free credit reset scan had account failures")

func (s scanner) process(ctx context.Context, u user) (string, error) {
	channel := u.channel()
	now := s.env.Clock.Now()
	period, ok := freereset.ResolvePeriod(u.Created, now)
	if !ok || channel == "" || u.Tier != billing.Free || u.Customer == "" {
		return "skipped", nil
	}
	userID := u.ID.Hex()
	decision := freereset.Decide(userID, period, u.Previous, 0)
	if decision.Action == freereset.Skip {
		return "skipped", nil
	}
	var due time.Time
	if decision.Action != freereset.Initialize {
		if (u.Previous == nil || u.Previous.Status != "pending") && now.Sub(period.Start) < 2*time.Minute {
			return "skipped", nil
		}
		due = period.Start
	}
	endItem := core.BeginWorkerItem(s.env, due)
	res, err := s.processClaimed(ctx, u, channel, userID, now, period, decision)
	if errors.Is(err, errGrant) || errors.Is(err, errComplete) {
		core.WorkerRetry(s.env)
	}
	endItem(err)
	return res, err
}

func (s scanner) processClaimed(ctx context.Context, u user, channel, userID string, now time.Time, period freereset.Period, decision freereset.Decision) (string, error) {
	if u.Previous == nil || u.Previous.Status != "pending" || decision.Action == freereset.Initialize {
		status := "initialized"
		if decision.Action != freereset.Initialize {
			prior, ok := freereset.ResolvePeriod(u.Created, period.Start.Add(-time.Millisecond))
			if !ok || !prior.End.Equal(period.Start) {
				return "", errors.New("cannot resolve previous Free credit period")
			}
			used, err := freereset.ReadUsage(ctx, s.polar, u.Customer, userID, prior, now)
			if err != nil {
				return "", err
			}
			decision = freereset.Decide(userID, period, u.Previous, used)
			if decision.Action != freereset.Grant && decision.Action != freereset.CompleteZero {
				return "skipped", nil
			}
			status = "pending"
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		claimed, err := s.ledger.claim(ctx, u, freereset.Record{
			PeriodStart: period.Start, PeriodEnd: period.End, Status: status, Credits: decision.Credits,
			ExternalID: decision.ExternalID, UpdatedAt: now,
		})
		if err != nil || !claimed {
			return "skipped", err
		}
		if status == "initialized" {
			return "initialized", nil
		}
	}
	if decision.Action == freereset.CompleteZero {
		completed, err := s.ledger.complete(ctx, u, decision.ExternalID, true, now)
		if err != nil || !completed {
			return "skipped", err
		}
		return "zero", nil
	}
	eligible, err := s.ledger.eligible(ctx, u, decision.ExternalID)
	if err != nil || !eligible {
		return "skipped", err
	}
	if !s.ownsLock(ctx) || ctx.Err() != nil {
		return "", errLost
	}

	// Drain an in-flight grant on shutdown. A retry uses the immutable pending
	// ID even if the response or the completion write is lost.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 18*time.Second)
	defer cancel()
	err = s.polar.GrantCredits(finish, billing.Grant{
		CustomerID: u.Customer, ChannelID: channel, Credits: decision.Credits,
		Reason: "free_monthly_credit_reset", ExternalID: decision.ExternalID,
		Source: "free_credit_reset_worker", AdminLogin: "free-credit-reset-worker",
	})
	if err != nil {
		return "", errGrant
	}
	completed, err := s.ledger.complete(finish, u, decision.ExternalID, false, s.env.Clock.Now())
	if err != nil || !completed {
		return "", errComplete
	}
	return "granted", s.polar.InvalidateCredits(finish, channel)
}

func (s scanner) scan(ctx context.Context, size int) error {
	_, _, err := s.scanCounts(ctx, size)
	return err
}

func (s scanner) scanCounts(ctx context.Context, size int) (int, int, error) {
	counts := map[string]int{"examined": 0, "initialized": 0, "granted": 0, "zero": 0, "skipped": 0, "failed": 0}
	var last *bson.ObjectID
	for ctx.Err() == nil {
		users, err := s.ledger.list(ctx, last, size, s.env.Clock.Now())
		if err != nil {
			return 0, counts["failed"], err
		}
		for _, u := range users {
			if ctx.Err() != nil {
				break
			}
			counts["examined"]++
			result, err := s.process(ctx, u)
			if errors.Is(err, errLost) {
				return 0, counts["failed"], err
			}
			if err != nil {
				counts["failed"]++
				message := "Failed to process free credit reset account"
				if errors.Is(err, errGrant) || errors.Is(err, errComplete) {
					message = err.Error()
				}
				s.env.Log.Error(message, core.Fields{"worker": "free_credit_reset", "userId": u.ID.Hex(), "channelID": u.channel()})
				continue
			}
			counts[result]++
		}
		if len(users) < size {
			break
		}
		last = &users[len(users)-1].ID
	}
	fields := core.Fields{"worker": "free_credit_reset"}
	for k, v := range counts {
		fields[k] = v
	}
	s.env.Log.Info("Free credit reset scan completed", fields)
	return counts["initialized"] + counts["granted"] + counts["zero"], counts["failed"], nil
}
