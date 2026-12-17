package roles

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"dimacron/internal/doc"
	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

// Role names persisted by the temporary-role worker.
const (
	RoleVIP       = "vip"
	RoleModerator = "moderator"
)

// RemovalResult mirrors the baseline removeChannelVIP / removeChannelModerator
// response object.
type RemovalResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

// Remover performs the actual Twitch role removals using the shared Twitch
// integration and invalidates the moderator cache after a moderator removal.
type Remover struct {
	env   *platform.Env
	cache Cache
}

// NewRemover creates a remover bound to env and the shared cache adapter.
func NewRemover(env *platform.Env, cache Cache) *Remover {
	return &Remover{env: env, cache: cache}
}

// ShouldDiscardRoleRecordForAPIError reports whether a Twitch error means the
// role is already gone, so the expired record should be deleted anyway.
func ShouldDiscardRoleRecordForAPIError(message string) bool {
	normalized := strings.ToLower(message)
	return strings.Contains(normalized, "not a vip") ||
		strings.Contains(normalized, "is not vip") ||
		strings.Contains(normalized, "not a moderator") ||
		strings.Contains(normalized, "is not moderator") ||
		strings.Contains(normalized, "does not have moderator")
}

type helixOptionsCaller interface {
	HelixWithOptions(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options twitchclient.HelixOptions) (platform.HelixResponse, error)
}

// deleteWithStreamerAuth mirrors the baseline direct Helix DELETE: resolve the
// channel's streamer header once and send the DELETE without the shared 401
// refresh/retry wrapper. When a platform Twitch implementation supports the
// shared options boundary, retries are disabled explicitly.
func (r *Remover) deleteWithStreamerAuth(ctx context.Context, channelID, path string, query url.Values) (platform.HelixResponse, error) {
	auth := platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}
	if caller, ok := r.env.Twitch.(helixOptionsCaller); ok {
		return caller.HelixWithOptions(ctx, auth, http.MethodDelete, path, query, nil, twitchclient.HelixOptions{DisableRetries: true})
	}
	return r.env.Twitch.Helix(ctx, auth, http.MethodDelete, path, query, nil)
}

// RemoveVIP ports functions/channels/remove_vip.channel.ts. The baseline uses
// the channel's streamer header for the Helix DELETE, so the call uses streamer
// authentication for that channel.
func (r *Remover) RemoveVIP(ctx context.Context, channelID, userID string) RemovalResult {
	if r == nil || r.env == nil || r.env.Twitch == nil {
		r.logFailure(ctx, "removeChannelVIP", channelID, userID, errors.New("Twitch integration is not configured"))
		return RemovalResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	query := url.Values{}
	query.Set("user_id", userID)
	query.Set("broadcaster_id", channelID)
	response, err := r.deleteWithStreamerAuth(ctx, channelID, "channels/vips", query)
	if err != nil {
		if isStreamerAuthError(err) {
			return permissionError(err)
		}
		r.logFailure(ctx, "removeChannelVIP", channelID, userID, err)
		return RemovalResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		payload, decodeErr := decodeTwitchError(response.Body)
		if decodeErr != nil {
			r.logFailure(ctx, "removeChannelVIP", channelID, userID, decodeErr)
			return RemovalResult{Error: true, Message: "Internal server error", Type: "error"}
		}
		return RemovalResult{
			Error:   true,
			Message: payload.message,
			Status:  payload.status,
			Type:    payload.kind,
		}
	}
	return RemovalResult{Error: false, Message: "Success", Status: http.StatusOK}
}

// RemoveModerator ports functions/channels/remove_moderator.channel.ts,
// including the moderator cache invalidation after Twitch accepts the DELETE.
func (r *Remover) RemoveModerator(ctx context.Context, channelID, userID string) RemovalResult {
	if r == nil || r.env == nil || r.env.Twitch == nil {
		r.logFailure(ctx, "removeChannelModerator", channelID, userID, errors.New("Twitch integration is not configured"))
		return RemovalResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("user_id", userID)
	response, err := r.deleteWithStreamerAuth(ctx, channelID, "moderation/moderators", query)
	if err != nil {
		if isStreamerAuthError(err) {
			return permissionError(err)
		}
		r.logFailure(ctx, "removeChannelModerator", channelID, userID, err)
		return RemovalResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		payload, decodeErr := decodeTwitchError(response.Body)
		if decodeErr != nil {
			r.logFailure(ctx, "removeChannelModerator", channelID, userID, decodeErr)
			return RemovalResult{Error: true, Message: "Internal server error", Type: "error"}
		}
		return RemovalResult{
			Error:   true,
			Message: payload.message,
			Status:  payload.status,
			Type:    payload.kind,
		}
	}
	if err := r.invalidateModeratorCache(ctx, channelID, userID); err != nil {
		r.logFailure(ctx, "removeChannelModerator", channelID, userID, err)
		return RemovalResult{Error: true, Message: "Internal server error", Type: "error"}
	}
	return RemovalResult{Error: false, Message: "Moderator removed", Status: http.StatusOK, Type: "success"}
}

type twitchErrorPayload struct {
	message string
	status  int
	kind    string
}

func decodeTwitchError(body []byte) (twitchErrorPayload, error) {
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		return twitchErrorPayload{}, err
	}
	return twitchErrorPayload{
		message: doc.String(payload, "message"),
		status:  int(doc.Int(payload, "status")),
		kind:    doc.String(payload, "error"),
	}, nil
}

func isStreamerAuthError(err error) bool {
	var authErr *twitchclient.AuthError
	return errors.As(err, &authErr) && authErr.Kind == platform.TwitchAuthStreamer
}

func permissionError(err error) RemovalResult {
	message := err.Error()
	var authErr *twitchclient.AuthError
	if errors.As(err, &authErr) {
		message = authErr.Message
	}
	return RemovalResult{
		Error:   true,
		Message: message,
		Status:  http.StatusForbidden,
		Type:    "permission_error",
	}
}

func (r *Remover) logFailure(ctx context.Context, function, channelID, userID string, err error) {
	if r == nil || r.env == nil || r.env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	message := "Twitch role removal failed"
	if err != nil {
		message = err.Error()
	}
	_ = r.env.Log.Log(ctx, platform.LogLevelError, function, "Twitch role removal failed", map[string]any{
		"function":  function,
		"channelID": channelID,
		"userID":    userID,
		"error":     message,
	}, logOptionsForChannel(channelID))
}
