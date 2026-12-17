package domain

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type fakeFollowDefenseDeps struct {
	streamer      bool
	streamerErr   error
	streamerCalls int
	follows       []FollowDefenseFollowPayload
	followErr     error
	markers       []FollowDefenseRaidMarker
	markerErr     error
}

func (f *fakeFollowDefenseDeps) GetStreamer(_ context.Context, _ string) (bool, error) {
	f.streamerCalls++
	return f.streamer, f.streamerErr
}

func (f *fakeFollowDefenseDeps) ProcessFollow(_ context.Context, follow FollowDefenseFollowPayload) error {
	f.follows = append(f.follows, follow)
	return f.followErr
}

func (f *fakeFollowDefenseDeps) SetRaidMarker(_ context.Context, marker FollowDefenseRaidMarker) error {
	f.markers = append(f.markers, marker)
	return f.markerErr
}

func followDefenseTestEnvelope(eventType string) Envelope {
	occurredAt := time.Date(2026, 9, 5, 10, 0, 0, 123000000, time.UTC)
	return Envelope{
		Source:        "twitch-eventsub",
		Topic:         TopicChannel,
		SchemaVersion: 1,
		Type:          eventType,
		ChannelID:     "channel-ñ",
		EventKey:      "twitch:receipt-ñ:" + eventType,
		OccurredAt:    occurredAt,
		JournaledAt:   occurredAt.Add(time.Second),
		ExpiresAt:     occurredAt.Add(72 * time.Hour),
		Metadata:      bson.M{"durableDefenseHandled": true},
		Payload: bson.M{"event": bson.M{
			"user_id":                     "follower-ñ",
			"user_login":                  "viewer-ñ",
			"user_name":                   "Ñandú 😀",
			"broadcaster_user_login":      "canal-ñ",
			"broadcaster_user_name":       "Canal Ñandú 😀",
			"from_broadcaster_user_id":    "raider-😀",
			"from_broadcaster_user_login": "raider-ñ",
			"from_broadcaster_user_name":  "Saqueador Ñandú 😀",
			"to_broadcaster_user_login":   "canal-ñ",
			"to_broadcaster_user_name":    "Canal Ñandú 😀",
			"viewers":                     20,
		}},
	}
}

func TestFollowDefenseHandlerMapsFollowFromJournalIdentityAndTimes(t *testing.T) {
	deps := &fakeFollowDefenseDeps{streamer: true}
	handler := NewFollowDefenseHandler(deps)
	event := followDefenseTestEnvelope("channel.follow.received")
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	want := FollowDefenseFollowPayload{
		EventID:       event.EventKey,
		ChannelID:     "channel-ñ",
		ChannelLogin:  "canal-ñ",
		ChannelName:   "Canal Ñandú 😀",
		FollowerID:    "follower-ñ",
		FollowerLogin: "viewer-ñ",
		FollowerName:  "Ñandú 😀",
		FollowedAt:    "2026-09-05T10:00:00.123Z",
		ReceivedAt:    event.JournaledAt.UnixMilli(),
	}
	if len(deps.follows) != 1 || deps.follows[0] != want {
		t.Fatalf("follow = %+v, want %+v", deps.follows, want)
	}
	if len(deps.markers) != 0 {
		t.Fatalf("markers = %+v, want none", deps.markers)
	}
	if !utf8.ValidString(deps.follows[0].FollowerName) || !utf8.ValidString(deps.follows[0].ChannelName) {
		t.Fatal("multibyte fields became invalid UTF-8")
	}

	// Retrying the same journal event passes the same stable identity/time.
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("retry Handle error: %v", err)
	}
	if len(deps.follows) != 2 || deps.follows[1] != deps.follows[0] {
		t.Fatalf("retry follow = %+v", deps.follows)
	}
}

func TestFollowDefenseHandlerMapsRaidMarkerFromOccurrence(t *testing.T) {
	deps := &fakeFollowDefenseDeps{streamer: true}
	handler := NewFollowDefenseHandler(deps)
	event := followDefenseTestEnvelope("channel.raid.received")
	if err := handler.Handle(context.Background(), event); err != nil {
		t.Fatalf("Handle error: %v", err)
	}
	occurred := event.OccurredAt.UnixMilli()
	want := FollowDefenseRaidMarker{
		EventID:            event.EventKey,
		ChannelID:          "channel-ñ",
		ChannelLogin:       "canal-ñ",
		ChannelName:        "Canal Ñandú 😀",
		RaiderChannelID:    "raider-😀",
		RaiderChannelLogin: "raider-ñ",
		RaiderChannelName:  "Saqueador Ñandú 😀",
		RaidViewers:        20,
		CreatedAt:          occurred,
		ExpiresAt:          occurred + 300_000,
	}
	if len(deps.markers) != 1 || deps.markers[0] != want {
		t.Fatalf("marker = %+v, want %+v", deps.markers, want)
	}

	// Numeric strings and booleans follow Number(raw.viewers || 0); invalid
	// values map to zero on the shared integer marker field.
	for _, tc := range []struct {
		value any
		want  int64
	}{
		{"20", 20}, {"0x10", 16}, {true, 1}, {"", 0}, {false, 0}, {"not-a-number", 0}, {nil, 0},
	} {
		payload := bson.M{"event": bson.M{"from_broadcaster_user_id": "raider", "viewers": tc.value}}
		check := event
		check.Payload = payload
		before := len(deps.markers)
		if err := handler.Handle(context.Background(), check); err != nil {
			t.Fatalf("viewers %#v error: %v", tc.value, err)
		}
		if got := deps.markers[before].RaidViewers; got != tc.want {
			t.Fatalf("viewers %#v = %d, want %d", tc.value, got, tc.want)
		}
	}
}

func TestFollowDefenseHandlerGuardsWithoutDeps(t *testing.T) {
	deps := &fakeFollowDefenseDeps{streamer: true}
	handler := NewFollowDefenseHandler(deps)
	cases := []struct {
		name   string
		mutate func(*Envelope)
	}{
		{"missing metadata", func(e *Envelope) { e.Metadata = nil }},
		{"string marker", func(e *Envelope) { e.Metadata = bson.M{"durableDefenseHandled": "true"} }},
		{"false marker", func(e *Envelope) { e.Metadata = bson.M{"durableDefenseHandled": false} }},
		{"test source", func(e *Envelope) { e.Source = "twitch-eventsub-test" }},
		{"foreign source", func(e *Envelope) { e.Source = "kick" }},
		{"bits type", func(e *Envelope) { e.Type = "channel.bits.received" }},
		{"domain topic", func(e *Envelope) { e.Topic = TopicDomain }},
		{"newer schema", func(e *Envelope) { e.SchemaVersion = 2 }},
	}
	for _, tc := range cases {
		event := followDefenseTestEnvelope("channel.follow.received")
		tc.mutate(&event)
		if err := handler.Handle(context.Background(), event); err != nil {
			t.Fatalf("%s error: %v", tc.name, err)
		}
	}
	if deps.streamerCalls != 0 || len(deps.follows) != 0 || len(deps.markers) != 0 {
		t.Fatalf("guarded event loaded deps: %+v", deps)
	}
}

func TestFollowDefenseHandlerMissingStreamerSkipsEffects(t *testing.T) {
	deps := &fakeFollowDefenseDeps{streamer: false}
	handler := NewFollowDefenseHandler(deps)
	for _, eventType := range []string{"channel.follow.received", "channel.raid.received"} {
		if err := handler.Handle(context.Background(), followDefenseTestEnvelope(eventType)); err != nil {
			t.Fatalf("%s error: %v", eventType, err)
		}
	}
	if deps.streamerCalls != 2 || len(deps.follows) != 0 || len(deps.markers) != 0 {
		t.Fatalf("missing streamer effects: %+v", deps)
	}
}

func TestFollowDefenseHandlerPropagatesRequiredDependencyErrors(t *testing.T) {
	streamerErr := errors.New("users database unavailable")
	deps := &fakeFollowDefenseDeps{streamer: true, streamerErr: streamerErr}
	if err := NewFollowDefenseHandler(deps).Handle(context.Background(), followDefenseTestEnvelope("channel.follow.received")); !errors.Is(err, streamerErr) {
		t.Fatalf("streamer err = %v", err)
	}
	if len(deps.follows) != 0 || len(deps.markers) != 0 {
		t.Fatalf("streamer error still applied effects: %+v", deps)
	}

	followErr := errors.New("follow defense process failed")
	deps = &fakeFollowDefenseDeps{streamer: true, followErr: followErr}
	if err := NewFollowDefenseHandler(deps).Handle(context.Background(), followDefenseTestEnvelope("channel.follow.received")); !errors.Is(err, followErr) {
		t.Fatalf("follow err = %v", err)
	}

	markerErr := errors.New("raid marker write failed")
	deps = &fakeFollowDefenseDeps{streamer: true, markerErr: markerErr}
	if err := NewFollowDefenseHandler(deps).Handle(context.Background(), followDefenseTestEnvelope("channel.raid.received")); !errors.Is(err, markerErr) {
		t.Fatalf("marker err = %v", err)
	}
}

func TestFollowDefenseHandlerRejectsInvalidIdentities(t *testing.T) {
	invalidIdentity := []func(*Envelope){
		func(e *Envelope) { e.ChannelID = "" },
		func(e *Envelope) { e.EventKey = "" },
		func(e *Envelope) { e.OccurredAt = time.Time{} },
	}
	for i, mutate := range invalidIdentity {
		deps := &fakeFollowDefenseDeps{streamer: true}
		event := followDefenseTestEnvelope("channel.follow.received")
		mutate(&event)
		err := NewFollowDefenseHandler(deps).Handle(context.Background(), event)
		if err == nil || !strings.Contains(err.Error(), "Follow defense requires channel, event identity and occurrence time") {
			t.Fatalf("case %d err = %v", i, err)
		}
		if deps.streamerCalls != 0 {
			t.Fatalf("case %d loaded streamer", i)
		}
	}

	for _, eventType := range []string{"channel.follow.received", "channel.raid.received"} {
		deps := &fakeFollowDefenseDeps{streamer: true}
		event := followDefenseTestEnvelope(eventType)
		event.Payload = bson.M{"event": bson.M{}}
		err := NewFollowDefenseHandler(deps).Handle(context.Background(), event)
		if err == nil || !strings.Contains(err.Error(), "Follow defense requires a follower or raider identity") {
			t.Fatalf("%s missing subject err = %v", eventType, err)
		}
		if deps.streamerCalls != 0 {
			t.Fatalf("%s loaded streamer before subject validation", eventType)
		}
	}

	deps := &fakeFollowDefenseDeps{streamer: true}
	event := followDefenseTestEnvelope("channel.follow.received")
	event.Payload = nil
	if err := NewFollowDefenseHandler(deps).Handle(context.Background(), event); err == nil || !strings.Contains(err.Error(), "requires a follower or raider identity") {
		t.Fatalf("nil payload err = %v", err)
	}
}

func TestFollowDefenseHandlerRejectsUnconfiguredDependencies(t *testing.T) {
	event := followDefenseTestEnvelope("channel.follow.received")
	if err := NewFollowDefenseHandler(nil).Handle(context.Background(), event); err == nil || !strings.Contains(err.Error(), "dependencies are not configured") {
		t.Fatalf("nil deps err = %v", err)
	}
	var handler *followDefenseHandler
	if err := handler.Handle(context.Background(), event); err == nil || !strings.Contains(err.Error(), "dependencies are not configured") {
		t.Fatalf("nil handler err = %v", err)
	}
}
