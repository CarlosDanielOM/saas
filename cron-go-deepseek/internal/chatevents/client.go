package chatevents

import (
	"context"
	"errors"
	"sync"

	"dimacron/internal/ast"
	"dimacron/internal/commands"
	"dimacron/internal/domain"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

// Client is the concrete platform-backed implementation of
// domain.ChatAnnouncementsDeps for chat-announcements-v1 and
// account-health-notifications-v1. It never imports the domain-events job
// package and performs no I/O during construction.
type Client struct {
	env       *platform.Env
	streamers streamerLookup
	activity  activityRecorder

	engineOnce sync.Once
	engine     astExecutor
	engineErr  error
	executor   astExecutor

	defenseMu  sync.Mutex
	defense    followSuppressor
	suppressor followSuppressor
}

type streamerLookup interface {
	GetTwitchAccountByID(ctx context.Context, id string) (*twitch.Account, error)
}

type activityRecorder interface {
	Record(ctx context.Context, input ast.ActivityInput) error
}

type astExecutor interface {
	Execute(ctx context.Context, req ast.Request) (ast.Result, error)
}

type followSuppressor interface {
	ShouldSuppressFollowAlerts(ctx context.Context, channelID, eventID string) (bool, error)
}

var _ domain.ChatAnnouncementsDeps = (*Client)(nil)

// New builds a lazy concrete dependency client around the shared platform
// environment. Construction performs no database, cache or provider I/O.
func New(env *platform.Env) *Client {
	return &Client{
		env:       env,
		streamers: twitch.New(env),
		activity:  ast.NewMongoActivityRecorder(env),
	}
}

func (c *Client) executorFor(ctx context.Context) (astExecutor, error) {
	if c == nil {
		return nil, errors.New("chat announcements: client is not configured")
	}
	if c.executor != nil {
		return c.executor, nil
	}
	c.engineOnce.Do(func() {
		if c.env == nil {
			c.engineErr = errors.New("chat announcements: environment is not configured")
			return
		}
		engine, err := commands.New(c.env)
		if err != nil {
			c.engineErr = err
			return
		}
		c.engine = engine
	})
	if c.engineErr != nil {
		return nil, c.engineErr
	}
	if c.engine == nil {
		return nil, errors.New("chat announcements: AST engine is not configured")
	}
	_ = ctx
	return c.engine, nil
}

// GetStreamer mirrors TwitchStreamers.getTwitchAccountById for the cached
// account flags: lookup failures log in the Twitch client and yield nil unless
// the caller context was canceled.
func (c *Client) GetStreamer(ctx context.Context, channelID string) (*domain.ChatStreamerState, error) {
	if c == nil {
		return nil, nil
	}
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	lookup := c.streamers
	if lookup == nil {
		lookup = twitch.New(c.env)
	}
	account, err := lookup.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, nil
	}
	if account == nil {
		return nil, nil
	}
	return &domain.ChatStreamerState{
		ChatEnabled:         account.ChatEnabled,
		Actived:             account.Actived,
		HasPermissions:      account.HasPermissions,
		RefreshToken:        account.RefreshToken,
		UpToDatePermissions: account.UpToDatePermissions,
	}, nil
}
