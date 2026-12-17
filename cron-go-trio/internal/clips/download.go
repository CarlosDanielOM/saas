package clips

import (
	"context"
	"time"
)

type downloadKey struct{}

// VODDownloader fetches a validated Twitch source into the worker's scratch directory.
type VODDownloader func(ctx context.Context, source, output string, timeout time.Duration) error

// WithVODDownloader scopes the download transport to one invocation. A queue
// payload cannot select a transport or bypass the Twitch URL and ID checks.
func WithVODDownloader(ctx context.Context, download VODDownloader) context.Context {
	return context.WithValue(ctx, downloadKey{}, download)
}
