package functions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	overlayControlTimeout     = 10000 * time.Millisecond
	overlayResponseByteLimit  = 4 << 20
	overlayControlFailedLabel = "Overlay control failed"
)

// overlayBaseURL mirrors:
// process.env.INTERNAL_API_URL || (NODE_ENV === 'production'
//
//	? 'http://dima-server:3000'
//	: getUrl())
//
// where getUrl returns the public API in ENVIRONMENT=production and
// http://localhost:3000 otherwise.
func overlayBaseURL(env *platform.Env) string {
	return internalAPIBase(env)
}

// overlayEncodeURIComponent matches JavaScript encodeURIComponent for UTF-8
// bytes: only A-Z a-z 0-9 - _ . ! ~ * ' ( ) stay unescaped.
func overlayEncodeURIComponent(value string) string {
	return wire.EncodeURIComponent(value)
}

func overlaySendQueueControl(ctx context.Context, env *platform.Env, channel, token, action, platformName string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if env == nil || env.HTTP == nil {
		return "", errors.New("overlay: HTTP client unavailable")
	}
	endpoint := overlayBaseURL(env) + "/overlay-studio/" + overlayEncodeURIComponent(channel) + "/queue"
	payload, err := json.Marshal(struct {
		Action   string `json:"action"`
		Platform string `json:"platform"`
	}{Action: action, Platform: platformName})
	if err != nil {
		return "", err
	}
	requestContext, cancel := context.WithTimeout(ctx, overlayControlTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := env.HTTP.Do(request)
	if err != nil {
		return "", err
	}
	if response == nil {
		return "", errors.New("overlay: nil HTTP response")
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	var body []byte
	if response.Body != nil {
		body, err = io.ReadAll(io.LimitReader(response.Body, overlayResponseByteLimit+1))
		if err != nil {
			return "", err
		}
		if len(body) > overlayResponseByteLimit {
			return "", errors.New("overlay: response body exceeds limit")
		}
	}
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return "", err
	}
	if decoded == nil {
		return "", errors.New("overlay: null response body")
	}
	message := ""
	messageProvided := false
	if object, ok := decoded.(map[string]any); ok {
		if rawMessage, exists := object["message"]; exists && Truthy(rawMessage) {
			message = ValueString(rawMessage)
			messageProvided = true
		}
	}
	if response.StatusCode >= 200 && response.StatusCode <= 299 {
		return "", nil
	}
	if !messageProvided {
		message = overlayControlFailedLabel
	}
	return "Error: " + message, nil
}
