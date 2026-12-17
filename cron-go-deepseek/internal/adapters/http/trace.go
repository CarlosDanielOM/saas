package httpx

import (
	"context"
	"crypto/hmac"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"dimacron/internal/platform"
)

const (
	httpClientSpanKind = "http_client"
	sampleThreshold    = uint64(42949673) // ~1% of 2^32, matching TS sampling
)

// Trace is the current observability trace context carried by a Go context.
// It aliases platform.Trace so shared telemetry and adapters use one key.
type Trace = platform.Trace

// WithTrace attaches a trace context to ctx. Channel is sanitized to the TS
// channelId allowlist so telemetry never carries arbitrary user text.
func WithTrace(ctx context.Context, trace Trace) context.Context {
	return platform.WithTrace(ctx, trace)
}

// TraceFromContext returns the trace context stored on ctx, if any.
func TraceFromContext(ctx context.Context) (Trace, bool) {
	return platform.TraceFromContext(ctx)
}

// WithChannel binds the safe channel label used by HTTP client metrics. When a
// trace context exists its channel is updated; otherwise the label is kept for
// the next span started from ctx.
func WithChannel(ctx context.Context, channel string) context.Context {
	return platform.WithChannel(ctx, channel)
}

// ChannelFromContext returns the sanitized channel label bound to ctx.
func ChannelFromContext(ctx context.Context) string {
	return platform.ChannelFromContext(ctx)
}

func sanitizeChannel(value string) string {
	return platform.SanitizeChannel(value)
}

// cleanLabel mirrors telemetry.clean for short structured labels: replace
// disallowed bytes with '_' and cap the result in bytes. Non-ASCII input is
// replaced byte-for-byte with '_' so the result is always valid UTF-8.
func cleanLabel(value string, max int) string {
	if max <= 0 {
		return ""
	}
	var b strings.Builder
	if len(value) < max {
		b.Grow(len(value))
	} else {
		b.Grow(max)
	}
	written := 0
	for i := 0; i < len(value) && written < max; i++ {
		c := value[i]
		allowed := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '_' || c == '.' || c == ':' || c == '/' || c == ' ' || c == '-'
		if !allowed {
			c = '_'
		}
		b.WriteByte(c)
		written++
	}
	return b.String()
}

func canonicalURLHost(u *url.URL) string {
	if u == nil {
		return ""
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "" {
		return ""
	}
	host := hostname
	if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	}
	port := u.Port()
	if port != "" && !isDefaultPort(u.Scheme, port) {
		host += ":" + port
	}
	return host
}

func isDefaultPort(scheme, port string) bool {
	switch strings.ToLower(scheme) {
	case "http", "ws":
		return port == "80"
	case "https", "wss":
		return port == "443"
	case "ftp":
		return port == "21"
	default:
		return false
	}
}

// providerForURL mirrors instrumentFetch's fixed provider labels. It returns
// observe=false for dima-analytics (self-observability exclusion) and for URLs
// without a host that the TS fetch wrapper would not instrument.
func (c *Client) providerForURL(u *url.URL) (provider string, observe bool) {
	if u == nil || u.Host == "" {
		return "", false
	}
	hostname := strings.ToLower(u.Hostname())
	if hostname == "dima-analytics" {
		return "", false
	}
	if c.vars != nil {
		if raw := c.vars.Get("KOKORO_TTS_URL"); raw != "" {
			if parsed, err := url.Parse(raw); err == nil && parsed.Host != "" {
				if canonicalURLHost(parsed) == canonicalURLHost(u) {
					return "kokoro", true
				}
			}
		}
	}
	switch {
	case hostname == "api.twitch.tv":
		return "twitch", true
	case hostname == "openrouter.ai":
		return "openrouter", true
	case strings.Contains(hostname, "qdrant"):
		return "qdrant", true
	case hostname == "dima-server" || hostname == "127.0.0.1":
		return "internal-api", true
	default:
		return "external", true
	}
}

func (c *Client) secretKey() string {
	if c.vars == nil {
		return ""
	}
	if value, ok := c.vars.Lookup("SECRET_KEY"); ok {
		return value
	}
	return ""
}

func (c *Client) attachTraceHeaders(req *http.Request, provider string, span Trace) {
	if provider != "internal-api" {
		return
	}
	secret := c.secretKey()
	if secret == "" {
		return
	}
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	flags := "00"
	if span.Sampled {
		flags = "01"
	}
	traceparent := "00-" + span.TraceID + "-" + span.SpanID + "-" + flags
	req.Header.Set("traceparent", traceparent)
	req.Header.Set("x-observability-signature", signTraceparent(secret, traceparent))
}

func signTraceparent(secret, traceparent string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(traceparent))
	return hex.EncodeToString(mac.Sum(nil))
}

func (c *Client) beginHTTPClientSpan(ctx context.Context) (context.Context, Trace, string) {
	parent, hasParent := TraceFromContext(ctx)
	traceID := parent.TraceID
	sampled := parent.Sampled
	if !validHexID(traceID, 32) {
		traceID = c.randomHex(16)
		sampled = c.sample()
	}
	parentID := ""
	if hasParent && validHexID(parent.SpanID, 16) {
		parentID = parent.SpanID
	}
	current := Trace{
		TraceID: traceID,
		SpanID:  c.randomHex(8),
		Sampled: sampled,
		Channel: ChannelFromContext(ctx),
	}
	return WithTrace(ctx, current), current, parentID
}

func validHexID(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') {
			continue
		}
		return false
	}
	return true
}

var fallbackCounter atomic.Uint64

func (c *Client) randomBytes(n int) []byte {
	buf := make([]byte, n)
	reader := c.rand
	if reader == nil {
		reader = cryptorand.Reader
	}
	if _, err := io.ReadFull(reader, buf); err == nil {
		return buf
	}
	seed := make([]byte, 24)
	binary.BigEndian.PutUint64(seed[:8], uint64(c.nowTime().UnixNano()))
	binary.BigEndian.PutUint64(seed[8:16], fallbackCounter.Add(1))
	sum := sha256.Sum256(seed)
	copy(buf, sum[:])
	return buf
}

func (c *Client) randomHex(nBytes int) string {
	return hex.EncodeToString(c.randomBytes(nBytes))
}

func (c *Client) sample() bool {
	buf := c.randomBytes(4)
	if len(buf) < 4 {
		return false
	}
	return uint64(binary.BigEndian.Uint32(buf)) < sampleThreshold
}

func (c *Client) observeHTTPClient(provider, method string, elapsed time.Duration, outcome string, channel string) {
	if c.metrics == nil {
		return
	}
	if elapsed < 0 {
		elapsed = 0
	}
	name := cleanLabel(provider+" "+method, 100)
	c.metrics.Observe(httpClientSpanKind, name, float64(elapsed)/float64(time.Millisecond), cleanLabel(outcome, 30), sanitizeChannel(channel))
}

// recordHTTPClientSpan forwards the bounded span metadata when the metrics
// sink opts into SpanRecorder. The existing Observe hook above is unchanged.
func (c *Client) recordHTTPClientSpan(ctx context.Context, parentID string, current Trace, started time.Time, elapsed time.Duration, provider, method, outcome string) {
	if c.metrics == nil {
		return
	}
	recorder, ok := c.metrics.(platform.SpanRecorder)
	if !ok {
		return
	}
	if elapsed < 0 {
		elapsed = 0
	}
	recorder.RecordSpan(ctx, platform.SpanEvent{
		Trace:    current,
		ParentID: parentID,
		At:       started.UnixMilli(),
		Duration: float64(elapsed) / float64(time.Millisecond),
		Kind:     httpClientSpanKind,
		Name:     cleanLabel(provider+" "+method, 100),
		Outcome:  cleanLabel(outcome, 30),
		Channel:  sanitizeChannel(current.Channel),
	})
}
