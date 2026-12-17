package billing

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

	"dimacron/internal/platform"
)

const (
	defaultPolarBaseURL = "https://api.polar.sh"
	sandboxPolarBaseURL = "https://sandbox-api.polar.sh"
	maxPolarBodyBytes   = 32 << 20
)

// PolarAPIError is a non-2xx Polar API response, matching PolarApiError in
// billing.ts. Body is kept for diagnostics; callers must not log bodies.
type PolarAPIError struct {
	Status int
	Body   string
}

func (e *PolarAPIError) Error() string {
	if e == nil {
		return "Polar API error"
	}
	return fmt.Sprintf("Polar API error %d: %s", e.Status, e.Body)
}

// PolarClient is the billing Polar REST client (polarRequest in billing.ts):
// POLARSH_API_BASE_URL overrides the endpoint, POLARSH_ENVIRONMENT=sandbox
// selects sandbox-api.polar.sh, and POLARSH_OAT is the bearer token.
type PolarClient struct {
	vars platform.Vars
	doer platform.Doer
}

// NewPolarClient returns a client bound to env's environment and HTTP doer.
func NewPolarClient(env *platform.Env) *PolarClient {
	var vars platform.Vars = platform.OSVars{}
	var doer platform.Doer
	if env != nil {
		if env.Vars != nil {
			vars = env.Vars
		}
		doer = env.HTTP
	}
	return &PolarClient{vars: vars, doer: doer}
}

func (c *PolarClient) baseURL() string {
	if c != nil && c.vars != nil {
		if base := c.vars.Get("POLARSH_API_BASE_URL"); base != "" {
			return strings.TrimSuffix(base, "/")
		}
		if c.vars.Get("POLARSH_ENVIRONMENT") == "sandbox" {
			return sandboxPolarBaseURL
		}
	}
	return defaultPolarBaseURL
}

func (c *PolarClient) token() (string, error) {
	if c == nil || c.vars == nil {
		return "", errors.New("POLARSH_OAT is not set")
	}
	token := c.vars.Get("POLARSH_OAT")
	if token == "" {
		return "", errors.New("POLARSH_OAT is not set")
	}
	return token, nil
}

// Request performs one Polar REST call and decodes a JSON response into any.
// timeout bounds the request context when positive. Non-2xx responses return
// *PolarAPIError with status and response body.
func (c *PolarClient) Request(ctx context.Context, method, path string, body []byte, timeout time.Duration) (any, error) {
	token, err := c.token()
	if err != nil {
		return nil, err
	}
	if c.doer == nil {
		return nil, errors.New("billing: HTTP client is not configured")
	}
	requestCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		requestCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(requestCtx, method, c.baseURL()+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	response, err := c.doer.Do(req)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("billing: Polar request returned no response")
	}
	defer func() {
		if response.Body != nil {
			_ = response.Body.Close()
		}
	}()
	var payload []byte
	if response.Body != nil {
		payload, err = io.ReadAll(io.LimitReader(response.Body, maxPolarBodyBytes+1))
		if err != nil {
			return nil, err
		}
		if len(payload) > maxPolarBodyBytes {
			return nil, errors.New("billing: Polar response body is too large")
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &PolarAPIError{Status: response.StatusCode, Body: string(payload)}
	}
	var decoded any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

// Get performs a GET request bounded by timeout.
func (c *PolarClient) Get(ctx context.Context, path string, timeout time.Duration) (any, error) {
	return c.Request(ctx, http.MethodGet, path, nil, timeout)
}
