package billing

import (
	"context"
	"time"
)

// Only for read-only fallback or token-checked cleanup. Never use this
// context to contact Polar, append events or project credits.
func detachedCacheContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), time.Second)
}
