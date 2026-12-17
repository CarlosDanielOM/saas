// Package qdrant implements the shared Qdrant HTTP client for cron workers.
package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/shared"
)

const (
	defaultRequestTimeout = 30 * time.Second
	maxErrorBodyBytes     = 64 * 1024
)

// Client talks to Qdrant over the process HTTP service with api-key auth.
type Client struct {
	env *core.Env
}

// New constructs a Qdrant client. No connections or requests happen here.
func New(env *core.Env) *Client {
	return &Client{env: env}
}

// HTTPError represents a non-2xx response from Qdrant. Error() never leaks
// credentials, URLs, or raw response bodies.
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "Qdrant HTTP error"
	}
	return fmt.Sprintf("Qdrant HTTP %d", e.Status)
}

func (c *Client) config() (baseURL, apiKey string, err error) {
	if c == nil || c.env == nil || c.env.Vars == nil || c.env.HTTP == nil {
		return "", "", errors.New("Qdrant client is not configured")
	}
	host := doc.TrimSpace(c.env.Vars.Get("QDRANT_HOST"))
	portRaw := doc.TrimSpace(c.env.Vars.Get("QDRANT_PORT"))
	apiKey = c.env.Vars.Get("QDRANT_API_KEY")
	if host == "" || portRaw == "" || apiKey == "" {
		return "", "", errors.New("QDRANT_HOST, QDRANT_PORT, or QDRANT_API_KEY is not set")
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" || strings.ContainsAny(host, "/@[]") || strings.IndexFunc(host, unicode.IsSpace) >= 0 ||
		(strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return "", "", errors.New("QDRANT_HOST must be a bare host name or IP address")
	}
	port, parseErr := strconv.ParseUint(portRaw, 10, 16)
	if parseErr != nil || len(portRaw) > 5 || port == 0 {
		return "", "", errors.New("QDRANT_PORT must be a TCP port from 1 to 65535")
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(int(port))), apiKey, nil
}

// Request sends an authenticated JSON HTTP request to Qdrant. path must start
// with "/" (for example "/collections/twitch_channel_memories/points/query/batch").
// If out is non-nil, the full JSON response body is decoded into out.
func (c *Client) Request(ctx context.Context, method, path string, body, out any) error {
	baseURL, apiKey, err := c.config()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "#\\") {
		return errors.New("invalid Qdrant request path")
	}

	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode Qdrant request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}

	reqCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, defaultRequestTimeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, method, baseURL+path, reader)
	if err != nil {
		return errors.New("failed to build Qdrant request")
	}
	req.Header.Set("api-key", apiKey)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	doer := shared.NoRedirectHTTP(c.env.HTTP)
	resp, err := doer.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Qdrant request failed")
	}
	defer resp.Body.Close()

	if resp.Request != nil && resp.Request.URL != nil && resp.Request.URL.String() != req.URL.String() {
		return errors.New("unexpected Qdrant redirect")
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
		return errors.New("unexpected Qdrant redirect")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		httpErr := &HTTPError{Status: resp.StatusCode}
		var errEnv struct {
			Status struct {
				Error string `json:"error"`
			} `json:"status"`
		}
		if json.Unmarshal(raw, &errEnv) == nil {
			httpErr.Message = errEnv.Status.Error
		}
		return httpErr
	}

	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	dec := json.NewDecoder(resp.Body)
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("invalid Qdrant response: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("trailing data in Qdrant response")
	}
	return nil
}

// RequestResult calls Request, validates Qdrant's standard status/result envelope,
// and decodes the result payload into resultOut when non-nil.
func (c *Client) RequestResult(ctx context.Context, method, path string, body, resultOut any) error {
	var envelope struct {
		Status json.RawMessage `json:"status"`
		Result json.RawMessage `json:"result"`
	}
	if err := c.Request(ctx, method, path, body, &envelope); err != nil {
		return err
	}
	if len(bytes.TrimSpace(envelope.Status)) > 0 {
		var statusText string
		if json.Unmarshal(envelope.Status, &statusText) != nil {
			var statusObj struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(envelope.Status, &statusObj) == nil && statusObj.Error != "" {
				return errors.New("Qdrant returned an error status")
			}
		} else if statusText != "" && statusText != "ok" && statusText != "acknowledged" {
			return errors.New("unexpected Qdrant response status")
		}
	}
	if resultOut == nil {
		return nil
	}
	trimmed := bytes.TrimSpace(envelope.Result)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return errors.New("malformed Qdrant response: missing result")
	}
	if err := json.Unmarshal(trimmed, resultOut); err != nil {
		return fmt.Errorf("invalid Qdrant result: %w", err)
	}
	return nil
}
