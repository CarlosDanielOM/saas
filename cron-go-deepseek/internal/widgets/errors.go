package widgets

import "fmt"

// WidgetError mirrors the RouletteError re-exported as WidgetError by
// widgets/model.ts. Code is a stable API error code (invalid, busy, ...),
// Status is the HTTP status used by routes, and Message is the user-visible
// error text.
type WidgetError struct {
	Code    string
	Message string
	Status  int
	Row     int
}

func (e *WidgetError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// fail builds a WidgetError with the baseline default status 400.
func fail(code, message string, status ...int) *WidgetError {
	statusCode := 400
	if len(status) > 0 && status[0] != 0 {
		statusCode = status[0]
	}
	return &WidgetError{Code: code, Message: message, Status: statusCode}
}

// Fail returns a WidgetError error value. It is exported for callers that
// share the widgets validation/error contract.
func Fail(code, message string, status ...int) error {
	return fail(code, message, status...)
}

func failf(code string, status int, format string, args ...any) *WidgetError {
	return fail(code, fmt.Sprintf(format, args...), status)
}
