// Package email implements the shared Resend email transport, activation JWTs,
// and localized one-number HTML/plain-text email templates.
package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/shared"
)

const (
	DefaultFrom             = "DomDimaBot <noreply@notifications.domdimabot.com>"
	DefaultActivationURL    = "https://domdimabot.com/login"
	DefaultDashboardURL     = "https://domdimabot.com"
	DefaultEmailAuthBaseURL = "https://api.domdimabot.com/email/auth"
	DefaultAPIBaseURL       = "https://api.resend.com"

	defaultRequestTimeout = 15 * time.Second
	maxErrorBodyBytes     = 64 * 1024
)

var (
	// ErrNotConfigured is returned when RESEND_API_KEY is missing.
	ErrNotConfigured = errors.New("email service not configured")
	// ErrNoRecipient is returned when a message has no valid recipients.
	ErrNoRecipient = errors.New("no recipient email provided")
)

// Client sends transactional emails through Resend using the process core.Env.
type Client struct {
	env *core.Env
}

// New constructs a Resend email client. No I/O happens during construction.
func New(env *core.Env) *Client {
	return &Client{env: env}
}

// From returns the configured default sender address.
func (c *Client) From() string {
	if c != nil && c.env != nil && c.env.Vars != nil {
		if v := c.env.Vars.Get("EMAIL_FROM"); v != "" {
			return v
		}
	}
	return DefaultFrom
}

// DashboardURL returns the configured dashboard base URL.
func (c *Client) DashboardURL() string {
	if c != nil && c.env != nil && c.env.Vars != nil {
		if v := c.env.Vars.Get("DASHBOARD_URL"); v != "" {
			return v
		}
	}
	return DefaultDashboardURL
}

// EmailAuthBaseURL returns the configured email activation base URL.
func (c *Client) EmailAuthBaseURL() string {
	if c != nil && c.env != nil && c.env.Vars != nil {
		if v := c.env.Vars.Get("EMAIL_AUTH_BASE_URL"); v != "" {
			return v
		}
	}
	return DefaultEmailAuthBaseURL
}

// ActivationURL returns the configured activation login URL.
func (c *Client) ActivationURL() string {
	if c != nil && c.env != nil && c.env.Vars != nil {
		if v := c.env.Vars.Get("ACTIVATION_URL"); v != "" {
			return v
		}
	}
	return DefaultActivationURL
}

// Message matches TypeScript's RenderedEmailPayload for Mongo persistence
// (e.g. VOD clip notificationPayload), with an optional Resend Idempotency-Key
// header that is never persisted in BSON or serialized into the JSON body.
type Message struct {
	From           string   `json:"from" bson:"from"`
	To             []string `json:"to" bson:"to"`
	Subject        string   `json:"subject" bson:"subject"`
	HTML           string   `json:"html" bson:"html"`
	Text           string   `json:"text" bson:"text"`
	IdempotencyKey string   `json:"-" bson:"-"`
	// Attachments are sent but never persisted.
	Attachments []Attachment `json:"attachments,omitempty" bson:"-"`
}

// Attachment is one file sent with the email. encoding/json writes Content as
// base64, which is what Resend expects.
type Attachment struct {
	Filename string `json:"filename"`
	Content  []byte `json:"content"`
}

// SendResult contains the Resend email identifier returned on success.
type SendResult struct {
	ID string `json:"id"`
}

// HTTPError describes a non-2xx response from Resend without exposing secrets.
type HTTPError struct {
	Status  int
	Name    string
	Message string
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "Resend HTTP error"
	}
	if name := sanitizeLabel(e.Name); name != "" {
		return fmt.Sprintf("Resend HTTP %d (%s)", e.Status, name)
	}
	return fmt.Sprintf("Resend HTTP %d", e.Status)
}

// SendRendered delivers a persisted RenderedEmailPayload with an optional
// explicit Idempotency-Key header. Persisted From, To, Subject, HTML, and Text
// fields are preserved verbatim.
func (c *Client) SendRendered(ctx context.Context, payload Message, idempotencyKey string) (SendResult, error) {
	if idempotencyKey != "" {
		payload.IdempotencyKey = idempotencyKey
	}
	return c.Send(ctx, payload)
}

// Send delivers msg via Resend POST /emails. Fails closed when RESEND_API_KEY
// is unset or when any recipient is missing.
func (c *Client) Send(ctx context.Context, msg Message) (SendResult, error) {
	if c == nil || c.env == nil || c.env.Vars == nil || c.env.HTTP == nil {
		return SendResult{}, ErrNotConfigured
	}
	apiKey := c.env.Vars.Get("RESEND_API_KEY")
	if apiKey == "" {
		c.logError("Resend not configured - missing RESEND_API_KEY", core.Fields{
			"provider": "resend",
			"step":     "send_email",
		})
		return SendResult{}, ErrNotConfigured
	}
	if len(msg.To) == 0 {
		return SendResult{}, ErrNoRecipient
	}
	for _, recipient := range msg.To {
		if doc.TrimSpace(recipient) == "" {
			return SendResult{}, ErrNoRecipient
		}
	}
	if msg.From == "" {
		msg.From = c.From()
	}

	endpoint, err := c.emailsEndpoint()
	if err != nil {
		return SendResult{}, err
	}

	payload, err := json.Marshal(msg)
	if err != nil {
		return SendResult{}, fmt.Errorf("encode email payload: %w", err)
	}

	reqCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, defaultRequestTimeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return SendResult{}, errors.New("failed to build Resend request")
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")
	if msg.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", msg.IdempotencyKey)
	}

	doer := shared.NoRedirectHTTP(c.env.HTTP)
	resp, err := doer.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return SendResult{}, ctx.Err()
		}
		return SendResult{}, errors.New("Resend request failed")
	}
	defer resp.Body.Close()

	if resp.Request != nil && resp.Request.URL != nil && resp.Request.URL.String() != req.URL.String() {
		return SendResult{}, errors.New("unexpected Resend redirect")
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBodyBytes))
		return SendResult{}, errors.New("unexpected Resend redirect")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
		httpErr := &HTTPError{Status: resp.StatusCode}
		var parsed struct {
			Name    string `json:"name"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &parsed) == nil {
			httpErr.Name = parsed.Name
			httpErr.Message = parsed.Message
		}
		return SendResult{}, httpErr
	}

	var out SendResult
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxErrorBodyBytes))
	if err := dec.Decode(&out); err != nil {
		return SendResult{}, fmt.Errorf("invalid Resend response: %w", err)
	}
	if dec.Decode(new(any)) != io.EOF {
		return SendResult{}, errors.New("trailing data in Resend response")
	}
	return out, nil
}

func (c *Client) emailsEndpoint() (string, error) {
	base := strings.TrimSuffix(doc.TrimSpace(c.env.Vars.Get("RESEND_API_BASE_URL")), "/")
	if base == "" {
		base = DefaultAPIBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(base, "\\") {
		return "", errors.New("invalid Resend API base URL")
	}
	return base + "/emails", nil
}

func (c *Client) logError(message string, fields core.Fields) {
	if c != nil && c.env != nil && c.env.Log != nil {
		c.env.Log.Error(message, fields)
	}
}

func sanitizeLabel(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 64 {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
