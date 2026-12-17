// Package polarhttp is the shared Polar REST transport and response validation
// used by the read-only reporting and credit-gift clients. It mirrors the TS
// fetch helpers: bearer authentication, JSON bodies with literal UTF-8, a
// bounded body, redirect:error behavior when requested, and non-empty valid
// JSON on successful responses.
package polarhttp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	httpx "dimacron/internal/adapters/http"
	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	DefaultBaseURL   = "https://api.polar.sh"
	SandboxBaseURL   = "https://sandbox-api.polar.sh"
	DefaultTimeout   = 15 * time.Second
	MaxResponseBytes = 32 << 20
)

var (
	// ErrNoClient is returned when no platform HTTP doer is supplied. The
	// shared transport never falls back to http.DefaultClient.
	ErrNoClient = errors.New("Polar HTTP client is not configured")
	// ErrNoResponse is returned when a doer reports success without a response.
	ErrNoResponse = errors.New("Polar request returned no response")
	// ErrRedirect reports a 3xx response in redirect:error mode.
	ErrRedirect = errors.New("Polar request redirected")
	// ErrTooLarge reports a response body over MaxResponseBytes.
	ErrTooLarge = errors.New("Polar response body is too large")
	// ErrEmptyResponse mirrors response.json() on an empty body.
	ErrEmptyResponse = errors.New("Unexpected end of JSON input")
)

// MissingTokenError preserves each caller's credential-free configuration
// error message when POLARSH_OAT is absent.
type MissingTokenError struct {
	Message string
}

func (e *MissingTokenError) Error() string {
	if e == nil || e.Message == "" {
		return "POLARSH_OAT is not set"
	}
	return e.Message
}

// TransportError wraps a failure from the HTTP doer or request construction.
// Usage reporting preserves the underlying error; gift callers collapse it to
// the baseline connection-interrupted message.
type TransportError struct {
	Err error
}

func (e *TransportError) Error() string {
	if e == nil || e.Err == nil {
		return "Polar transport failed"
	}
	return e.Err.Error()
}

func (e *TransportError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// StatusError preserves a non-2xx Polar HTTP status without provider bodies.
type StatusError struct {
	Status int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("Polar API request failed with status %d", e.Status)
}

// Request describes one Polar REST call.
type Request struct {
	Method          string
	Path            string
	Body            any
	Headers         map[string]string
	Out             any
	Vars            platform.Vars
	Doer            platform.Doer
	Timeout         time.Duration
	TokenError      string
	RejectRedirects bool
}

// BaseURL resolves POLARSH_API_BASE_URL, then the sandbox environment toggle,
// then the production host, matching the TS helpers.
func BaseURL(vars platform.Vars) string {
	if vars == nil {
		vars = platform.OSVars{}
	}
	if raw := vars.Get("POLARSH_API_BASE_URL"); raw != "" {
		return strings.TrimSuffix(raw, "/")
	}
	if vars.Get("POLARSH_ENVIRONMENT") == "sandbox" {
		return SandboxBaseURL
	}
	return DefaultBaseURL
}

// Do issues one Polar REST request and decodes a non-empty JSON response.
func Do(ctx context.Context, spec Request) error {
	vars := spec.Vars
	if vars == nil {
		vars = platform.OSVars{}
	}
	token := vars.Get("POLARSH_OAT")
	if token == "" {
		message := spec.TokenError
		if message == "" {
			message = "POLARSH_OAT is not set"
		}
		return &MissingTokenError{Message: message}
	}
	if spec.Doer == nil {
		return ErrNoClient
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	requestCtx = httpx.WithBodyLimit(requestCtx, MaxResponseBytes)
	if spec.RejectRedirects {
		// fetch({ redirect: 'error' }) rejects 3xx instead of following.
		requestCtx = httpx.WithManualRedirect(requestCtx)
	}
	var bodyReader io.Reader
	if spec.Body != nil {
		encoded, err := wire.MarshalJSON(spec.Body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(requestCtx, spec.Method, BaseURL(vars)+spec.Path, bodyReader)
	if err != nil {
		return &TransportError{Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	for key, value := range spec.Headers {
		req.Header.Set(key, value)
	}
	response, err := spec.Doer.Do(req)
	if err != nil {
		return &TransportError{Err: err}
	}
	if response == nil {
		return ErrNoResponse
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	if spec.RejectRedirects && response.StatusCode >= 300 && response.StatusCode < 400 {
		return ErrRedirect
	}
	payload, err := readPayload(response)
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &StatusError{Status: response.StatusCode}
	}
	return decodeJSON(payload, spec.Out)
}

// IsConnectionError reports errors that giftPolarRequest collapses into its
// baseline connection-interrupted message (transport, missing doer, nil
// response and rejected redirects), leaving JSON/status/config errors intact.
func IsConnectionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNoClient) || errors.Is(err, ErrNoResponse) || errors.Is(err, ErrRedirect) {
		return true
	}
	var transportErr *TransportError
	return errors.As(err, &transportErr)
}

func readPayload(response *http.Response) ([]byte, error) {
	if response == nil || response.Body == nil {
		return nil, nil
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, MaxResponseBytes+1))
	if err != nil {
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			return nil, ErrTooLarge
		}
		return nil, err
	}
	if int64(len(payload)) > MaxResponseBytes {
		return nil, ErrTooLarge
	}
	return payload, nil
}
