package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"dimacron/internal/platform"
)

type fetchRetryOptions struct {
	retries int
	delays  []time.Duration
	timeout time.Duration
	retryOn map[int]bool
}

type cancelReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelReadCloser) Close() error {
	err := c.ReadCloser.Close()
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
	return err
}

func clockFor(env *platform.Env) platform.Clock {
	if env != nil && env.Clock != nil {
		return env.Clock
	}
	return platform.RealClock{}
}

func sleepWithContext(ctx context.Context, clock platform.Clock, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if clock == nil {
		clock = platform.RealClock{}
	}
	return clock.Sleep(ctx, delay)
}

func retryDelay(delays []time.Duration, attempt int) time.Duration {
	if len(delays) == 0 {
		return 0
	}
	if attempt < len(delays) {
		return delays[attempt]
	}
	return delays[len(delays)-1]
}

// requestWithRetry ports createFetchWithRetry: per-attempt timeout, retryable
// HTTP statuses and transport errors, and the configured delay schedule.
func requestWithRetry(ctx context.Context, clock platform.Clock, doer platform.Doer, method, targetURL string, headers map[string]string, body []byte, opts fetchRetryOptions) (*http.Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if doer == nil {
		return nil, errors.New("http client is not configured")
	}
	if clock == nil {
		clock = platform.RealClock{}
	}
	var lastErr error
	for attempt := 0; attempt <= opts.retries; attempt++ {
		attemptCtx := ctx
		var cancel context.CancelFunc
		if opts.timeout > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, opts.timeout)
		} else {
			attemptCtx, cancel = context.WithCancel(ctx)
		}
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(attemptCtx, method, targetURL, reader)
		if err != nil {
			cancel()
			return nil, err
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		resp, err := doer.Do(req)
		if err != nil {
			canceled := errors.Is(attemptCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)
			cancel()
			if canceled {
				lastErr = fmt.Errorf("Request timed out after %dms (attempt %d/%d)", opts.timeout.Milliseconds(), attempt+1, opts.retries+1)
			} else {
				lastErr = err
			}
			if attempt < opts.retries {
				if sleepErr := sleepWithContext(ctx, clock, retryDelay(opts.delays, attempt)); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, lastErr
		}
		if resp == nil {
			cancel()
			lastErr = errors.New("http response is nil")
			if attempt < opts.retries {
				if sleepErr := sleepWithContext(ctx, clock, retryDelay(opts.delays, attempt)); sleepErr != nil {
					return nil, sleepErr
				}
				continue
			}
			return nil, lastErr
		}
		if opts.retryOn[resp.StatusCode] && attempt < opts.retries {
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
			cancel()
			if sleepErr := sleepWithContext(ctx, clock, retryDelay(opts.delays, attempt)); sleepErr != nil {
				return nil, sleepErr
			}
			continue
		}
		if resp.Body == nil {
			resp.Body = io.NopCloser(bytes.NewReader(nil))
		}
		resp.Body = &cancelReadCloser{ReadCloser: resp.Body, cancel: cancel}
		return resp, nil
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("Request failed after retries")
}
