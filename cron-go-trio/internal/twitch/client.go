// Package twitch ports dimabot's shared Twitch layer (accounts, OAuth tokens,
// credential encryption, Helix requests and chat sending) for cron workers.
// Behavior follows the TypeScript at bb6f4075; see README.md.
package twitch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"dimacron/internal/core"
)

const (
	// BotAccountID is the bot's Twitch user ID; every moderation call acts as it.
	BotAccountID = "698614112"
	// BotLogin is the bot account's Twitch login.
	BotLogin = "domdimabot"
	// HelixBaseURL is the Helix API root.
	HelixBaseURL = "https://api.twitch.tv/helix"
	// OAuthBaseURL is the Twitch OAuth root.
	OAuthBaseURL = "https://id.twitch.tv/oauth2"
)

// Client is safe for concurrent use. Copies made by WithCaller share state.
type Client struct {
	*shared
	caller string
}

type shared struct {
	env       *core.Env
	kvFor     func(ctx context.Context, name string) (kv, error)
	usersFor  func(ctx context.Context, name string) (userStore, error)
	helixBase string
	oauthBase string
	random    io.Reader

	cipherOnce sync.Once
	cipher     *tokenCipher
	cipherErr  error
}

// New builds a client over the process services. It performs no I/O.
func New(env *core.Env) *Client {
	s := &shared{env: env, helixBase: HelixBaseURL, oauthBase: OAuthBaseURL, random: rand.Reader}
	s.kvFor = func(ctx context.Context, name string) (kv, error) {
		if env.Redis == nil {
			return nil, errors.New("twitch: cache provider is not configured")
		}
		rdb, err := env.Redis.Client(ctx, name)
		if err != nil {
			return nil, err
		}
		return redisKV{rdb: rdb}, nil
	}
	s.usersFor = func(ctx context.Context, name string) (userStore, error) {
		if env.Mongo == nil {
			return nil, errors.New("twitch: database provider is not configured")
		}
		db, err := env.Mongo.Database(ctx, name)
		if err != nil {
			return nil, err
		}
		return mongoUsers{coll: db.Collection("users")}, nil
	}
	caller := "unknown"
	if env.Vars != nil {
		if name := env.Vars.Get("CRON_WORKER_NAME"); name != "" {
			caller = name
		}
	}
	return &Client{shared: s, caller: caller}
}

// WithCaller returns a client whose token diagnostics name caller as origin.
func (c *Client) WithCaller(caller string) *Client {
	if caller == "" {
		caller = "unknown"
	}
	return &Client{shared: c.shared, caller: caller}
}

// Caller is the origin label used in token diagnostics.
func (c *Client) Caller() string { return c.caller }

func (c *Client) operationCaller(operation string) string {
	if operation == "" {
		return c.caller
	}
	return c.caller + ":" + operation
}

func (s *shared) getVar(name string) string {
	if s.env == nil || s.env.Vars == nil {
		return ""
	}
	return s.env.Vars.Get(name)
}

func (s *shared) clientID() string { return s.getVar("CLIENT_ID") }

func (s *shared) now() time.Time {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Now()
	}
	return time.Now()
}

// nowSeconds is Math.floor(Date.now() / 1000).
func (s *shared) nowSeconds() int64 {
	ms := s.now().UnixMilli()
	if ms < 0 {
		return (ms - 999) / 1000
	}
	return ms / 1000
}

func (s *shared) sleep(ctx context.Context, d time.Duration) error {
	if s.env != nil && s.env.Clock != nil {
		return s.env.Clock.Sleep(ctx, d)
	}
	return core.RealClock{}.Sleep(ctx, d)
}

func (s *shared) uuid() string {
	var b [16]byte
	if _, err := io.ReadFull(s.random, b[:]); err != nil {
		// crypto/rand does not fail on supported platforms; keep the lock unique anyway.
		ns := s.now().UnixNano()
		for i := range 8 {
			b[i] = byte(ns >> (8 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (s *shared) tokenCipher() (*tokenCipher, error) {
	s.cipherOnce.Do(func() {
		s.cipher, s.cipherErr = newTokenCipher(s.getVar("SECRET_KEY"), s.random)
	})
	return s.cipher, s.cipherErr
}
