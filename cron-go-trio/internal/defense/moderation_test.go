package defense

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
)

type fakeModerator struct {
	t                       *testing.T
	calls                   int
	authErr, errorAfterSend error
}

func (m *fakeModerator) BotCredential(context.Context) (twitch.Credential, error) {
	return twitch.Credential{Role: twitch.RoleBot, UserID: twitch.BotAccountID}, m.authErr
}
func (m *fakeModerator) Helix(ctx context.Context, cred twitch.Credential, req twitch.Request) (*twitch.Response, error) {
	m.calls++
	if until, ok := ctx.Deadline(); !ok || time.Until(until) > 10*time.Second {
		m.t.Error("ban request lacks a ten-second deadline")
	}
	if cred.Role != twitch.RoleBot || req.Query.Get("moderator_id") != cred.UserID || req.Query.Get("broadcaster_id") != "owner" ||
		req.Path != "moderation/bans" || req.Method != http.MethodPost || doc.String(req.JSON, "data.user_id") != "viewer" ||
		doc.String(req.JSON, "data.reason") != "⚠️ Acción" || doc.Get(req.JSON, "data.duration") != nil {
		m.t.Error("wrong moderation request")
	}
	if m.errorAfterSend != nil {
		return nil, m.errorAfterSend
	}
	return &twitch.Response{Status: 429, Header: http.Header{"Ratelimit-Remaining": {"501"}, "Retry-After": {"55"}}, Body: []byte(`{"error":"Limited","message":"Límite"}`)}, nil
}

func TestModerationPreflightAndAmbiguousFailure(t *testing.T) {
	s := service{env: &core.Env{Clock: core.RealClock{}}}
	mock := &fakeModerator{t: t, authErr: &twitch.AuthError{Message: "No authorization"}}
	a := M{"channelID": "owner", "followerID": "viewer", "reason": "⚠️ Acción"}
	if r := s.ban(t.Context(), a, mock); !r.failed || r.status != 403 || mock.calls != 0 {
		t.Fatal(r, mock.calls)
	}
	mock.authErr = nil
	mock.errorAfterSend = errors.New("connection dropped after upload")
	if r := s.ban(t.Context(), a, mock); !r.failed || r.status != 0 || mock.calls != 1 {
		t.Fatal(r, mock.calls)
	}
	mock.errorAfterSend = nil
	r := s.ban(t.Context(), a, mock)
	if !r.failed || r.status != 429 || r.message != "Límite" || mock.calls != 2 {
		t.Fatal(r, mock.calls)
	}
	if o := classify(r, 3, 1000); o.channelPause != 57000 || o.globalPause != 0 || o.failures != 3 {
		t.Fatal(o)
	}
}
