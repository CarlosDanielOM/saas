package functions

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/twitch"
)

type chatTestSender struct {
	calls         int
	channel, text string
	delivery      ast.ChatDelivery
	result        ast.SendResult
	err           error
}

func (s *chatTestSender) Send(_ context.Context, channel, text string, delivery ast.ChatDelivery) (ast.SendResult, error) {
	s.calls++
	s.channel, s.text, s.delivery = channel, text, delivery
	return s.result, s.err
}

func TestChatPlainSendAndRoleBoundary(t *testing.T) {
	sender := &chatTestSender{}
	r := ast.NewRegistry()
	if err := registerChat(r, Deps{Chat: sender}); err != nil {
		t.Fatal(err)
	}
	if err := registerTrigger(r, Deps{}); err != nil {
		t.Fatal(err)
	}
	engine, err := ast.NewEngine(nil, ast.Options{Functions: r})
	if err != nil {
		t.Fatal(err)
	}
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "channel"
	ec.UserID = "caller"
	ec.EventData = map[string]any{"badges": []any{map[string]any{"set_id": "moderator"}}}
	for _, name := range []string{"announce", "announcement", "chat.announcement", "shoutout", "trigger.send"} {
		result, err := engine.Render(t.Context(), "$("+name+" alice)", ec)
		if err != nil || result.Text != ast.PermissionDeniedMessage(name, 7, 1) {
			t.Fatalf("%s: %q, %v", name, result.Text, err)
		}
		entry, _ := r.Lookup(name)
		if (name == "announcement" || name == "chat.announcement") && entry.Metadata.AliasOf != "announce" {
			t.Fatalf("bad alias %s", name)
		}
	}
	// Authored commands bypass the per-function gate, as do moderator calls.
	for _, authored := range []bool{false, true} {
		ec.SkipFunctionPermissions = authored
		ec.UserLevel = 7
		if authored {
			ec.UserLevel = 1
		}
		result, err := engine.Render(t.Context(), "$(announce blue)", ec)
		if err != nil || result.Text != "Usage: $(announce [blue|green|orange|purple|primary] message)" {
			t.Fatal(result.Text, err)
		}
	}
	ec.SkipFunctionPermissions = false
	ec.UserLevel = 1
	result, err := engine.Render(t.Context(), "$(chat.send \"  ¡Hola 星!  \" ignored)", ec)
	if err != nil || result.Text != "" || sender.calls != 1 || sender.channel != "channel" || sender.text != "¡Hola 星!" || sender.delivery != (ast.ChatDelivery{}) {
		t.Fatal(result.Text, err, sender)
	}
	entry, _ := r.Lookup("chat.send")
	call := &ast.Call{Ctx: t.Context(), Exec: ec, Args: []any{"\ufeff  ", "ignored"}}
	if v, err := entry.Handler(call); err != nil || v != "" || sender.calls != 1 {
		t.Fatal(v, err, sender)
	}
	sender.result = ast.SendResult{Error: true, Message: "held"}
	call.Args = []any{"$(trigger.send unsafe)"}
	if v, err := entry.Handler(call); err != nil || v != "chat.send: held" || sender.calls != 2 || sender.text != "$(trigger.send unsafe)" {
		t.Fatal(v, err, sender)
	}
	sender.err = errors.New("private upstream error")
	if v, err := entry.Handler(call); err != nil || v != "chat.send: Error sending Twitch chat message" || sender.calls != 3 {
		t.Fatal(v, err, sender)
	}
}

type chatTestHelix struct {
	t                *testing.T
	status           int
	authErr, sendErr error
	requests         []twitch.Request
}

func (h *chatTestHelix) ModeratorCredential(ctx context.Context, channel, moderator string) (twitch.Credential, error) {
	if channel != "channel" || moderator != twitch.BotAccountID {
		h.t.Fatalf("invalid moderation identity %s %s", channel, moderator)
	}
	return h.BotCredential(ctx)
}
func (h *chatTestHelix) BotCredential(context.Context) (twitch.Credential, error) {
	return twitch.Credential{Role: twitch.RoleBot, UserID: twitch.BotAccountID}, h.authErr
}
func (h *chatTestHelix) Helix(_ context.Context, cred twitch.Credential, req twitch.Request) (*twitch.Response, error) {
	if cred.Role != twitch.RoleBot || cred.UserID != twitch.BotAccountID || req.Query.Get("moderator_id") != twitch.BotAccountID || req.Method != http.MethodPost {
		h.t.Fatal("wrong bot identity or HTTP method")
	}
	h.requests = append(h.requests, req)
	if h.sendErr != nil {
		return nil, h.sendErr
	}
	return &twitch.Response{Status: h.status}, nil
}

func TestChatAnnouncementFallbackAndShoutoutNoRetry(t *testing.T) {
	h := &chatTestHelix{t: t, status: 204}
	c := &ast.Call{Ctx: t.Context(), Exec: &ast.ExecutionContext{BroadcasterID: "channel", UserID: "viewer"}}
	msg := strings.Repeat("🎵", 500)
	c.Args = []any{"  PuRple\ufeff", msg}
	if got := chatAnnounce(c, h); got != "" || len(h.requests) != 1 {
		t.Fatal(got)
	}
	req := h.requests[0]
	body := req.JSON.(map[string]string)
	if req.Path != "chat/announcements" || req.Query.Get("broadcaster_id") != "channel" || body["message"] != msg || body["color"] != "purple" {
		t.Fatal(req)
	}
	c.Args = []any{msg + "星"}
	if got := chatAnnounce(c, h); got != "announce: message must be at most 500 characters" || len(h.requests) != 1 {
		t.Fatal(got)
	}
	c.Args = []any{"Red", "¡Hola  mundo!"}
	h.status = 401
	if got := chatAnnounce(c, h); got != "Red ¡Hola  mundo!" || len(h.requests) != 2 || h.requests[1].JSON.(map[string]string)["color"] != "primary" {
		t.Fatal(got)
	}
	h.sendErr = errors.New("response lost")
	c.Args = []any{"Green  hola"}
	if got := chatAnnounce(c, h); got != "hola" || len(h.requests) != 3 {
		t.Fatal(got)
	}
	chatShoutout(c, h, "target")
	if len(h.requests) != 4 {
		t.Fatal("retried shoutout")
	}
	req = h.requests[3]
	if req.Path != "chat/shoutouts" || req.Query.Get("from_broadcaster_id") != "channel" || req.Query.Get("to_broadcaster_id") != "target" || req.JSON != nil {
		t.Fatal(req)
	}
	h.authErr = errors.New("no credential")
	chatShoutout(c, h, "target")
	if got := chatAnnounce(c, h); got != "hola" || len(h.requests) != 4 {
		t.Fatal(got)
	}
}

func TestChatShoutoutSharesLookupAndIgnoresInvalidTargets(t *testing.T) {
	ec := ast.NewExecutionContext()
	c := &ast.Call{Ctx: t.Context(), Exec: ec, Args: []any{"  @ALiCe "}}
	_, err := ec.SharedRead(c.Ctx, "shoutout:user:alice", func(context.Context) (any, error) {
		return map[string]any{"id": "42", "login": "alice"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if target := twitchTarget(c, Deps{}); target["id"] != "42" {
		t.Fatal(target)
	}
	r := ast.NewRegistry()
	if err := registerChat(r, Deps{}); err != nil {
		t.Fatal(err)
	}
	entry, _ := r.Lookup("shoutout")
	for _, raw := range []string{"", "@", "@@alice", "not valid", "$(shoutout alice)", "🎵", strings.Repeat("a", 26)} {
		c.Args = []any{raw}
		if got, err := entry.Handler(c); got != "" || err != nil {
			t.Errorf("%q = %v, %v", raw, got, err)
		}
	}
}
