package announcements

import (
	"context"
	"errors"
	"testing"
	"time"

	"dimacron/internal/core"
	"github.com/redis/go-redis/v9"
)

type offlineCache struct {
	restoreStarted chan struct{}
	restoreStopped chan struct{}
}

func (c *offlineCache) Client(ctx context.Context, caller string) (*redis.Client, error) {
	if caller == "processRestoreModeratorJobs" {
		close(c.restoreStarted)
		<-ctx.Done()
		close(c.restoreStopped)
	}
	return nil, errors.New("offline")
}

func TestAnnouncementCommandsLifecycle(t *testing.T) {
	cache := &offlineCache{make(chan struct{}), make(chan struct{})}
	env := &core.Env{
		Clock: core.RealClock{}, Redis: cache,
		Vars: core.MapVars{"ACTIVITY_LOG_ENABLED": "false"},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	defer func() { _ = Close(ctx, env) }()
	first, err := newStoreDeps(env)
	if err != nil {
		t.Fatal(err)
	}
	second, err := newStoreDeps(env)
	if err != nil || second.cmd != first.cmd {
		t.Fatalf("commands client was not reused: %v", err)
	}
	sender := &stubSender{}
	first.del.sender = sender
	res, err := first.SendMessage(ctx, "42", "Hello %(user)", &SendContext{
		ChannelID: "42", Variables: map[string]string{"user": "星"},
	})
	if err != nil || res.Error || len(sender.sent) != 1 || sender.sent[0] != "42:Hello 星" {
		t.Fatalf("commands render = %q, result = %+v, error = %v", sender.sent, res, err)
	}
	select {
	case <-cache.restoreStarted:
	case <-ctx.Done():
		t.Fatal("special render did not start the commands worker")
	}
	if err := Close(ctx, env); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cache.restoreStopped:
	default:
		t.Fatal("Close returned before the commands worker drained")
	}
	runtimeCache.mu.Lock()
	_, retained := runtimeCache.clients[env]
	runtimeCache.mu.Unlock()
	if retained {
		t.Fatal("closed commands client still cached")
	}
}
