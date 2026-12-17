package roles

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEnqueueNormalizesLoginAndSetsFourteenDayTTL(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 34, 56, 789_000_000, time.UTC)
	cache := newFakeCache()
	announcer := NewAnnouncer(rolesTestEnv(&fakeTwitch{}, &fakeLogger{}, &fakeClock{now: now}, nil), cache, nil)
	err := announcer.Enqueue(context.Background(), "chan-😀", RoleVIP, "  @@ÑANDÚ😀  ", "  user-42  ")
	if err != nil {
		t.Fatalf("Enqueue error: %v", err)
	}
	key := "twitch:temporary-roles:pending-announcements:chan-😀"
	ops := cache.operations()
	if len(ops) != 2 || ops[0].name != "rpush" || ops[0].key != key ||
		ops[1].name != "expire" || ops[1].key != key || ops[1].ttl != 14*24*time.Hour {
		t.Fatalf("ops = %+v", ops)
	}
	items := cache.lists[key]
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(items[0]), &payload); err != nil {
		t.Fatalf("payload invalid: %v", err)
	}
	if payload["role"] != "vip" || payload["username"] != "ñandú😀" ||
		payload["userID"] != "user-42" || payload["removedAt"] != "2026-12-17T12:34:56.789Z" {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestFlushGroupsDeduplicatesAndSendsSinglesInOrder(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cache := newFakeCache()
	key := PendingAnnouncementsKey("chan-1")
	cache.lists[key] = []string{
		`{"role":"vip","username":"  @ALICE ","userID":"1","removedAt":"2026-12-17T11:00:00.000Z"}`,
		`{"role":"vip","username":"alice","userID":"1","removedAt":"2026-12-17T11:01:00.000Z"}`,
		`{"role":"moderator","username":"","userID":" @Ñandú😀 ","removedAt":"2026-12-17T11:02:00.000Z"}`,
		`not-json`,
		`{"role":"other","username":"ignored"}`,
		`{"role":"vip","username":"","userID":""}`,
		`{"role":"moderator","username":"Bob","userID":"2","removedAt":"2026-12-17T11:03:00.000Z"}`,
		`{"role":"moderator","username":"@bob","userID":"2","removedAt":"2026-12-17T11:04:00.000Z"}`,
	}
	twitch := &fakeTwitch{resp: helixResponse(200, `{"data":[{"is_sent":true,"message_id":"m"}]}`)}
	announcer := NewAnnouncer(rolesTestEnv(twitch, &fakeLogger{}, &fakeClock{now: now}, nil), cache, nil)
	result, err := announcer.Flush(context.Background(), "chan-1")
	if err != nil {
		t.Fatalf("Flush error: %v", err)
	}
	if result.Sent != 3 {
		t.Fatalf("sent = %d, want 3", result.Sent)
	}
	messages := make([]string, 0, 3)
	for _, call := range twitch.recorded() {
		messages = append(messages, call.body.(chatMessageBody).Message)
	}
	want := []string{
		"@alice has been removed from VIP",
		"@ñandú😀 has been removed from moderator",
		"@bob has been removed from moderator",
	}
	if strings.Join(messages, "|") != strings.Join(want, "|") {
		t.Fatalf("messages = %v, want %v", messages, want)
	}
	if _, exists := cache.lists[key]; exists {
		t.Fatalf("pending list was not deleted")
	}
}

func TestFlushCompressesMoreThanFiveUsers(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cache := newFakeCache()
	key := PendingAnnouncementsKey("chan-1")
	for _, login := range []string{"a", "b", "c", "d", "e", "f"} {
		cache.lists[key] = append(cache.lists[key], `{"role":"vip","username":"`+login+`","userID":"1"}`)
	}
	twitch := &fakeTwitch{resp: helixResponse(200, `{"data":[{"is_sent":true,"message_id":"m"}]}`)}
	announcer := NewAnnouncer(rolesTestEnv(twitch, &fakeLogger{}, &fakeClock{now: now}, nil), cache, nil)
	result, err := announcer.Flush(context.Background(), "chan-1")
	if err != nil {
		t.Fatalf("Flush error: %v", err)
	}
	if result.Sent != 6 {
		t.Fatalf("sent = %d, want 6", result.Sent)
	}
	calls := twitch.recorded()
	if len(calls) != 1 || calls[0].body.(chatMessageBody).Message != "6 users were removed from VIP" {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestFlushKeepsPendingListWhenChatFails(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cache := newFakeCache()
	key := PendingAnnouncementsKey("chan-1")
	cache.lists[key] = []string{
		`{"role":"vip","username":"alice","userID":"1"}`,
		`{"role":"vip","username":"bob","userID":"2"}`,
		`{"role":"moderator","username":"carol","userID":"3"}`,
	}
	twitch := &fakeTwitch{resp: helixResponse(400, `{"error":"msg_rejected","message":"held/rejected 😀","status":400}`)}
	announcer := NewAnnouncer(rolesTestEnv(twitch, &fakeLogger{}, &fakeClock{now: now}, nil), cache, nil)
	_, err := announcer.Flush(context.Background(), "chan-1")
	if err == nil || err.Error() != "held/rejected 😀" {
		t.Fatalf("error = %v", err)
	}
	if len(twitch.recorded()) != 1 {
		t.Fatalf("flush should stop after first failed send, got %d calls", len(twitch.recorded()))
	}
	if _, exists := cache.lists[key]; !exists {
		t.Fatalf("pending list must stay for retry")
	}
	for _, op := range cache.operations() {
		if op.name == "del" {
			t.Fatalf("list was deleted after failed flush")
		}
	}
}

func TestFlushFallsBackToDefaultErrorMessage(t *testing.T) {
	cache := newFakeCache()
	key := PendingAnnouncementsKey("chan-1")
	cache.lists[key] = []string{`{"role":"vip","username":"alice","userID":"1"}`}
	twitch := &fakeTwitch{resp: helixResponse(500, `{}`)}
	announcer := NewAnnouncer(rolesTestEnv(twitch, &fakeLogger{}, &fakeClock{now: time.Unix(0, 0).UTC()}, nil), cache, nil)
	_, err := announcer.Flush(context.Background(), "chan-1")
	if err == nil || err.Error() != "Failed sending role removal message" {
		t.Fatalf("error = %v", err)
	}
}

func TestFlushEmptyAndCacheErrors(t *testing.T) {
	cache := newFakeCache()
	twitch := &fakeTwitch{}
	announcer := NewAnnouncer(rolesTestEnv(twitch, &fakeLogger{}, &fakeClock{now: time.Unix(0, 0).UTC()}, nil), cache, nil)
	result, err := announcer.Flush(context.Background(), "chan-empty")
	if err != nil || result.Sent != 0 || len(twitch.recorded()) != 0 {
		t.Fatalf("result=%+v err=%v calls=%d", result, err, len(twitch.recorded()))
	}
	cache.lrangeErr = errors.New("cache down 😀")
	_, err = announcer.Flush(context.Background(), "chan-empty")
	if err == nil || err.Error() != "cache down 😀" {
		t.Fatalf("error = %v", err)
	}
}

func TestBuildMessages(t *testing.T) {
	if got := BuildSingleRemovalMessage(RoleVIP, " @ÑANDÚ😀 "); got != "@ñandú😀 has been removed from VIP" {
		t.Fatalf("vip message = %q", got)
	}
	if got := BuildSingleRemovalMessage(RoleModerator, ""); got != "User has been removed from moderator" {
		t.Fatalf("empty moderator message = %q", got)
	}
	if got := BuildCompressedRemovalMessage(RoleModerator, 7); got != "7 users were removed from moderator" {
		t.Fatalf("compressed = %q", got)
	}
}
