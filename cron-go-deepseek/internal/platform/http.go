package platform

import (
	"net/http"
)

// Header names used for internal trace propagation.
const (
	HeaderTraceparent            = "traceparent"
	HeaderObservabilitySignature = "x-observability-signature"
	SecretKeyEnv                 = "SECRET_KEY"
)

// Doer is the HTTP boundary used by integrations and jobs. Implementations
// are supplied by internal/adapters/http (missing package httpx).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// DoerFunc adapts a function to Doer for isolated tests and adapters.
type DoerFunc func(*http.Request) (*http.Response, error)

// Do calls f.
func (f DoerFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

var _ Doer = DoerFunc(nil)
