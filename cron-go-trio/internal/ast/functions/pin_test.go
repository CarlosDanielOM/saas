package functions

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/twitch"
)

type pinFakeBackend struct {
	logs []string

	sendRes   twitch.ChatResult
	listRes   pinListResult
	pinRes    pinMutationResult
	updateRes pinMutationResult
	unpinRes  pinMutationResult

	sentMessages []struct{ channel, message string }
	pinCalls     []struct {
		channel, messageID string
		duration           *int
	}
	updateCalls []struct {
		channel, messageID string
		duration           *int
	}
	unpinCalls []struct{ channel, messageID string }
}

func newPinFakeBackend() *pinFakeBackend {
	return &pinFakeBackend{
		sendRes:   twitch.ChatResult{Status: 200, MessageID: "msg-123", Outcome: twitch.ChatSent},
		listRes:   pinListResult{Status: 200, Data: []pinChatMessage{{MessageID: "pinned-999"}}},
		pinRes:    pinMutationResult{Status: 204, Message: "Chat message pinned"},
		updateRes: pinMutationResult{Status: 204, Message: "Pinned chat message updated"},
		unpinRes:  pinMutationResult{Status: 204, Message: "Chat message unpinned"},
	}
}

func (f *pinFakeBackend) LogError(msg string, _ core.Fields) {
	f.logs = append(f.logs, msg)
}

func (f *pinFakeBackend) SendChatMessage(_ context.Context, channelID, message string) twitch.ChatResult {
	f.sentMessages = append(f.sentMessages, struct{ channel, message string }{channelID, message})
	return f.sendRes
}

func (f *pinFakeBackend) GetPinnedChatMessage(_ context.Context, _ string) pinListResult {
	return f.listRes
}

func (f *pinFakeBackend) PinChatMessage(_ context.Context, channelID, messageID string, duration *int) pinMutationResult {
	var durCopy *int
	if duration != nil {
		v := *duration
		durCopy = &v
	}
	f.pinCalls = append(f.pinCalls, struct {
		channel, messageID string
		duration           *int
	}{channelID, messageID, durCopy})
	return f.pinRes
}

func (f *pinFakeBackend) UpdatePinnedChatMessage(_ context.Context, channelID, messageID string, duration *int) pinMutationResult {
	var durCopy *int
	if duration != nil {
		v := *duration
		durCopy = &v
	}
	f.updateCalls = append(f.updateCalls, struct {
		channel, messageID string
		duration           *int
	}{channelID, messageID, durCopy})
	return f.updateRes
}

func (f *pinFakeBackend) UnpinChatMessage(_ context.Context, channelID, messageID string) pinMutationResult {
	f.unpinCalls = append(f.unpinCalls, struct{ channel, messageID string }{channelID, messageID})
	return f.unpinRes
}

func pinTestEngine(t *testing.T, fb *pinFakeBackend) *ast.Engine {
	t.Helper()
	reg := ast.NewRegistry()
	if err := registerPinWithBackend(reg, fb); err != nil {
		t.Fatalf("registerPinWithBackend: %v", err)
	}
	eng, err := ast.NewEngine(&core.Env{}, ast.Options{Functions: reg})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return eng
}

func TestPinRegistrationMetadataAndPermissions(t *testing.T) {
	reg := ast.NewRegistry()
	if err := registerPin(reg, Deps{}); err != nil {
		t.Fatalf("registerPin must be side-effect-free: %v", err)
	}

	expected := []struct {
		name        string
		aliasOf     string
		destructive bool
	}{
		{"pin", "pin.create", false},
		{"pin.create", "", false},
		{"pin.update", "", false},
		{"pin.del", "", true},
		{"pin.delete", "pin.del", true},
	}

	all := reg.All()
	if len(all) != len(expected) {
		t.Fatalf("registered count = %d, want %d", len(all), len(expected))
	}
	for i, want := range expected {
		got := all[i]
		if got.Name != want.name {
			t.Fatalf("entry[%d] = %q, want %q", i, got.Name, want.name)
		}
		if got.Metadata == nil || got.Metadata.Category != "pin" || got.Metadata.MinUserLevel != 7 ||
			got.Metadata.AliasOf != want.aliasOf || got.Metadata.Destructive != want.destructive {
			t.Fatalf("unexpected metadata for %s: %+v", want.name, got.Metadata)
		}
	}

	fb := newPinFakeBackend()
	eng := pinTestEngine(t, fb)
	ec := ast.NewExecutionContext()
	ec.BroadcasterID = "100"
	ec.UserLevel = 1
	for _, src := range []string{`$(pin hello)`, `$(pin.create 60 hi)`, `$(pin.update 60)`, `$(pin.del)`, `$(pin.delete)`} {
		if got := moderationEval(t, eng, src, ec); !strings.Contains(got, "permission denied") {
			t.Errorf("%s viewer got %q, want permission denied", src, got)
		}
	}
	if len(fb.sentMessages) != 0 || len(fb.pinCalls) != 0 || len(fb.updateCalls) != 0 || len(fb.unpinCalls) != 0 {
		t.Fatalf("viewer triggered pin side effects")
	}
}

func TestPinCreateDurationBoundariesMultibyteAndFailures(t *testing.T) {
	fb := newPinFakeBackend()
	eng := pinTestEngine(t, fb)

	makeCtx := func(arg string) *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "100"
		ec.UserID = "999"
		ec.UserLevel = 7
		ec.Argument = arg
		return ec
	}

	// Usage when empty or duration without message
	for _, src := range []string{`$(pin)`, `$(pin.create)`, `$(pin.create 300)`} {
		if got := moderationEval(t, eng, src, makeCtx("")); got != "Usage: $(pin.create [duration] message) or $(pin [duration] message)" {
			t.Fatalf("%s = %q", src, got)
		}
	}

	// Boundary durations: 30 and 1800 are parsed as durations; 29 and 1801 stay part of the message.
	if got := moderationEval(t, eng, `$(pin 30 "🎉 ¡Sorteo 日本語!")`, makeCtx("")); got != "" {
		t.Fatalf("pin 30 multibyte = %q", got)
	}
	if got := moderationEval(t, eng, `$(pin.create 1800 "Rules café")`, makeCtx("")); got != "" {
		t.Fatalf("pin.create 1800 = %q", got)
	}
	if got := moderationEval(t, eng, `$(pin.create 29 seconds left)`, makeCtx("")); got != "" {
		t.Fatalf("pin.create 29 = %q", got)
	}
	if got := moderationEval(t, eng, `$(pin.create 1801 seconds left)`, makeCtx("")); got != "" {
		t.Fatalf("pin.create 1801 = %q", got)
	}
	if got := moderationEval(t, eng, `$(pin)`, makeCtx("600 Fallback arg 🎵")); got != "" {
		t.Fatalf("pin fallback arg = %q", got)
	}

	if len(fb.sentMessages) != 5 || len(fb.pinCalls) != 5 {
		t.Fatalf("expected 5 send+pin calls, got %d / %d", len(fb.sentMessages), len(fb.pinCalls))
	}
	if fb.sentMessages[0].message != "🎉 ¡Sorteo 日本語!" || fb.pinCalls[0].duration == nil || *fb.pinCalls[0].duration != 30 {
		t.Fatalf("call 0 mismatch: msg=%q dur=%v", fb.sentMessages[0].message, fb.pinCalls[0].duration)
	}
	if fb.sentMessages[1].message != "Rules café" || fb.pinCalls[1].duration == nil || *fb.pinCalls[1].duration != 1800 {
		t.Fatalf("call 1 mismatch: msg=%q dur=%v", fb.sentMessages[1].message, fb.pinCalls[1].duration)
	}
	if fb.sentMessages[2].message != "29 seconds left" || fb.pinCalls[2].duration != nil {
		t.Fatalf("call 2 mismatch: msg=%q dur=%v", fb.sentMessages[2].message, fb.pinCalls[2].duration)
	}
	if fb.sentMessages[3].message != "1801 seconds left" || fb.pinCalls[3].duration != nil {
		t.Fatalf("call 3 mismatch: msg=%q dur=%v", fb.sentMessages[3].message, fb.pinCalls[3].duration)
	}
	if fb.sentMessages[4].message != "Fallback arg 🎵" || fb.pinCalls[4].duration == nil || *fb.pinCalls[4].duration != 600 {
		t.Fatalf("call 4 mismatch: msg=%q dur=%v", fb.sentMessages[4].message, fb.pinCalls[4].duration)
	}

	// Failure paths: send failure, missing message_id, pin failure
	fb.sendRes = twitch.ChatResult{Error: true, Message: "Held by AutoMod"}
	if got := moderationEval(t, eng, `$(pin hello)`, makeCtx("")); got != "pin.create: Failed to send message - Held by AutoMod" {
		t.Fatalf("send error = %q", got)
	}
	fb.sendRes = twitch.ChatResult{Status: 200, MessageID: ""}
	if got := moderationEval(t, eng, `$(pin hello)`, makeCtx("")); got != "pin.create: Failed to get message ID from sent message" {
		t.Fatalf("missing message_id = %q", got)
	}
	fb.sendRes = twitch.ChatResult{Status: 200, MessageID: "msg-456"}
	fb.pinRes = pinMutationResult{Error: true, Status: 403, Message: "Missing scope"}
	if got := moderationEval(t, eng, `$(pin hello)`, makeCtx("")); got != "pin.create: Failed to pin message - Missing scope" {
		t.Fatalf("pin error = %q", got)
	}
}

func TestPinUpdateDeleteAndHelixHelpers(t *testing.T) {
	fb := newPinFakeBackend()
	eng := pinTestEngine(t, fb)

	makeCtx := func(arg string) *ast.ExecutionContext {
		ec := ast.NewExecutionContext()
		ec.BroadcasterID = "100"
		ec.UserLevel = 7
		ec.Argument = arg
		return ec
	}

	// pin.update validation
	if got := moderationEval(t, eng, `$(pin.update)`, makeCtx("")); got != "Usage: $(pin.update duration)" {
		t.Fatalf("empty update = %q", got)
	}
	for _, bad := range []string{"29", "1801", "abc"} {
		if got := moderationEval(t, eng, `$(pin.update `+bad+`)`, makeCtx("")); got != "pin.update: Duration must be between 30 and 1800 seconds" {
			t.Errorf("bad update %s = %q", bad, got)
		}
	}

	// No pinned message
	fb.listRes = pinListResult{Status: 200, Data: nil}
	if got := moderationEval(t, eng, `$(pin.update 600)`, makeCtx("")); got != "pin.update: No message is currently pinned" {
		t.Fatalf("no pin update = %q", got)
	}
	if got := moderationEval(t, eng, `$(pin.del)`, makeCtx("")); got != "pin.del: No message is currently pinned" {
		t.Fatalf("no pin del = %q", got)
	}

	// Happy path update & delete (including alias pin.delete)
	fb.listRes = pinListResult{Status: 200, Data: []pinChatMessage{{MessageID: "pinned-42"}}}
	if got := moderationEval(t, eng, `$(pin.update 600)`, makeCtx("")); got != "" {
		t.Fatalf("update = %q", got)
	}
	if got := moderationEval(t, eng, `$(pin.delete)`, makeCtx("")); got != "" {
		t.Fatalf("pin.delete = %q", got)
	}
	if len(fb.updateCalls) != 1 || fb.updateCalls[0].messageID != "pinned-42" || *fb.updateCalls[0].duration != 600 {
		t.Fatalf("unexpected update call: %+v", fb.updateCalls)
	}
	if len(fb.unpinCalls) != 1 || fb.unpinCalls[0].messageID != "pinned-42" {
		t.Fatalf("unexpected unpin call: %+v", fb.unpinCalls)
	}

	// Provider errors on update & unpin
	fb.updateRes = pinMutationResult{Error: true, Status: 500, Message: "Internal error"}
	if got := moderationEval(t, eng, `$(pin.update 600)`, makeCtx("")); got != "pin.update: Failed to update pinned message - Internal error" {
		t.Fatalf("update err = %q", got)
	}
	fb.unpinRes = pinMutationResult{Error: true, Status: 404, Message: "Not found"}
	if got := moderationEval(t, eng, `$(pin.del)`, makeCtx("")); got != "pin.del: Failed to unpin message - Not found" {
		t.Fatalf("unpin err = %q", got)
	}

	// Verify live Helix helpers (params, validation, empty/malformed response parsing)
	dur := 120
	q := pinBuildParams("100", twitch.BotAccountID, "m1", &dur)
	if q.Get("broadcaster_id") != "100" || q.Get("moderator_id") != twitch.BotAccountID || q.Get("message_id") != "m1" || q.Get("duration_seconds") != "120" {
		t.Fatalf("unexpected pinBuildParams: %v", q)
	}
	badDur := 10
	if inv := pinValidateDuration(&badDur); inv == nil || inv.Status != http.StatusBadRequest {
		t.Fatalf("expected validation error for badDur")
	}
	if inv := pinValidateMessageID("   "); inv == nil || inv.Status != http.StatusBadRequest {
		t.Fatalf("expected validation error for empty messageID")
	}
	if p := pinReadPayload(&twitch.Response{Status: 502}); p.Error != "empty_response" {
		t.Fatalf("expected empty_response, got %+v", p)
	}
	if p := pinReadPayload(&twitch.Response{Status: 502, Body: []byte("{invalid")}); p.Error != "parse_error" {
		t.Fatalf("expected parse_error, got %+v", p)
	}
}
