package billing

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/redis/go-redis/v9"
)

func (c *Client) GrantCredits(ctx context.Context, g Grant) error {
	e, err := g.event()
	if err != nil {
		return err
	}
	if _, err = c.send(ctx, []Event{e}); err != nil {
		return err
	}
	if g.ChannelID != "" {
		r := buildReceipt(e, g.ChannelID, nil, c.env.Clock.Now())
		if err := c.EnqueueReceipt(ctx, r); err != nil {
			c.warn("could not queue credit grant receipt", g.ChannelID, err)
		}
	}
	return nil
}

// Failure in auxiliary bookkeeping cannot undo a durable charge.
func runHook(hook func()) {
	defer func() { _ = recover() }()
	hook()
}

func (c *Client) project(ctx context.Context, cache *redis.Client, e Event, u Usage) {
	if u.ChannelID == "" {
		return
	}
	debited := c.debit(ctx, cache, u.ChannelID, e.Metadata["credits"].(float64), e.ExternalID)
	r := buildReceipt(e, u.ChannelID, object(u.Usage["receipt"]), c.env.Clock.Now())
	if err := c.enqueue(ctx, cache, r); err != nil {
		c.warn("could not queue usage receipt", u.ChannelID, err)
	}
	if debited && u.Mode != "immediate" && u.OnProjected != nil {
		runHook(u.OnProjected)
	}
}

func (c *Client) Ingest(ctx context.Context, u Usage) (Result, error) {
	e, err := u.event()
	if err != nil {
		return Result{}, err
	}
	switch u.Mode {
	case "", "batch", "cache":
		if u.ChannelID == "" {
			return Result{}, errors.New("channelID is required for batch/cache modes")
		}
	case "immediate":
	default:
		return Result{}, errors.New("unknown Polar usage mode")
	}
	cache, err := c.env.Redis.Client(ctx, "PolarSH")
	if err != nil {
		return Result{}, err
	}
	if u.Mode == "immediate" {
		if _, err = c.send(ctx, []Event{e}); err != nil {
			return Result{}, err
		}
		c.project(ctx, cache, e, u)
		return Result{}, nil
	}

	raw, err := json.Marshal(e)
	if err != nil {
		return Result{}, err
	}
	q, err := c.acquire(ctx, cache, u.ChannelID)
	if err != nil {
		return Result{}, err
	}
	defer q.release(ctx)
	if err := q.migrate(ctx); err != nil {
		return Result{}, err
	}
	if err := cache.RPush(ctx, q.key, string(raw)).Err(); err != nil {
		return Result{}, err
	}
	c.project(ctx, cache, e, u)
	if q.token == "" || u.Mode == "cache" {
		return Result{}, nil
	}
	if err := c.flush(ctx, q); err != nil {
		return Result{Queued: true}, err
	}
	return Result{}, nil
}
