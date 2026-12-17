package functions

import (
	"context"
	"time"

	"dimacron/internal/platform"
)

const moderationRestoreInterval = 2 * time.Second

// ActivateModerationRestore starts the single baseline restore-moderator loop
// for env on first eligible special-parser execution. It performs no work at
// registration, is a no-op during --dry-run, and avoids spawning a loop when
// no cache dependency is configured.
func ActivateModerationRestore(env *platform.Env) bool {
	if env == nil || env.Cache == nil {
		return false
	}
	return env.StartRestoreLoop(func(ctx context.Context) error {
		return ProcessModerationRestoreJobs(ctx, env)
	}, moderationRestoreInterval)
}
