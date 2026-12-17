package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// HelixOptions controls optional observability/retry behavior for a Helix
// request. Helix itself uses the defaults from twitch_helix_retry.ts.
type HelixOptions struct {
	Worker        string
	Operation     string
	Context       map[string]any
	RetryDelays   []time.Duration
	RequestURL    string
	RequestMethod string
	// DisableRetries performs one request with no 401 token refresh, retry or
	// OAuth failure diagnostics. Roles removal uses it to mirror the baseline
	// direct Helix fetch, which only resolves streamer headers once.
	DisableRetries bool
}

func buildHelixURL(path string, query url.Values) string {
	target := helixBaseURL + strings.TrimLeft(path, "/")
	if query != nil {
		encoded := query.Encode()
		if encoded != "" {
			if strings.Contains(target, "?") {
				target += "&" + encoded
			} else {
				target += "?" + encoded
			}
		}
	}
	return target
}

// effectiveQuery enforces the bot moderator account for moderator calls.
// The caller's url.Values is never mutated.
func effectiveQuery(query url.Values, auth platform.TwitchAuth) url.Values {
	if auth.Kind != platform.TwitchAuthModerator {
		return query
	}
	cloned := url.Values{}
	for key, values := range query {
		cloned[key] = append([]string(nil), values...)
	}
	cloned.Set("moderator_id", BotAccountID)
	return cloned
}

func encodeHelixBody(body any) ([]byte, bool, error) {
	if body == nil {
		return nil, false, nil
	}
	switch typed := body.(type) {
	case []byte:
		return append([]byte(nil), typed...), true, nil
	case json.RawMessage:
		return append([]byte(nil), typed...), true, nil
	case string:
		return []byte(typed), true, nil
	case io.Reader:
		encoded, err := io.ReadAll(typed)
		if err != nil {
			return nil, false, err
		}
		return encoded, true, nil
	default:
		encoded, err := wire.MarshalJSON(body)
		if err != nil {
			return nil, false, err
		}
		return encoded, true, nil
	}
}

func (c *Client) doHelixRequest(ctx context.Context, method, targetURL string, header authHeader, body []byte, hasBody bool) (platform.HelixResponse, error) {
	doer, err := c.httpDoer()
	if err != nil {
		return platform.HelixResponse{}, err
	}
	timeout := defaultHelixTimeout
	if c != nil && c.helixTimeout > 0 {
		timeout = c.helixTimeout
	}
	requestContext, cancel := context.WithTimeout(ensureContext(ctx), timeout)
	defer cancel()
	var reader io.Reader
	if hasBody {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(requestContext, method, targetURL, reader)
	if err != nil {
		return platform.HelixResponse{}, err
	}
	header.apply(request)
	response, err := doer.Do(request)
	if err != nil {
		return platform.HelixResponse{}, err
	}
	if response == nil {
		return platform.HelixResponse{}, errors.New("twitch: http response is nil")
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	var responseBody []byte
	if response.Body != nil {
		responseBody, err = io.ReadAll(io.LimitReader(response.Body, maxHelixResponseBytes+1))
		if err != nil {
			return platform.HelixResponse{}, err
		}
		if len(responseBody) > maxHelixResponseBytes {
			return platform.HelixResponse{}, errors.New("twitch: response body exceeds limit")
		}
	}
	if responseBody == nil {
		responseBody = []byte{}
	}
	headerCopy := http.Header{}
	if response.Header != nil {
		headerCopy = response.Header.Clone()
	}
	return platform.HelixResponse{
		Status: response.StatusCode,
		Header: headerCopy,
		Body:   responseBody,
	}, nil
}

func stripBearer(value string) string {
	if len(value) >= 6 && strings.EqualFold(value[:6], "bearer") {
		index := 6
		for index < len(value) {
			switch value[index] {
			case ' ', '\t', '\n', '\r', '\v', '\f':
				index++
				continue
			}
			break
		}
		if index > 6 {
			return value[index:]
		}
	}
	return value
}

func helixEndpointFromURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "unknown"
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	for index := len(parts) - 1; index >= 0; index-- {
		if parts[index] != "" {
			return parts[index]
		}
	}
	return "unknown"
}

func copyContextFields(context map[string]any) map[string]any {
	out := make(map[string]any, len(context))
	for key, value := range context {
		out[key] = value
	}
	return out
}

func mergeContextFields(base, context map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(context))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range context {
		out[key] = value
	}
	return out
}

func (c *Client) resolveAuthHeader(ctx context.Context, auth platform.TwitchAuth) (authHeader, error) {
	switch auth.Kind {
	case platform.TwitchAuthApp:
		return c.resolveAppHeader(ctx)
	case platform.TwitchAuthBot, platform.TwitchAuthModerator:
		return c.resolveBotHeader(ctx)
	case platform.TwitchAuthStreamer:
		return c.resolveStreamerHeader(ctx, auth.ChannelID, auth.RejectedAccessToken)
	default:
		return authHeader{}, &AuthError{
			Kind:    auth.Kind,
			Message: "Unsupported Twitch auth kind: " + auth.Kind,
		}
	}
}

// Helix satisfies platform.Twitch with the baseline direct-fetch semantics:
// non-2xx responses, including 401, return as responses without refreshing or
// invalidating tokens, retrying or caching OAuth diagnostics. Only the
// baseline retry-wrapper callers use HelixWithOptions with retries enabled.
func (c *Client) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	return c.HelixWithOptions(ctx, auth, method, path, query, body, HelixOptions{DisableRetries: true})
}

// HelixWithOptions performs a Helix request with the explicit observability
// and 401 retry-wrapper behavior used by callers that need it. Callers that
// mirror baseline direct fetch must pass DisableRetries (use Helix instead).
func (c *Client) HelixWithOptions(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options HelixOptions) (platform.HelixResponse, error) {
	ctx = ensureContext(ctx)
	if c == nil {
		return platform.HelixResponse{}, errors.New("twitch: client is not configured")
	}
	if err := ctx.Err(); err != nil {
		return platform.HelixResponse{}, err
	}
	if method == "" {
		method = http.MethodGet
	}
	encodedBody, hasBody, err := encodeHelixBody(body)
	if err != nil {
		return platform.HelixResponse{}, err
	}
	header, err := c.resolveAuthHeader(ctx, auth)
	if err != nil {
		if ctx.Err() != nil {
			return platform.HelixResponse{}, ctx.Err()
		}
		return platform.HelixResponse{}, err
	}
	initialHeader := header
	targetURL := buildHelixURL(path, effectiveQuery(query, auth))

	contextFields := map[string]any{}
	hasContext := auth.Kind == platform.TwitchAuthStreamer || options.Context != nil
	for key, value := range options.Context {
		contextFields[key] = value
	}
	if auth.Kind == platform.TwitchAuthStreamer {
		if _, exists := contextFields["channelID"]; !exists {
			contextFields["channelID"] = auth.ChannelID
		}
	}

	response, err := c.doHelixRequest(ctx, method, targetURL, header, encodedBody, hasBody)
	if err != nil {
		return platform.HelixResponse{}, err
	}
	if options.DisableRetries {
		return response, nil
	}
	delays := options.RetryDelays
	if len(delays) == 0 {
		delays = defaultHelixRetries
	}
	retriesAttempted := 0
	refreshUnavailable := false
	for retryIndex := 0; response.Status == http.StatusUnauthorized && retryIndex < len(delays); retryIndex++ {
		delay := delays[retryIndex]
		attempt := retryIndex + 1
		baseFields := map[string]any{
			"attempt":    attempt,
			"maxRetries": len(delays),
			"retryInMs":  delay.Milliseconds(),
		}
		if options.Operation != "" {
			baseFields["operation"] = options.Operation
		}
		c.log(ctx, platform.LogLevelWarn, options.Worker, "Received Twitch 401. Refreshing token and retrying request.",
			mergeContextFields(baseFields, contextFields), platform.LogOptions{Destination: platform.LogDestinationBoth})

		proceed := true
		switch auth.Kind {
		case platform.TwitchAuthApp:
			newHeader, refreshErr := c.resolveAppHeader(ctx)
			if refreshErr != nil {
				if ctx.Err() != nil {
					return platform.HelixResponse{}, ctx.Err()
				}
				fields := map[string]any{
					"attempt": attempt,
					"error":   refreshErr.Error(),
				}
				if options.Operation != "" {
					fields["operation"] = options.Operation
				}
				c.log(ctx, platform.LogLevelError, options.Worker, "Token refresh hook failed during Twitch 401 retry.",
					mergeContextFields(fields, contextFields), platform.LogOptions{Destination: platform.LogDestinationBoth})
			} else {
				header = newHeader
			}
		case platform.TwitchAuthBot, platform.TwitchAuthModerator:
			newHeader, refreshErr := c.resolveBotHeader(ctx)
			if refreshErr != nil {
				if ctx.Err() != nil {
					return platform.HelixResponse{}, ctx.Err()
				}
			} else {
				header = newHeader
			}
		case platform.TwitchAuthStreamer:
			rejectedToken := stripBearer(header.Authorization)
			newHeader, refreshErr := c.resolveStreamerHeader(ctx, auth.ChannelID, rejectedToken)
			if ctx.Err() != nil {
				return platform.HelixResponse{}, ctx.Err()
			}
			if refreshErr != nil || newHeader.Authorization == header.Authorization {
				refreshUnavailable = true
				refreshMessage := "Success"
				if refreshErr != nil {
					refreshMessage = refreshErr.Error()
				}
				fields := map[string]any{
					"channelID":      auth.ChannelID,
					"refreshMessage": refreshMessage,
				}
				if options.Operation != "" {
					fields["operation"] = options.Operation
				}
				c.log(ctx, platform.LogLevelWarn, options.Worker, "Unable to refresh streamer header during 401 retry.",
					mergeContextFields(fields, contextFields), platform.LogOptions{Destination: platform.LogDestinationBoth})
				proceed = false
			} else {
				header = newHeader
			}
		default:
			proceed = false
		}
		if !proceed {
			break
		}
		if err := c.sleep(ctx, delay); err != nil {
			return platform.HelixResponse{}, err
		}
		nextResponse, err := c.doHelixRequest(ctx, method, targetURL, header, encodedBody, hasBody)
		if err != nil {
			return platform.HelixResponse{}, err
		}
		response = nextResponse
		retriesAttempted++
	}
	if response.Status == http.StatusUnauthorized {
		fields := map[string]any{"retriesAttempted": retriesAttempted}
		if options.Operation != "" {
			fields["operation"] = options.Operation
		}
		c.log(ctx, platform.LogLevelError, options.Worker, "Twitch 401 persisted after retries. Continuing workflow.",
			mergeContextFields(fields, contextFields), platform.LogOptions{Destination: platform.LogDestinationBoth})

		requestURL := options.RequestURL
		if requestURL == "" {
			requestURL = targetURL
		}
		headerMap := initialHeader.mapValue()
		clientID := initialHeader.ClientID
		if clientID == "" {
			clientID = c.clientID()
		}
		if clientID == "" {
			clientID = "unknown"
		}
		methodForRecord := options.RequestMethod
		if methodForRecord == "" {
			methodForRecord = method
		}
		record := oauthAPIFailureRecord{
			Timestamp:      wire.FormatISO(c.now()),
			Endpoint:       helixEndpointFromURL(requestURL),
			URL:            requestURL,
			Method:         methodForRecord,
			Headers:        sanitizeHeaders(headerMap),
			ClientID:       clientID,
			ResponseStatus: response.Status,
			Worker:         options.Worker,
			Operation:      options.Operation,
		}
		if rawChannelID, ok := contextFields["channelID"].(string); ok && rawChannelID != "" {
			record.ChannelID = rawChannelID
		}
		if hasContext {
			record.Context = copyContextFields(contextFields)
		}
		c.cacheOAuthAPIFailure(ctx, record)
	}
	if refreshUnavailable {
		return refreshUnavailableResponse(response), nil
	}
	return response, nil
}

// refreshUnavailableResponse mirrors executeHelixStreamerRequestWith401Retry:
// when a 401 cannot obtain a distinct refreshed streamer credential it reports
// a synthetic 503 transient failure instead of exposing the bare 401 as proof
// that authorization was revoked. The Twitch caller API stays unchanged.
func refreshUnavailableResponse(original platform.HelixResponse) platform.HelixResponse {
	header := http.Header(nil)
	if original.Header != nil {
		header = original.Header.Clone()
	}
	return platform.HelixResponse{
		Status: http.StatusServiceUnavailable,
		Header: header,
		Body:   []byte(`{"error":"ServiceUnavailable","status":503,"message":"Unable to refresh Twitch streamer token"}`),
	}
}
