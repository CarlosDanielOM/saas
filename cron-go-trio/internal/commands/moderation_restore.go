package commands

import (
	"context"
	"sync"

	"dimacron/internal/ast/functions"
	"dimacron/internal/core"
)

// Contrary to the original AST.md table, bb6f4075 special_parser.handler.ts:292
// uses registerAllFunctions() with its default startWorkers=true. A successful
// placeholder pass reaches it even for plain text and roulette winner actions.
// The process owns the loop, not the request that happened to start it.
type moderatorRestore struct {
	clients int
	worker  *functions.ModerationRestoreWorker
	cancel  context.CancelFunc
}

// Env is shared by all clients in a worker process. Registration only adds a
// reference. The last Client.Close is the worker's shutdown hook.
var restores = struct {
	sync.Mutex
	byEnv map[*core.Env]*moderatorRestore
}{byEnv: make(map[*core.Env]*moderatorRestore)}

func (c *Client) attachRestore() {
	if c.env.HasArg("--dry-run") {
		return
	}
	restores.Lock()
	defer restores.Unlock()
	r := restores.byEnv[c.env]
	if r == nil {
		r = &moderatorRestore{}
		restores.byEnv[c.env] = r
	}
	r.clients++
	c.restore = r
}

func (c *Client) startRestore(render context.Context) {
	restores.Lock()
	defer restores.Unlock()
	r := c.restore
	if r == nil || r.worker != nil || render.Err() != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.worker = functions.NewModerationRestoreWorker(functions.Deps{Env: c.env, Twitch: c.twitch})
	r.worker.Start(ctx)
}

func (c *Client) stopRestore() *functions.ModerationRestoreWorker {
	restores.Lock()
	defer restores.Unlock()
	r := c.restore
	if r == nil {
		return nil
	}
	c.restore = nil
	r.clients--
	if r.clients != 0 {
		return nil
	}
	delete(restores.byEnv, c.env)
	if r.cancel != nil {
		r.cancel()
	}
	return r.worker
}
