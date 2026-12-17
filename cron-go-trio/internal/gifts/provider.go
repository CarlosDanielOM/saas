// Package gifts ports permanent AI credit gifts: the paid-order wakeup
// consumer (polar-gifts-v1) and the staged delivery state machine run by the
// credit-gifts worker.
package gifts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/polar"
)

// ProviderError carries only the HTTP status; never provider bodies or paths
// (a confirm path contains the checkout client secret).
type ProviderError struct{ Status int }

func (e *ProviderError) Error() string {
	return fmt.Sprintf("Gift provider request failed (%d)", e.Status)
}

var (
	errNotConfigured = errors.New("Gift provider is not configured")
	errInterrupted   = errors.New("Gift provider connection interrupted")
	errInvalidJSON   = errors.New("Gift provider returned invalid JSON")
	errUnexpected    = errors.New("Gift provider returned an unexpected response")
)

// requestTimeout is the source's AbortSignal.timeout(15_000).
const requestTimeout = 15 * time.Second

// Provider performs one Polar REST call and decodes its JSON body.
type Provider interface {
	Request(ctx context.Context, method, path, idempotencyKey string, body []byte) (polar.Value, error)
}

type httpProvider struct{ env *core.Env }

// NewProvider is giftPolarRequest on the process HTTP service.
func NewProvider(env *core.Env) Provider { return httpProvider{env: env} }

func (p httpProvider) Request(ctx context.Context, method, path, idempotencyKey string, body []byte) (polar.Value, error) {
	token := p.env.Vars.Get("POLARSH_OAT")
	if token == "" {
		return polar.Value{}, errNotConfigured
	}
	base := strings.TrimSuffix(p.env.Vars.Get("POLARSH_API_BASE_URL"), "/")
	if base == "" {
		base = "https://api.polar.sh"
		if p.env.Vars.Get("POLARSH_ENVIRONMENT") == "sandbox" {
			base = "https://sandbox-api.polar.sh"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, reader)
	if err != nil {
		return polar.Value{}, errInterrupted
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	doer := p.env.HTTP
	if client, ok := doer.(*http.Client); ok {
		copied := *client
		copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		doer = &copied
	}
	resp, err := doer.Do(req)
	if err != nil {
		return polar.Value{}, errInterrupted
	}
	defer resp.Body.Close()
	// redirect: 'error' rejects the fetch itself.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return polar.Value{}, errInterrupted
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return polar.Value{}, &ProviderError{Status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return polar.Value{}, errInterrupted
	}
	var v polar.Value
	if err := json.Unmarshal(raw, &v); err != nil {
		return polar.Value{}, errInvalidJSON
	}
	return v, nil
}

func get(ctx context.Context, p Provider, path string) (polar.Value, error) {
	return p.Request(ctx, http.MethodGet, path, "", nil)
}
