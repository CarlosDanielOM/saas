// Package roles expires durable VIP and moderator grants and stages notices
// for channels whose cached stream status is fresh.
package roles

import (
	"context"
	"strings"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type role string

const (
	vip       role = "vip"
	moderator role = "moderator"
)

type provider interface {
	RemoveChannelVIP(context.Context, string, string) twitch.RoleResult
	RemoveChannelModerator(context.Context, string, string) twitch.RoleResult
}

type Send func(ctx context.Context, channel, text string) error
type Client struct {
	env     *core.Env
	db      repository
	pending pending
	twitch  provider
	send    Send
	maxAge  time.Duration
}

func New(env *core.Env, db *mongo.Database, cache *redis.Client, send Send) *Client {
	age := time.Minute
	if s := env.Vars.Get("SITE_ANALYTICS_LIVE_CHANNELS_STALE_AFTER_MS"); s != "" {
		if n := doc.StringToNumber(s); doc.IsFinite(n) {
			age = max(30*time.Second, time.Duration(n)*time.Millisecond)
		}
	}
	return &Client{env: env, db: mongoRepo{db}, pending: redisPending{cache}, twitch: twitch.New(env).WithCaller("TemporaryRolesWorker"), send: send, maxAge: age}
}

// Status alone is insufficient. Only the provider's specific "already
// absent" responses acknowledge a removal that may have succeeded earlier.
func absent(message string) bool {
	msg := strings.ToLower(message)
	for _, s := range []string{"not a vip", "is not vip", "not a moderator", "is not moderator", "does not have moderator"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

func (c *Client) expire(ctx context.Context, r role, now time.Time, limit int) ([]bson.M, error) {
	rows, err := c.db.candidates(ctx, r, now, limit)
	if err != nil {
		return nil, err
	}
	var removed []bson.M
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if r == vip {
			at, ok := VIPExpiry(row)
			if !ok || at.After(now) {
				continue
			}
		}
		channel, user := textField(row, "channelID"), textField(row, "userID")
		var result twitch.RoleResult
		label := "VIP"
		if r == vip {
			result = c.twitch.RemoveChannelVIP(ctx, channel, user)
		} else {
			// The shared streamer-authenticated client owns moderator cache eviction.
			label = "moderator"
			result = c.twitch.RemoveChannelModerator(ctx, channel, user)
		}
		if result.Error && !absent(result.Message) {
			c.env.Log.Warn("Failed removing expired "+label+" role; will retry", core.Fields{"worker": "temporary_roles", "channelID": channel, "userID": user, "status": result.Status})
			continue
		}
		removed = append(removed, row)
	}
	return removed, nil
}

// Tick uses the same cutoff for both independent batches. Keep the durable
// grant until Redis accepts the notice. On a crash, an already-absent result
// can finish the removal and the announcement set coalesces duplicate logins.
func (c *Client) Tick(ctx context.Context, limit int, reason string) error {
	now := doc.JSTime(c.env.Clock.Now())
	order := [2]role{vip, moderator}
	var rows [2][]bson.M
	var errs [2]error
	var group sync.WaitGroup
	for i, r := range order {
		group.Go(func() { rows[i], errs[i] = c.expire(ctx, r, now, limit) })
	}
	group.Wait()
	seen := map[string]bool{}
	var channels []string
	for i, r := range order {
		for _, row := range rows[i] {
			if err := ctx.Err(); err != nil {
				return err
			}
			channel := textField(row, "channelID")
			raw, err := doc.MarshalString(announcement{
				Role: r, Username: normalizeLogin(textField(row, "username")), UserID: doc.TrimSpace(textField(row, "userID")), RemovedAt: doc.ISOTime(c.env.Clock.Now()),
			})
			if err != nil {
				return err
			}
			if err = c.pending.append(ctx, channel, raw); err != nil {
				return err
			}
			if err = c.db.remove(ctx, r, row); err != nil {
				return err
			}
			if channel != "" && !seen[channel] {
				channels = append(channels, channel)
				seen[channel] = true
			}
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	if len(channels) > 0 {
		raw, err := c.pending.board(ctx)
		if err != nil {
			return err
		}
		live := liveChannels(raw, c.env.Clock.Now(), c.maxAge)
		for _, id := range channels {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !live[doc.TrimSpace(id)] {
				continue
			}
			if _, err := c.Flush(ctx, id); err != nil {
				c.env.Log.Warn("Failed flushing pending role removal announcements for live channel", core.Fields{"worker": "temporary_roles", "channelID": id})
			}
		}
	}
	if len(rows[0])+len(rows[1]) > 0 {
		c.env.Log.Info("Processed expired temporary roles", core.Fields{"worker": "temporary_roles", "reason": reason, "removedVips": len(rows[0]), "removedModerators": len(rows[1]), "durationMs": c.env.Clock.Now().UnixMilli() - now.UnixMilli()})
	}
	return ctx.Err()
}
