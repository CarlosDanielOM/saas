package billing

import (
	"context"
	"errors"
	"fmt"
)

type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string { return fmt.Sprintf("Polar HTTP %d", e.Status) }

// Transport and decoder errors can include the request URL or response
// content. Preserve cancellation semantics without wrapping provider text.
func safeError(err error, message string) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return errors.New(message)
	}
}
