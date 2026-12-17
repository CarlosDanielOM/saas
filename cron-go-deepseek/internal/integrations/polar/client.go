// Package polar is the shared Polar.sh integration for cron workers. It owns
// ai_usage event metadata, the local credit projection and usage receipts, the
// per-channel durable event queue and ingest locks, and the chat-log retention
// tier lookup derived from Polar subscriptions.
package polar

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	ingestLockPrefix      = "locks:polar-ingest:"
	ingestLockTTL         = 8000 * time.Millisecond
	ingestLockMaxWait     = 2500 * time.Millisecond
	ingestLockRetry       = 350 * time.Millisecond
	aiUsageEventName      = "ai_usage"
	receiptQueueKey       = "cron:ai-usage-receipts:queue"
	creditsCacheSchemaV3  = 3
	aiUsageMarkerTTL      = 31 * 24 * 60 * 60 // seconds
	ingestResponseLimit   = 4 << 20
	subscriptionsPageSize = 100
	subscriptionsMaxPages = 10
	subscriptionTimeout   = 15 * time.Second
	defaultPolarAPI       = "https://api.polar.sh"
	sandboxPolarAPI       = "https://sandbox-api.polar.sh"
)

// APIError is a non-2xx Polar API response. Body is kept for callers that
// inspect it; log fields never include it.
type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("Polar API error %d: %s", e.Status, e.Body)
}

// StatusCode returns the HTTP status of err when it is a Polar API error, or 0.
func StatusCode(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		return apiErr.Status
	}
	return 0
}

// Client is the lazy Polar integration. New performs no I/O; configuration and
// connections are resolved on each call through the platform Env.
type Client struct {
	env *platform.Env

	// findRetentionUser is replaced only by isolated package tests; production
	// reads the users collection through env.Mongo.
	findRetentionUser func(ctx context.Context, channelID string) (*retentionUser, error)
}

// New returns a lazy Polar client. It does not read env vars or connect to any
// service until a method is called.
func New(env *platform.Env) *Client {
	return &Client{env: env}
}

func (c *Client) vars() platform.Vars {
	if c != nil && c.env != nil && c.env.Vars != nil {
		return c.env.Vars
	}
	return platform.OSVars{}
}

func (c *Client) clock() platform.Clock {
	if c != nil && c.env != nil && c.env.Clock != nil {
		return c.env.Clock
	}
	return platform.RealClock{}
}

func (c *Client) now() time.Time {
	return c.clock().Now()
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	return c.clock().Sleep(ctx, d)
}

func (c *Client) doer() (platform.Doer, error) {
	if c == nil || c.env == nil || c.env.HTTP == nil {
		return nil, errors.New("Polar HTTP client is not configured")
	}
	return c.env.HTTP, nil
}

func (c *Client) cacheClient(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if c == nil || c.env == nil || c.env.Cache == nil {
		return nil, errors.New("Polar cache client is not configured")
	}
	client, err := c.env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("Polar cache client is not configured")
	}
	return client, nil
}

func (c *Client) log(ctx context.Context, level, worker, message string, fields map[string]any, channelID string) {
	if c == nil || c.env == nil || c.env.Log == nil {
		return
	}
	opt := platform.LogOptions{Destination: platform.LogDestinationBoth}
	if channelID != "" {
		opt.ChannelID = channelID
	}
	_ = c.env.Log.Log(ctx, level, worker, message, fields, opt)
}

func (c *Client) logError(ctx context.Context, worker, function string, err error, channelID string, extra map[string]any) {
	fields := map[string]any{
		"function": function,
		"error":    safeErrorText(err),
	}
	for key, value := range extra {
		fields[key] = value
	}
	c.log(ctx, platform.LogLevelError, worker, function, fields, channelID)
}

func safeErrorText(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr != nil {
		return fmt.Sprintf("Polar API error %d", apiErr.Status)
	}
	return doc.LimitBytes(err.Error(), 512)
}

func (c *Client) polarBaseURL() string {
	vars := c.vars()
	if base := vars.Get("POLARSH_API_BASE_URL"); base != "" {
		return strings.TrimSuffix(base, "/")
	}
	if vars.Get("POLARSH_ENVIRONMENT") == "sandbox" {
		return sandboxPolarAPI
	}
	return defaultPolarAPI
}

func (c *Client) polarToken() (string, error) {
	token := c.vars().Get("POLARSH_OAT")
	if token == "" {
		return "", errors.New("POLARSH_OAT is not set")
	}
	return token, nil
}

// queuedEvent is the durable queue/internal representation. The wire body is
// converted to snake_case in ingestEvents, matching the Polar SDK encoder.
type queuedEvent struct {
	Name       string         `json:"name"`
	CustomerID string         `json:"customerId"`
	ExternalID string         `json:"externalId"`
	Metadata   map[string]any `json:"metadata"`
}

type wireEvent struct {
	Name       string         `json:"name"`
	CustomerID string         `json:"customer_id"`
	ExternalID string         `json:"external_id"`
	Metadata   map[string]any `json:"metadata"`
}

type ingestRequest struct {
	Events []wireEvent `json:"events"`
}

type ingestResult struct {
	Inserted   int
	Duplicates int
}

func (r ingestResult) complete(expected int) bool {
	return r.Inserted+r.Duplicates >= expected
}

func (c *Client) ingestEvents(ctx context.Context, events []queuedEvent) (ingestResult, error) {
	token, err := c.polarToken()
	if err != nil {
		return ingestResult{}, err
	}
	doer, err := c.doer()
	if err != nil {
		return ingestResult{}, err
	}
	wire := make([]wireEvent, len(events))
	for i, event := range events {
		wire[i] = wireEvent{
			Name:       event.Name,
			CustomerID: event.CustomerID,
			ExternalID: event.ExternalID,
			Metadata:   event.Metadata,
		}
	}
	body, err := marshalJSON(ingestRequest{Events: wire})
	if err != nil {
		return ingestResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.polarBaseURL()+"/v1/events/ingest", bytes.NewReader(body))
	if err != nil {
		return ingestResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := doer.Do(req)
	if err != nil {
		return ingestResult{}, err
	}
	if resp == nil {
		return ingestResult{}, errors.New("PolarSH ingest returned no response")
	}
	defer func() {
		if resp.Body != nil {
			resp.Body.Close()
		}
	}()
	var raw []byte
	if resp.Body != nil {
		raw, err = io.ReadAll(io.LimitReader(resp.Body, ingestResponseLimit))
		if err != nil {
			return ingestResult{}, err
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ingestResult{}, &APIError{Status: resp.StatusCode, Body: string(raw)}
	}
	if len(raw) == 0 {
		return ingestResult{}, errors.New("PolarSH ingest response is empty")
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ingestResult{}, fmt.Errorf("PolarSH ingest response is invalid: %w", err)
	}
	return ingestResult{
		Inserted:   int(doc.Int(payload, "inserted")),
		Duplicates: int(doc.Int(payload, "duplicates")),
	}, nil
}

// marshalJSON matches JSON.stringify's unescaped HTML characters.
func marshalJSON(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is not expected; still return a unique UUID shape.
		now := time.Now().UnixNano()
		for i := 0; i < 8; i++ {
			b[i] = byte(now >> (8 * i))
		}
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

func formatISO(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// jsRound reproduces JavaScript Math.round (ties toward +Infinity).
func jsRound(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value + 0.5)
}

// formatJSNumber formats a finite float64 like JavaScript Number#toString
// for the range used by billing values, so the baseline digit truncation sees
// the same text length.
func formatJSNumber(value float64) string {
	if value == 0 {
		return "0"
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return strconv.FormatFloat(value, 'g', -1, 64)
	}
	negative := value < 0
	abs := math.Abs(value)
	var text string
	if abs >= 1e-6 && abs < 1e21 {
		text = strconv.FormatFloat(abs, 'f', -1, 64)
	} else {
		text = strconv.FormatFloat(abs, 'e', -1, 64)
		text = normalizeExponent(text)
	}
	if negative {
		return "-" + text
	}
	return text
}

func normalizeExponent(text string) string {
	index := strings.IndexByte(text, 'e')
	if index < 0 {
		return text
	}
	mantissa, exponent := text[:index], text[index+1:]
	sign := ""
	if strings.HasPrefix(exponent, "+") || strings.HasPrefix(exponent, "-") {
		sign = exponent[:1]
		exponent = exponent[1:]
	}
	exponent = strings.TrimLeft(exponent, "0")
	if exponent == "" {
		exponent = "0"
	}
	return mantissa + "e" + sign + exponent
}

func truncateNumberString(text string, limit int) float64 {
	if len(text) > limit {
		text = text[:limit]
	}
	value, err := strconv.ParseFloat(text, 64)
	if err == nil {
		return value
	}
	// parseFloat accepts a trailing exponent marker or dot as the valid prefix.
	trimmed := strings.TrimRight(text, "eE+-.")
	if trimmed == "" {
		return math.NaN()
	}
	value, err = strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return math.NaN()
	}
	return value
}
