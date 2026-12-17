package twitch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/core"
)

var defaultRetryDelays = []time.Duration{time.Second, 3 * time.Second, 5 * time.Second}

// ErrRefreshUnavailable matches a streamer 401 that no new token could fix.
var ErrRefreshUnavailable = errors.New("twitch: unable to refresh streamer token")

// Request describes one Helix call.
type Request struct {
	Method   string // default GET
	Path     string // relative to /helix, e.g. "channels/followers"
	Query    url.Values
	RawQuery string // appended after Query, keeps caller order
	JSON     any    // encoded without HTML escaping; takes precedence over Body
	Body     []byte

	Worker    string
	Operation string
	Context   core.Fields

	RetryDelays        []time.Duration // waits between 401 retries; empty = 1s, 3s, 5s
	UnauthorizedStatus int             // status when no credential is available; default 403
	Timeout            time.Duration   // per attempt; 0 = none
}

func (r Request) method() string {
	if r.Method == "" {
		return http.MethodGet
	}
	return r.Method
}

// URL is the absolute Helix URL.
func (r Request) URL(base string) string {
	u := strings.TrimRight(base, "/") + "/" + strings.TrimLeft(r.Path, "/")
	query := r.Query.Encode()
	if r.RawQuery != "" {
		if query != "" {
			query += "&"
		}
		query += r.RawQuery
	}
	if query != "" {
		u += "?" + query
	}
	return u
}

func (r Request) body() ([]byte, error) {
	if r.JSON != nil {
		return marshalJSON(r.JSON)
	}
	return r.Body, nil
}

// HelixError is a Helix call that could not run or could not be authorized.
type HelixError struct {
	Role               Role
	ChannelID          string
	Status             int
	Message            string
	RefreshUnavailable bool
	Response           *Response // set when RefreshUnavailable
	Err                error
}

func (e *HelixError) Error() string {
	return fmt.Sprintf("twitch helix (%s): %d %s", e.Role, e.Status, e.Message)
}

func (e *HelixError) Is(target error) bool {
	return target == ErrRefreshUnavailable && e.RefreshUnavailable
}

func (e *HelixError) Unwrap() error { return e.Err }

// Helix sends one request with cred and returns any status. It never retries.
func (c *Client) Helix(ctx context.Context, cred Credential, req Request) (*Response, error) {
	body, err := req.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, req.method(), req.URL(c.helixBase), cred.Header(), body, req.Timeout)
}

func mergeFields(parts ...core.Fields) core.Fields {
	out := core.Fields{}
	for _, part := range parts {
		for k, v := range part {
			out[k] = v
		}
	}
	return out
}

// withUnauthorizedRetry is executeHelixRequestWith401Retry.
// onUnauthorized returns retry=false to stop retrying.
func (c *Client) withUnauthorizedRetry(ctx context.Context, req Request, cred *Credential, logContext core.Fields,
	onUnauthorized func(ctx context.Context, attempt int) (retry bool, err error), stopOnRefreshError bool) (*Response, error) {
	delays := req.RetryDelays
	if len(delays) == 0 {
		delays = defaultRetryDelays
	}
	initialHeader := cred.Header()
	response, err := c.Helix(ctx, *cred, req)
	if err != nil {
		return nil, err
	}
	retries := 0
	for i := 0; response.Status == http.StatusUnauthorized && i < len(delays); i++ {
		attempt := i + 1
		c.record(ctx, levelWarn, toBoth, "", mergeFields(core.Fields{
			"worker": req.Worker, "operation": req.Operation,
			"message": "Received Twitch 401. Refreshing token and retrying request.",
			"attempt": attempt, "maxRetries": len(delays), "retryInMs": delays[i].Milliseconds(),
		}, logContext))
		retry, hookErr := onUnauthorized(ctx, attempt)
		if hookErr != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			c.record(ctx, levelError, toBoth, "", mergeFields(core.Fields{
				"worker": req.Worker, "operation": req.Operation,
				"message": "Token refresh hook failed during Twitch 401 retry.", "attempt": attempt, "error": errText(hookErr),
			}, logContext))
			if stopOnRefreshError {
				break
			}
		} else if !retry {
			break
		}
		if err := c.sleep(ctx, delays[i]); err != nil {
			return nil, err
		}
		if response, err = c.Helix(ctx, *cred, req); err != nil {
			return nil, err
		}
		retries++
	}
	if response.Status == http.StatusUnauthorized {
		c.record(ctx, levelError, toBoth, "", mergeFields(core.Fields{
			"worker": req.Worker, "operation": req.Operation,
			"message": "Twitch 401 persisted after retries. Continuing workflow.", "retriesAttempted": retries,
		}, logContext))
		channelID, _ := logContext["channelID"].(string)
		c.cacheOAuthAPIFailure(ctx, apiFailure{
			url: req.URL(c.helixBase), method: req.method(), worker: req.Worker, operation: req.Operation,
			channelID: channelID, headers: initialHeader, status: response.Status,
			body: string(response.Body), context: logContext,
		})
	}
	return response, nil
}

// HelixApp is executeHelixAppRequestWith401Retry: app token, re-read from the
// cache on each 401.
func (c *Client) HelixApp(ctx context.Context, req Request) (*Response, error) {
	c = c.WithCaller(c.operationCaller(req.Operation))
	fail := func(err error) (*Response, error) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		c.record(ctx, levelError, toBoth, "", mergeFields(core.Fields{
			"worker": req.Worker, "operation": req.Operation,
			"message": "Failed to get Twitch app header for request.", "error": errText(err),
		}, req.Context))
		return nil, &HelixError{Role: RoleApp, Status: http.StatusInternalServerError, Message: msgAppTokenFailed, Err: err}
	}
	cred, err := c.AppCredential(ctx)
	if err != nil {
		return fail(err)
	}
	response, err := c.withUnauthorizedRetry(ctx, req, &cred, req.Context, func(ctx context.Context, _ int) (bool, error) {
		next, err := c.AppCredential(ctx)
		if err != nil {
			return false, err
		}
		cred = next
		return true, nil
	}, false)
	if err != nil {
		return fail(err)
	}
	return response, nil
}

func (r Request) unauthorizedStatus() int {
	if r.UnauthorizedStatus != 0 {
		return r.UnauthorizedStatus
	}
	return http.StatusForbidden
}

// HelixBot is executeHelixBotRequestWith401Retry: bot token, re-read on each 401.
func (c *Client) HelixBot(ctx context.Context, req Request) (*Response, error) {
	c = c.WithCaller(c.operationCaller(req.Operation))
	cred, err := c.BotCredential(ctx)
	if err != nil {
		return nil, &HelixError{Role: RoleBot, ChannelID: BotAccountID, Status: req.unauthorizedStatus(), Message: err.Error(), Err: err}
	}
	return c.withUnauthorizedRetry(ctx, req, &cred, req.Context, func(ctx context.Context, _ int) (bool, error) {
		if next, err := c.BotCredential(ctx); err == nil {
			cred = next
		}
		return true, nil
	}, false)
}

// HelixStreamer is executeHelixStreamerRequestWith401Retry: on 401 it asks
// for a token other than the rejected one; when none exists it stops and
// returns HelixError{Status: 503, RefreshUnavailable: true, Response}.
func (c *Client) HelixStreamer(ctx context.Context, channelID string, req Request) (*Response, error) {
	c = c.WithCaller(c.operationCaller(req.Operation))
	cred, err := c.StreamerCredential(ctx, channelID, "")
	if err != nil {
		return nil, &HelixError{Role: RoleStreamer, ChannelID: channelID, Status: req.unauthorizedStatus(), Message: err.Error(), Err: err}
	}
	logContext := mergeFields(core.Fields{"channelID": channelID}, req.Context)
	refreshUnavailable := false
	response, err := c.withUnauthorizedRetry(ctx, req, &cred, logContext, func(ctx context.Context, _ int) (bool, error) {
		refreshUnavailable = true
		rejected := cred.Token
		next, err := c.StreamerCredential(ctx, channelID, rejected)
		if err == nil && next.Token != rejected {
			cred = next
			refreshUnavailable = false
			return true, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		refreshMessage := ""
		if err != nil {
			refreshMessage = err.Error()
		}
		c.record(ctx, levelWarn, toBoth, "", mergeFields(core.Fields{
			"worker": req.Worker, "operation": req.Operation,
			"message": "Unable to refresh streamer header during 401 retry.", "channelID": channelID, "refreshMessage": refreshMessage,
		}, req.Context))
		return false, nil
	}, true)
	if err != nil {
		return nil, err
	}
	if refreshUnavailable {
		return response, &HelixError{Role: RoleStreamer, ChannelID: channelID, Status: http.StatusServiceUnavailable,
			Message: "Unable to refresh Twitch streamer token", RefreshUnavailable: true, Response: response}
	}
	return response, nil
}
