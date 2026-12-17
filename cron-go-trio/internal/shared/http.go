// Package shared contains small utilities used across cron features.
package shared

import (
	"net/http"

	"dimacron/internal/core"
)

// NoRedirectHTTP keeps a plain injected client from forwarding credentials on
// redirects. Core transports already return the first response to the caller.
func NoRedirectHTTP(doer core.HTTP) core.HTTP {
	if client, ok := doer.(*http.Client); ok {
		copied := *client
		copied.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		return &copied
	}
	return doer
}
