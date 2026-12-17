package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultJSONBodyLimit bounds ordinary JSON/text API responses. Provider
	// JSON payloads in the cron workers are far smaller than this; the bound
	// exists so a broken or hostile upstream cannot exhaust worker memory.
	DefaultJSONBodyLimit int64 = 16 << 20

	// DefaultMediaBodyLimit bounds streamed media (audio, video, images, SSE
	// and other binary responses) while still streaming instead of buffering.
	DefaultMediaBodyLimit int64 = 512 << 20

	// DefaultIdleTimeout closes a response body when no bytes arrive for this
	// long. It mirrors the 120 s SSE idle timeout used by the OpenRouter client.
	DefaultIdleTimeout = 120 * time.Second
)

// ErrBodyTooLarge is wrapped by BodyTooLargeError so callers can test either
// errors.Is(err, ErrBodyTooLarge) or type-assert *BodyTooLargeError.
var ErrBodyTooLarge = errors.New("httpx: response body exceeds limit")

// ErrIdleTimeout is returned when a response body is closed because no bytes
// arrived within its idle timeout.
var ErrIdleTimeout = errors.New("httpx: response body idle timeout")

// BodyTooLargeError reports that a response body exceeded its configured byte
// bound. ContentLength is the declared length when the transport provided one,
// otherwise zero.
type BodyTooLargeError struct {
	Limit         int64
	ContentLength int64
}

func (e *BodyTooLargeError) Error() string {
	if e.ContentLength > 0 {
		return fmt.Sprintf("httpx: response body of %d bytes exceeds limit %d", e.ContentLength, e.Limit)
	}
	return fmt.Sprintf("httpx: response body exceeds limit %d", e.Limit)
}

func (e *BodyTooLargeError) Unwrap() error { return ErrBodyTooLarge }

func chooseBodyLimit(ctx context.Context, resp *http.Response) int64 {
	opts := requestOptionsFromContext(ctx)
	if opts.bodyLimit > 0 {
		return opts.bodyLimit
	}
	if opts.streaming {
		return DefaultMediaBodyLimit
	}
	contentType := ""
	if resp != nil {
		contentType = resp.Header.Get("Content-Type")
	}
	if isStreamingMedia(contentType) {
		return DefaultMediaBodyLimit
	}
	return DefaultJSONBodyLimit
}

// isStreamingMedia classifies response content types. JSON, XML, form and
// ordinary text payloads use the JSON bound; event streams, media and binary
// payloads use the media bound.
func isStreamingMedia(contentType string) bool {
	if contentType == "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		if i := strings.IndexByte(contentType, ';'); i >= 0 {
			mediaType = contentType[:i]
		}
		mediaType = strings.TrimSpace(mediaType)
	}
	mediaType = strings.ToLower(mediaType)
	if mediaType == "" {
		return false
	}
	if strings.HasPrefix(mediaType, "text/") {
		return mediaType == "text/event-stream"
	}
	if mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		mediaType == "application/xml" || strings.HasSuffix(mediaType, "+xml") ||
		mediaType == "application/x-www-form-urlencoded" ||
		mediaType == "application/javascript" {
		return false
	}
	return true
}

func (c *Client) wrapResponse(ctx context.Context, resp *http.Response) *http.Response {
	if resp == nil || resp.Body == nil {
		return resp
	}
	opts := requestOptionsFromContext(ctx)
	idle := DefaultIdleTimeout
	if opts.idleTimeoutSet {
		idle = opts.idleTimeout
	}
	body := resp.Body
	if idle > 0 {
		body = newIdleBody(body, idle, c.timerFactory(), c.nowTime)
	}
	if limit := chooseBodyLimit(ctx, resp); limit > 0 {
		body = newBoundedBody(body, limit, resp.ContentLength)
	}
	resp.Body = body
	return resp
}

// boundedBody wraps a response body and fails once more than limit bytes are
// read. It never buffers the whole body; callers can stream within the bound.
type boundedBody struct {
	body          io.ReadCloser
	limit         int64
	contentLength int64
	remaining     int64
	precheck      bool

	mu        sync.Mutex
	exceeded  bool
	closeOnce sync.Once
	closeErr  error
}

func newBoundedBody(body io.ReadCloser, limit, contentLength int64) io.ReadCloser {
	if body == nil || limit <= 0 {
		return body
	}
	return &boundedBody{
		body:          body,
		limit:         limit,
		contentLength: contentLength,
		remaining:     limit,
		precheck:      contentLength > limit,
	}
}

func (b *boundedBody) tooLarge() error {
	return &BodyTooLargeError{Limit: b.limit, ContentLength: b.contentLength}
}

func (b *boundedBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.exceeded {
		b.mu.Unlock()
		return 0, b.tooLarge()
	}
	if b.precheck {
		b.mu.Unlock()
		err := b.tooLarge()
		_ = b.Close()
		return 0, err
	}
	b.mu.Unlock()

	n, err := b.body.Read(p)
	if n > 0 {
		b.mu.Lock()
		if int64(n) > b.remaining {
			b.remaining = 0
			b.exceeded = true
			b.mu.Unlock()
			cerr := b.tooLarge()
			_ = b.Close()
			return 0, cerr
		}
		b.remaining -= int64(n)
		b.mu.Unlock()
	}
	return n, err
}

func (b *boundedBody) Close() error {
	b.closeOnce.Do(func() {
		b.closeErr = b.body.Close()
	})
	return b.closeErr
}

type stoppableTimer interface {
	Stop() bool
	Reset(time.Duration) bool
}

type timerFactory func(time.Duration, func()) stoppableTimer

func realTimerFactory(d time.Duration, f func()) stoppableTimer {
	return time.AfterFunc(d, f)
}

// idleBody closes its underlying body when the producer goes silent for
// timeout. The deadline moves forward on every successful read; the single
// timer re-checks that deadline instead of resetting the timer on each read,
// which keeps Stop/Reset races with the timer callback simple.
type idleBody struct {
	body    io.ReadCloser
	timeout time.Duration
	now     func() time.Time

	mu        sync.Mutex
	timer     stoppableTimer
	deadline  time.Time
	closed    bool
	done      bool
	timedOut  bool
	closeOnce sync.Once
	closeErr  error
}

func newIdleBody(body io.ReadCloser, timeout time.Duration, factory timerFactory, now func() time.Time) io.ReadCloser {
	if body == nil || timeout <= 0 {
		return body
	}
	if factory == nil {
		factory = realTimerFactory
	}
	if now == nil {
		now = time.Now
	}
	b := &idleBody{
		body:     body,
		timeout:  timeout,
		now:      now,
		deadline: now().Add(timeout),
	}
	b.timer = factory(timeout, b.onTimer)
	return b
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.timedOut {
		b.mu.Unlock()
		return 0, ErrIdleTimeout
	}
	if b.closed {
		b.mu.Unlock()
		return 0, http.ErrBodyReadAfterClose
	}
	b.mu.Unlock()

	n, err := b.body.Read(p)
	b.mu.Lock()
	if n > 0 && !b.closed && !b.timedOut {
		b.deadline = b.now().Add(b.timeout)
	}
	timedOut := b.timedOut
	if err != nil && !b.closed && !b.timedOut {
		b.done = true
		if b.timer != nil {
			b.timer.Stop()
		}
	}
	b.mu.Unlock()

	if timedOut {
		if n > 0 {
			return n, ErrIdleTimeout
		}
		return 0, ErrIdleTimeout
	}
	return n, err
}

func (b *idleBody) onTimer() {
	b.mu.Lock()
	if b.closed || b.done || b.timedOut {
		b.mu.Unlock()
		return
	}
	now := b.now()
	if now.Before(b.deadline) {
		if b.timer != nil {
			b.timer.Reset(b.deadline.Sub(now))
		}
		b.mu.Unlock()
		return
	}
	b.timedOut = true
	b.mu.Unlock()
	_ = b.closeUnderlying()
}

func (b *idleBody) Close() error {
	b.closeOnce.Do(func() {
		b.mu.Lock()
		b.closed = true
		if b.timer != nil {
			b.timer.Stop()
		}
		b.mu.Unlock()
		b.closeErr = b.body.Close()
	})
	return b.closeErr
}

func (b *idleBody) closeUnderlying() error {
	b.closeOnce.Do(func() {
		b.closeErr = b.body.Close()
	})
	return b.closeErr
}
