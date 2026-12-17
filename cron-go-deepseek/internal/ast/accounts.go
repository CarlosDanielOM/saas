package ast

import (
	"context"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

// twitchAccountGetter is the shared Twitch account lookup contract. The
// integration implementation owns the plan cache version fence and hydrates
// missing or stale cache entries from Mongo.
type twitchAccountGetter interface {
	GetTwitchAccountByID(ctx context.Context, id string) (*twitch.Account, error)
}

type defaultAccountLookup struct {
	env *platform.Env
}

// NewDefaultAccountLookup resolves channel accounts through the shared Twitch
// account lookup instead of reading its cache hash directly.
func NewDefaultAccountLookup(env *platform.Env) AccountLookup {
	return &defaultAccountLookup{env: env}
}

func (l *defaultAccountLookup) accountGetter() twitchAccountGetter {
	if l != nil && l.env != nil && l.env.Twitch != nil {
		if lookup, ok := l.env.Twitch.(twitchAccountGetter); ok {
			return lookup
		}
	}
	var env *platform.Env
	if l != nil {
		env = l.env
	}
	return twitch.New(env)
}

func (l *defaultAccountLookup) GetTwitchAccount(ctx context.Context, channelID string) (*AccountInfo, error) {
	if l == nil || l.env == nil || channelID == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	account, err := l.accountGetter().GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// The shared lookup and the baseline getTwitchAccountById log failures
		// and return null; callers fall back to the free plan.
		return nil, nil
	}
	if account == nil {
		return nil, nil
	}
	return &AccountInfo{
		ID:       account.ID,
		Name:     account.Name,
		PlanTier: normalizePlan(Plan(account.PlanTier)),
	}, nil
}
