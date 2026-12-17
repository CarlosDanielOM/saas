package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	viewerLookupTimeout = 2500 * time.Millisecond
	helixUsersPath      = "users"
)

type viewerResolver interface {
	Resolve(ctx context.Context, login string) (string, bool, error)
}

type helixViewerResolver struct {
	twitch platform.Twitch
}

var _ viewerResolver = (*helixViewerResolver)(nil)

func newHelixViewerResolver(env *platform.Env) *helixViewerResolver {
	if env == nil {
		return &helixViewerResolver{}
	}
	return &helixViewerResolver{twitch: env.Twitch}
}

func (s *store) ResolveViewerID(ctx context.Context, login string) (string, bool, error) {
	ctx = normalizeContext(ctx)
	if !validViewerLogin(login) {
		return "", false, nil
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if s == nil || s.viewers == nil {
		return "", false, errors.New("ast state: viewer resolver is not configured")
	}
	return s.viewers.Resolve(ctx, login)
}

func (r *helixViewerResolver) Resolve(ctx context.Context, login string) (string, bool, error) {
	if r == nil || r.twitch == nil {
		return "", false, errors.New("ast state: Twitch integration is not configured")
	}
	ctx = normalizeContext(ctx)
	callCtx, cancel := context.WithTimeout(ctx, viewerLookupTimeout)
	defer cancel()

	resp, err := r.twitch.Helix(
		callCtx,
		platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		http.MethodGet,
		helixUsersPath,
		url.Values{"login": []string{login}},
		nil,
	)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", false, ctxErr
		}
		if callErr := callCtx.Err(); callErr != nil {
			return "", false, callErr
		}
		return "", false, err
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", false, ctxErr
	}
	if callErr := callCtx.Err(); callErr != nil {
		return "", false, callErr
	}
	if resp.Status < http.StatusOK || resp.Status >= http.StatusMultipleChoices {
		return "", false, fmt.Errorf("twitch users lookup failed with status %d", resp.Status)
	}
	return parseTwitchUserLookup(resp.Body, login)
}

func parseTwitchUserLookup(body []byte, login string) (string, bool, error) {
	if len(body) == 0 {
		return "", false, errors.New("twitch users lookup returned an empty response")
	}
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", false, fmt.Errorf("decode twitch users response: %w", err)
	}
	if doc.Map(payload) == nil {
		return "", false, errors.New("twitch users lookup returned an invalid response")
	}
	if twitchErrorTruthy(doc.Get(payload, "error")) {
		return "", false, errors.New("twitch users lookup failed")
	}
	data := doc.Array(payload, "data")
	if len(data) == 0 {
		return "", false, nil
	}
	user := data[0]
	userLogin := doc.String(user, "login")
	if userLogin == "" || strings.ToLower(userLogin) != login {
		return "", false, nil
	}
	id := doc.String(user, "id")
	if !validTwitchUserID(id) {
		return "", false, nil
	}
	return id, true, nil
}

func twitchErrorTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	default:
		return true
	}
}

func validViewerLogin(login string) bool {
	if len(login) == 0 || len(login) > 25 {
		return false
	}
	for i := 0; i < len(login); i++ {
		c := login[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

// validTwitchUserID matches /^[1-9]\d{0,29}$/ on ASCII bytes.
func validTwitchUserID(id string) bool {
	if len(id) == 0 || len(id) > 30 {
		return false
	}
	if id[0] < '1' || id[0] > '9' {
		return false
	}
	for i := 1; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}
