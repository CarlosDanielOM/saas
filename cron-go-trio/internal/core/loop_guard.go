package core

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// within runs fn with ctx and returns its result, or timedOut once limit has
// passed on clock; the abandoned call keeps running on its own goroutine and
// its caller decides how to stop it. limit <= 0 runs fn inline. A panic in fn
// becomes its error.
func within[T any](ctx context.Context, clock Clock, limit time.Duration, fn func(context.Context) (T, error)) (value T, timedOut bool, err error) {
	if limit <= 0 {
		value, err = protect(ctx, fn)
		return value, false, err
	}
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	go func() {
		v, e := protect(ctx, fn)
		done <- result{v, e}
	}()
	select {
	case r := <-done:
		return r.value, false, r.err
	case <-clock.After(limit):
		return value, true, nil
	}
}

func protect[T any](ctx context.Context, fn func(context.Context) (T, error)) (value T, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicError{r}
		}
	}()
	return fn(ctx)
}

// detached keeps ctx's values but not its cancellation, and is cancelled by
// the returned function: shutdown work must outlive the stopping context.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(context.WithoutCancel(ctx))
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// panicError is a recovered panic in worker code.
type panicError struct{ value any }

func (p panicError) Error() string { return fmt.Sprintf("panic: %v", p.value) }

// timeoutError is a bounded shutdown step that ran out of time.
type timeoutError struct{ step string }

func (e timeoutError) Error() string { return e.step + " timed out" }

// errorFields never carries error text, which can hold secrets or viewer data:
// only the Go type and a bounded code when the error offers one.
func errorFields(worker string, err error) Fields {
	fields := Fields{"worker": worker, "type": fmt.Sprintf("%T", err)}
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		fields["errorCode"] = coded.Code()
	}
	return fields
}
