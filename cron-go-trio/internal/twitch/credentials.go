package twitch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"dimacron/internal/core"
)

// Role names whose token authorizes a Helix request.
type Role string

const (
	RoleApp      Role = "app"
	RoleBot      Role = "bot"
	RoleStreamer Role = "streamer"
)

// ErrTokenUnavailable matches every token and credential failure.
var ErrTokenUnavailable = errors.New("twitch: token unavailable")

// TokenError explains why no token could be produced.
type TokenError struct {
	UserID  string
	Reason  string // e.g. refresh_token_not_found, refresh_failed, refresh_lock_unavailable, exception
	Kind    string // refresh kind: transient_failure or permanent_failure
	Status  int    // Twitch OAuth status when known
	Message string // safe diagnostic summary when known
	Err     error
}

func (e *TokenError) Error() string {
	text := fmt.Sprintf("twitch token for %s unavailable: %s", e.UserID, e.Reason)
	if e.Kind != "" {
		text += " (" + e.Kind + ")"
	}
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

func (e *TokenError) Is(target error) bool { return target == ErrTokenUnavailable }
func (e *TokenError) Unwrap() error        { return e.Err }

// AuthError is a header failure with dimabot's user-facing message.
type AuthError struct {
	Role    Role
	UserID  string
	Message string
	Err     error
}

func (e *AuthError) Error() string        { return e.Message }
func (e *AuthError) Is(target error) bool { return target == ErrTokenUnavailable }
func (e *AuthError) Unwrap() error        { return e.Err }

// Messages copied from src/utils/header.ts and twitch_helix_retry.ts.
const (
	msgAppTokenFailed      = "Failed to get Twitch app token"
	msgBotNoPermissions    = "Bot's account does not have the permissions required"
	msgStreamerNotFound    = "[⚠️] Streamer not found for ID: %s [/⚠️]"
	msgStreamerNoPerms     = "[⚠️] Streamer does not have valid permissions to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]"
	msgStreamerNoToken     = "[⚠️] Streamer does not have valid permissions token to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]"
	msgBotNotAuthenticated = "Bot does not have valid authentication. Please authorize the bot account."
)

// Credential authorizes Helix requests as one role.
type Credential struct {
	Role     Role
	UserID   string // bot or streamer ID; "" for the app
	ClientID string
	Token    Secret
}

// Header is the Twitch header object: Client-Id, Bearer token, JSON body.
func (c Credential) Header() http.Header {
	return http.Header{
		"Client-Id":     {c.ClientID},
		"Authorization": {"Bearer " + c.Token.Reveal()},
		"Content-Type":  {"application/json"},
	}
}

// AppCredential is getTwitchAppHeader.
func (c *Client) AppCredential(ctx context.Context) (Credential, error) {
	token, err := c.AppToken(ctx)
	if err != nil {
		return Credential{}, &AuthError{Role: RoleApp, Message: msgAppTokenFailed, Err: err}
	}
	return Credential{Role: RoleApp, ClientID: c.clientID(), Token: token}, nil
}

// BotCredential is getTwitchBotHeader.
func (c *Client) BotCredential(ctx context.Context) (Credential, error) {
	token, err := c.BotToken(ctx)
	if err != nil {
		c.record(ctx, levelError, toConsole, "", core.Fields{"message": "[DEV NOTIFICATION - ERROR]: " + msgBotNotAuthenticated})
		return Credential{}, &AuthError{Role: RoleBot, UserID: BotAccountID, Message: msgBotNoPermissions, Err: err}
	}
	return Credential{Role: RoleBot, UserID: BotAccountID, ClientID: c.clientID(), Token: token}, nil
}

// ModeratorCredential is getTwitchModeratorHeader: moderation always runs as
// the bot (moderator_id = BotAccountID). The arguments only identify the
// requester and never choose the token.
func (c *Client) ModeratorCredential(ctx context.Context, channelID, moderatorID string) (Credential, error) {
	_, _ = channelID, moderatorID
	return c.BotCredential(ctx)
}

// StreamerCredential is getTwitchStreamerHeaderById: the account must exist
// and have has_permissions; rejected forces a token other than that one.
func (c *Client) StreamerCredential(ctx context.Context, channelID string, rejected Secret) (Credential, error) {
	base := core.Fields{"function": "getTwitchStreamerHeaderById", "streamerId": channelID}
	add := func(extra core.Fields) core.Fields {
		for k, v := range base {
			extra[k] = v
		}
		return extra
	}
	account, err := c.Account(ctx, channelID)
	if err != nil || account == nil {
		c.record(ctx, levelDebug, toCache, "", add(core.Fields{"error": "Streamer not found"}))
		return Credential{}, &AuthError{Role: RoleStreamer, UserID: channelID, Message: fmt.Sprintf(msgStreamerNotFound, channelID), Err: err}
	}
	if !account.HasPermissions {
		c.record(ctx, levelDebug, toCache, "", add(core.Fields{"error": "No permissions", "has_permissions": account.HasPermissions}))
		return Credential{}, &AuthError{Role: RoleStreamer, UserID: channelID, Message: msgStreamerNoPerms}
	}
	token, err := c.AccessToken(ctx, channelID, rejected)
	if err != nil {
		c.record(ctx, levelDebug, toCache, "", add(core.Fields{"error": "Failed to get access token (refresh may have failed)"}))
		return Credential{}, &AuthError{Role: RoleStreamer, UserID: channelID, Message: msgStreamerNoToken, Err: err}
	}
	c.record(ctx, levelDebug, toCache, "", add(core.Fields{"success": true, "tokenLength": token.Len()}))
	return Credential{Role: RoleStreamer, UserID: channelID, ClientID: c.clientID(), Token: token}, nil
}
