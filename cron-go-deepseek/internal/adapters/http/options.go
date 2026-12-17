package httpx

import (
	"context"
	"time"
)

// requestOptions are per-request transport settings carried through context.
// They are copied by value on every With* call so sibling requests sharing a
// parent context never observe each other's options.
type requestOptions struct {
	bodyLimit      int64
	streaming      bool
	idleTimeout    time.Duration
	idleTimeoutSet bool
	manualRedirect bool
}

type optionsContextKey struct{}

func requestOptionsFromContext(ctx context.Context) requestOptions {
	if ctx == nil {
		return requestOptions{}
	}
	opts, _ := ctx.Value(optionsContextKey{}).(requestOptions)
	return opts
}

func withRequestOptions(ctx context.Context, mutate func(*requestOptions)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	opts := requestOptionsFromContext(ctx)
	mutate(&opts)
	return context.WithValue(ctx, optionsContextKey{}, opts)
}

// WithBodyLimit caps the number of response body bytes a request may read.
// Non-positive values are ignored; callers that need a larger bound for an
// unusual JSON payload must pass an explicit positive limit.
func WithBodyLimit(ctx context.Context, limit int64) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		return ctx
	}
	return withRequestOptions(ctx, func(opts *requestOptions) {
		opts.bodyLimit = limit
	})
}

// WithStreaming marks a request whose response should use the streaming media
// body bound rather than the smaller JSON bound. It also suits endpoints that
// return a streamed body with a misleading or generic content type.
func WithStreaming(ctx context.Context) context.Context {
	return withRequestOptions(ctx, func(opts *requestOptions) {
		opts.streaming = true
	})
}

// WithIdleTimeout overrides the response body idle timeout for one request.
// A non-positive duration disables idle closure for that request; the default
// remains enabled so a stalled stream cannot pin a connection forever.
func WithIdleTimeout(ctx context.Context, timeout time.Duration) context.Context {
	return withRequestOptions(ctx, func(opts *requestOptions) {
		opts.idleTimeout = timeout
		opts.idleTimeoutSet = true
	})
}

// WithManualRedirect makes the client return the 3xx response instead of
// following Location, matching fetch({ redirect: 'manual' }). It is also used
// by callers that validate each redirect hop themselves.
func WithManualRedirect(ctx context.Context) context.Context {
	return withRequestOptions(ctx, func(opts *requestOptions) {
		opts.manualRedirect = true
	})
}
