package streammemory

import (
	"context"
	"sync"
	"time"

	"dimacron/internal/platform"
)

func logWorker(ctx context.Context, env *platform.Env, level, message string, fields map[string]any, destination string) {
	if env == nil || env.Log == nil {
		return
	}
	if destination == "" {
		destination = platform.LogDestinationConsole
	}
	_ = env.Log.Log(ctx, level, "stream_memory", message, fields, platform.LogOptions{
		Destination: destination,
	})
}

func waitGroupBounded(wg *sync.WaitGroup, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}
