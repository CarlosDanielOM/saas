package growth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	httpx "dimacron/internal/adapters/http"
	"dimacron/internal/platform"
)

// HTTP delivery for POST /v1/commercial/events. Mirrors
// createCommercialDelivery in commercial_sync.ts.

type commercialDeliveryConfig struct {
	URL         string
	BusinessKey string
	TimeoutMs   int64
	Doer        platform.Doer
}

func commercialEventsEndpoint(rawURL string) (string, error) {
	if rawURL == "" {
		return "", errors.New("growth url is invalid")
	}
	base, err := url.Parse(rawURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", errors.New("growth url is invalid")
	}
	scheme := strings.ToLower(base.Scheme)
	if (scheme != "http" && scheme != "https") || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" {
		return "", errors.New("growth url must be a plain http(s) URL")
	}
	path := base.EscapedPath()
	path = strings.TrimRight(path, "/")
	return scheme + "://" + base.Host + path + "/v1/commercial/events", nil
}

func commercialNewDelivery(config commercialDeliveryConfig) (commercialDeliveryFunc, error) {
	endpoint, err := commercialEventsEndpoint(config.URL)
	if err != nil {
		return nil, err
	}
	if !ValidRoleToken(config.BusinessKey) {
		return nil, errors.New("growth business key is invalid")
	}
	authorization := "Bearer " + config.BusinessKey
	timeoutMs := config.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = 5_000
	}
	doer := config.Doer
	if doer == nil {
		return nil, errors.New("growth http client is unavailable")
	}
	return func(ctx context.Context, bodies []string) (commercialDeliveryOutcome, error) {
		if len(bodies) == 0 {
			return commercialDeliveryOutcome{Kind: commercialOutcomeOK, Accepted: 0, Deduplicated: 0}, nil
		}
		body := `{"events":[` + strings.Join(bodies, ",") + `]}`
		requestCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
		defer cancel()
		requestCtx = httpx.WithManualRedirect(requestCtx)
		req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, strings.NewReader(body))
		if err != nil {
			return commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: "network"}, nil
		}
		req.Header.Set("authorization", authorization)
		req.Header.Set("content-type", "application/json")
		res, err := doer.Do(req)
		if err != nil || res == nil {
			code := "network"
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
				code = "timeout"
			} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				code = "timeout"
			}
			return commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: code}, nil
		}
		if res.Body != nil {
			defer res.Body.Close()
		}
		if res.StatusCode == http.StatusOK {
			accepted, deduplicated, ok := commercialReadAck(res.Body, len(bodies))
			if !ok {
				return commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: "bad_ack"}, nil
			}
			return commercialDeliveryOutcome{Kind: commercialOutcomeOK, Accepted: accepted, Deduplicated: deduplicated}, nil
		}
		if res.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		}
		switch {
		case res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusConflict || res.StatusCode == http.StatusRequestEntityTooLarge:
			return commercialDeliveryOutcome{Kind: commercialOutcomeRejected, Status: res.StatusCode}, nil
		case res.StatusCode == http.StatusRequestTimeout || res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500:
			return commercialDeliveryOutcome{Kind: commercialOutcomeRetry, Code: fmt.Sprintf("http_%d", res.StatusCode)}, nil
		case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
			return commercialDeliveryOutcome{Kind: commercialOutcomeHalt, Code: "unauthorized"}, nil
		default:
			return commercialDeliveryOutcome{Kind: commercialOutcomeHalt, Code: fmt.Sprintf("http_%d", res.StatusCode)}, nil
		}
	}, nil
}

func commercialReadAck(body io.Reader, sent int) (int, int, bool) {
	if body == nil {
		return 0, 0, false
	}
	dec := json.NewDecoder(io.LimitReader(body, 1<<20))
	dec.UseNumber()
	var ack map[string]any
	if err := dec.Decode(&ack); err != nil || ack == nil {
		return 0, 0, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return 0, 0, false
	}
	number := func(key string) (int, bool) {
		raw, ok := ack[key]
		if !ok || raw == nil {
			return 0, false
		}
		n, ok := growthSafeInteger(raw)
		if !ok || n < 0 {
			return 0, false
		}
		return int(n), true
	}
	accepted, okA := number("accepted")
	deduplicated, okD := number("deduplicated")
	if !okA || !okD || accepted+deduplicated != sent {
		return 0, 0, false
	}
	return accepted, deduplicated, true
}
