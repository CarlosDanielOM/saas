package workertest

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/redis/go-redis/v9"
)

type cache struct{ client *redis.Client }

func (c cache) Client(context.Context, string) (*redis.Client, error) { return c.client, nil }

type intercept func(redis.Cmder) error

func (h intercept) DialHook(next redis.DialHook) redis.DialHook { return next }
func (h intercept) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h intercept) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		err := h(cmd)
		cmd.SetErr(err)
		return err
	}
}

// Cache handles commands before go-redis can create a network connection.
func (r *Rig) Cache(t *testing.T, hook func(redis.Cmder) error) {
	t.Helper()
	client := redis.NewClient(&redis.Options{MaxRetries: -1, Dialer: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("offline cache")
	}})
	client.AddHook(intercept(hook))
	t.Cleanup(func() { _ = client.Close() })
	r.Env.Redis = cache{client}
}
