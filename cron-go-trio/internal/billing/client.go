// Package billing implements the cron workers' shared Polar and local credit operations.
package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/core"
)

type Client struct{ env *core.Env }

func New(env *core.Env) *Client { return &Client{env: env} }

func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.Request(ctx, http.MethodGet, path, nil, out)
}

func (c *Client) Request(ctx context.Context, method, path string, body, out any) error {
	token := c.env.Vars.Get("POLARSH_OAT")
	if token == "" {
		return errors.New("POLARSH_OAT is not set")
	}
	base := strings.TrimSuffix(c.env.Vars.Get("POLARSH_API_BASE_URL"), "/")
	if base == "" {
		base = "https://api.polar.sh"
		if c.env.Vars.Get("POLARSH_ENVIRONMENT") == "sandbox" {
			base = "https://sandbox-api.polar.sh"
		}
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "" || u.RawQuery != "" || !strings.HasPrefix(path, "/v1/") || strings.ContainsAny(path, "#\\") {
		return errors.New("invalid Polar URL")
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return errors.New("invalid Polar request body")
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, r)
	if err != nil {
		return errors.New("invalid Polar request")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	// The core service disables redirects. Preserve this guarantee for callers
	// injecting a plain net/http client as well.
	doer := c.env.HTTP
	if client, ok := doer.(*http.Client); ok {
		copyClient := *client
		copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		doer = &copyClient
	}
	resp, err := doer.Do(req)
	if err != nil {
		return safeError(err, "Polar request failed")
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL.String() != req.URL.String() {
		return errors.New("unexpected Polar redirect")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
		return &HTTPError{Status: resp.StatusCode, Body: string(b)}
	}
	if out == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		if err != nil {
			return safeError(err, "Polar response read failed")
		}
		return nil
	}
	dec := json.NewDecoder(resp.Body)
	if err = dec.Decode(out); err != nil {
		return safeError(err, "invalid Polar response")
	}
	if err = dec.Decode(new(any)); err != io.EOF {
		return safeError(err, "trailing data in Polar response")
	}
	return nil
}

// Event is also the on-disk queue shape shared with TypeScript.
type Event struct {
	Name       string         `json:"name"`
	CustomerID string         `json:"customerId"`
	ExternalID string         `json:"externalId"`
	Metadata   map[string]any `json:"metadata"`
}
type Counts struct {
	Inserted   int `json:"inserted"`
	Duplicates int `json:"duplicates"`
}

func (c *Client) SendNamed(ctx context.Context, events []Event) (Counts, error) {
	for _, e := range events {
		if _, ok := e.Metadata["credits"]; ok || e.Name == "ai_usage" {
			return Counts{}, errors.New("named events cannot send AI credit usage")
		}
		if e.Name == "" || e.CustomerID == "" || e.ExternalID == "" {
			return Counts{}, errors.New("name, customerId and externalId are required")
		}
	}
	return c.send(ctx, events)
}

// The SDK converts its structured fields to snake case. Custom metadata
// (including adminLogin) must keep its original spelling.
func wireEvent(e Event) map[string]any {
	m := e.Metadata
	if llm, ok := m["_llm"].(map[string]any); ok {
		m = maps.Clone(m)
		tokens := maps.Clone(llm)
		for from, to := range map[string]string{"inputTokens": "input_tokens", "outputTokens": "output_tokens", "totalTokens": "total_tokens"} {
			if v, found := tokens[from]; found {
				tokens[to] = v
				delete(tokens, from)
			}
		}
		m["_llm"] = tokens
	}
	wire := map[string]any{"name": e.Name, "customer_id": e.CustomerID}
	if m != nil {
		wire["metadata"] = m
	}
	// Legacy queue entries may predate external IDs.
	if e.ExternalID != "" {
		wire["external_id"] = e.ExternalID
	}
	return wire
}

func (c *Client) send(ctx context.Context, events []Event) (Counts, error) {
	var counts Counts
	if len(events) == 0 {
		return counts, nil
	}
	payload := make([]map[string]any, len(events))
	for i, e := range events {
		payload[i] = wireEvent(e)
	}
	err := c.Request(ctx, http.MethodPost, "/v1/events/ingest", map[string]any{"events": payload}, &counts)
	if err == nil && (counts.Inserted < 0 || counts.Duplicates < 0 || counts.Inserted+counts.Duplicates < len(events)) {
		err = fmt.Errorf("PolarSH ingest incomplete (%d inserted, %d duplicates of %d)", counts.Inserted, counts.Duplicates, len(events))
	}
	return counts, err
}

func timestamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
func (c *Client) warn(message string, channelID string, err error) {
	if c.env.Log != nil {
		fields := core.Fields{"channelID": channelID, "error": safeError(err, "billing operation failed").Error()}
		var httpErr *HTTPError
		if errors.As(err, &httpErr) {
			fields["error"] = httpErr.Error()
		}
		c.env.Log.Warn(message, fields)
	}
}
