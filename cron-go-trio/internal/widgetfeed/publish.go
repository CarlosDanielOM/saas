// Package widgetfeed sends best-effort OBS hints after durable writes.
package widgetfeed

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	Channel = "widget-feed"
	limit   = 2 * time.Second
)

var errUnavailable = errors.New("widget publisher unavailable")

type Publish func(ctx context.Context, channel, message string) error

// Redis acquires the shared process client only when sending.
func Redis(provider core.Redis, caller string) Publish {
	return func(ctx context.Context, channel, message string) error {
		if provider == nil {
			return errUnavailable
		}
		client, err := provider.Client(ctx, caller)
		if err != nil {
			return err
		}
		return client.Publish(ctx, channel, message).Err()
	}
}

func refresh(channel string, at int64) bson.D {
	return bson.D{{Key: "channel", Value: channel}, {Key: "type", Value: "session.refresh"},
		{Key: "data", Value: bson.M{}}, {Key: "timestamp", Value: at}}
}

// Refresh waits for the hint before the caller's next effect. A stopping
// parent cannot cancel a committed write's hint. Cap the wait independently
// of whether the transport honors its context.
func Refresh(ctx context.Context, publish Publish, channel string, at int64) error {
	if publish == nil {
		return errUnavailable
	}
	message, err := doc.MarshalString(refresh(channel, at))
	if err != nil {
		return err
	}
	send, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- publish(send, Channel, message) }()
	select {
	case err := <-result:
		return err
	case <-send.Done():
		return send.Err()
	}
}

// RequestRefresh lets a consumer acknowledge without waiting for Redis.
// Standalone handlers have no teardown hook, so drain their one hint inline.
func RequestRefresh(ctx context.Context, publish Publish, channel string, at int64) {
	if p, ok := ctx.Value(pendingKey{}).(*Pending); ok {
		p.Send(ctx, publish, refresh(channel, at))
		return
	}
	_ = Refresh(ctx, publish, channel, at)
}
