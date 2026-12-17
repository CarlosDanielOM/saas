package defenseevents

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/defense"
	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

type fakeMongo struct {
	calls []string
	err   error
}

func (f *fakeMongo) Database(_ context.Context, caller string) (*mongo.Database, error) {
	f.calls = append(f.calls, caller)
	if f.err != nil {
		return nil, f.err
	}
	return &mongo.Database{}, nil
}

type fakeCache struct {
	err error
}

func (f *fakeCache) Client(_ context.Context, _ string) (redis.UniversalClient, error) {
	return nil, f.err
}

var (
	_ defense.ActionQueue      = (*actionQueue)(nil)
	_ defense.BaselineProvider = (*baselineProvider)(nil)
)

func TestClientRejectsMissingEnvironmentAndProviders(t *testing.T) {
	ctx := context.Background()
	raidEvent := domain.RaidHistoryEvent{Source: "twitch-eventsub", Type: "channel.raid.received", ChannelID: "ch"}
	follow := domain.FollowDefenseFollowPayload{EventID: "e", ChannelID: "ch"}
	marker := domain.FollowDefenseRaidMarker{EventID: "e", ChannelID: "ch"}

	for _, client := range []*Client{nil, New(nil)} {
		if err := client.ApplyRaidHistoryEvent(ctx, raidEvent); err == nil {
			t.Fatal("ApplyRaidHistoryEvent nil environment error = nil")
		}
		if _, err := client.GetStreamer(ctx, "ch"); err == nil {
			t.Fatal("GetStreamer nil environment error = nil")
		}
		if err := client.ProcessFollow(ctx, follow); err == nil {
			t.Fatal("ProcessFollow nil environment error = nil")
		}
		if err := client.SetRaidMarker(ctx, marker); err == nil {
			t.Fatal("SetRaidMarker nil environment error = nil")
		}
	}

	env := &platform.Env{Vars: platform.MapVars{}}
	client := New(env)
	if err := client.ApplyRaidHistoryEvent(ctx, raidEvent); err == nil || !strings.Contains(err.Error(), "Mongo") {
		t.Fatalf("missing mongo err = %v", err)
	}
	if err := client.ProcessFollow(ctx, follow); err == nil || !strings.Contains(err.Error(), "Mongo") {
		t.Fatalf("ProcessFollow missing mongo err = %v", err)
	}
	if err := client.SetRaidMarker(ctx, marker); err == nil || !strings.Contains(err.Error(), "Mongo") {
		t.Fatalf("SetRaidMarker missing mongo err = %v", err)
	}
}

func TestClientPropagatesProviderErrors(t *testing.T) {
	ctx := context.Background()
	mongoErr := errors.New("mongo connection refused")
	mongoClient := &fakeMongo{err: mongoErr}
	env := &platform.Env{
		Vars:  platform.MapVars{},
		Mongo: mongoClient,
		Cache: &fakeCache{},
	}
	client := New(env)

	raidErr := client.ApplyRaidHistoryEvent(ctx, domain.RaidHistoryEvent{
		Source: "twitch-eventsub", Type: "channel.raid.received", ChannelID: "channel-ñ",
		EventKey: "key-ñ", ExpiresAt: time.Now().Add(time.Hour),
	})
	if !errors.Is(raidErr, mongoErr) {
		t.Fatalf("raid error = %v, want provider error", raidErr)
	}
	if _, err := client.GetStreamer(ctx, "channel-ñ"); !errors.Is(err, mongoErr) {
		t.Fatalf("streamer error = %v, want provider error", err)
	}
	if err := client.ProcessFollow(ctx, domain.FollowDefenseFollowPayload{EventID: "e", ChannelID: "channel-ñ"}); !errors.Is(err, mongoErr) {
		t.Fatalf("follow error = %v, want provider error", err)
	}
	if err := client.SetRaidMarker(ctx, domain.FollowDefenseRaidMarker{EventID: "e", ChannelID: "channel-ñ"}); !errors.Is(err, mongoErr) {
		t.Fatalf("marker mongo error = %v, want provider error", err)
	}
	wantCallers := []string{"raid-analytics", mongoCaller, mongoCaller, "raid-sessions"}
	if len(mongoClient.calls) < len(wantCallers) {
		t.Fatalf("mongo calls = %v, want at least %v", mongoClient.calls, wantCallers)
	}
	for i, want := range wantCallers {
		if mongoClient.calls[i] != want {
			t.Fatalf("mongo caller[%d] = %q, want %q (all: %v)", i, mongoClient.calls[i], want, mongoClient.calls)
		}
	}

	cacheErr := errors.New("valkey connection refused")
	cacheEnv := &platform.Env{
		Vars:  platform.MapVars{},
		Mongo: &fakeMongo{},
		Cache: &fakeCache{err: cacheErr},
	}
	err := New(cacheEnv).SetRaidMarker(ctx, domain.FollowDefenseRaidMarker{
		EventID: "e", ChannelID: "channel-ñ", CreatedAt: time.Now().UnixMilli(), ExpiresAt: time.Now().Add(time.Minute).UnixMilli(),
	})
	if !errors.Is(err, cacheErr) {
		t.Fatalf("marker cache error = %v, want provider error", err)
	}

	baseline := &baselineProvider{env: &platform.Env{}}
	if _, err := baseline.DefenseAttackThreshold(ctx, "channel-ñ"); err == nil {
		t.Fatal("baseline missing cache error = nil")
	}
}

func TestClientProcessFollowRejectsInvalidConfigBeforeDatabase(t *testing.T) {
	mongoClient := &fakeMongo{err: errors.New("should not be called")}
	env := &platform.Env{
		Vars:  platform.MapVars{"FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS": "not-a-number"},
		Mongo: mongoClient,
	}
	err := New(env).ProcessFollow(context.Background(), domain.FollowDefenseFollowPayload{EventID: "e", ChannelID: "ch"})
	if err == nil || !strings.Contains(err.Error(), "FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS") {
		t.Fatalf("config error = %v", err)
	}
	if len(mongoClient.calls) != 0 {
		t.Fatalf("database loaded despite config error: %v", mongoClient.calls)
	}
}

func TestFollowDefenseConfigDefaultsClampsAndInvalid(t *testing.T) {
	defaults, err := loadFollowDefenseConfig(&platform.Env{Vars: platform.MapVars{}})
	if err != nil {
		t.Fatalf("default config: %v", err)
	}
	if defaults.QueueBatchSize != 250 || defaults.FollowDataTTLSeconds != 86400 || defaults.RecentRetentionSeconds != 300 {
		t.Fatalf("defaults = %+v", defaults)
	}
	clamped, err := loadFollowDefenseConfig(&platform.Env{Vars: platform.MapVars{
		"FOLLOW_DEFENSE_QUEUE_BATCH_SIZE":         "1",
		"FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS":  "10",
		"FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS": "5",
	}})
	if err != nil {
		t.Fatalf("clamped config: %v", err)
	}
	if clamped.QueueBatchSize != 25 || clamped.FollowDataTTLSeconds != 3600 || clamped.RecentRetentionSeconds != 60 {
		t.Fatalf("clamped = %+v", clamped)
	}
	configured, err := loadFollowDefenseConfig(&platform.Env{Vars: platform.MapVars{
		"FOLLOW_DEFENSE_QUEUE_BATCH_SIZE":         "125",
		"FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS":  "7200",
		"FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS": "600",
	}})
	if err != nil {
		t.Fatalf("configured: %v", err)
	}
	if configured.QueueBatchSize != 125 || configured.FollowDataTTLSeconds != 7200 || configured.RecentRetentionSeconds != 600 {
		t.Fatalf("configured = %+v", configured)
	}
	if _, err := loadFollowDefenseConfig(nil); err == nil {
		t.Fatal("nil env config error = nil")
	}
	if _, err := loadFollowDefenseConfig(&platform.Env{Vars: platform.MapVars{
		"FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS": "12.5",
	}}); err == nil || !strings.Contains(err.Error(), "FOLLOW_DEFENSE_RECENT_RETENTION_SECONDS") {
		t.Fatalf("invalid recent retention err = %v", err)
	}
}

func TestConversionsPreserveFieldsAndMultibyteUTF8(t *testing.T) {
	occurred := time.Date(2026, 9, 5, 10, 0, 0, 123000000, time.UTC)
	journaled := occurred.Add(time.Second)
	expires := occurred.Add(72 * time.Hour)

	follow := followPayloadFromDomain(domain.FollowDefenseFollowPayload{
		EventID: "event-ñ-😀", ChannelID: "channel-ñ", ChannelLogin: "canal-ñ", ChannelName: "Canal Ñandú 😀",
		FollowerID: "follower-ñ", FollowerLogin: "viewer-ñ", FollowerName: "Ñandú 😀",
		FollowedAt: "2026-09-05T10:00:00.123Z", ReceivedAt: journaled.UnixMilli(),
	})
	if follow.EventID != "event-ñ-😀" || follow.FollowerName != "Ñandú 😀" || follow.ChannelName != "Canal Ñandú 😀" ||
		follow.FollowedAt != "2026-09-05T10:00:00.123Z" || follow.ReceivedAt != journaled.UnixMilli() {
		t.Fatalf("follow conversion = %+v", follow)
	}
	if !utf8.ValidString(follow.FollowerName) {
		t.Fatal("follow conversion invalid UTF-8")
	}

	marker := raidMarkerFromDomain(domain.FollowDefenseRaidMarker{
		EventID: "event-ñ", ChannelID: "channel-ñ", ChannelLogin: "canal-ñ", ChannelName: "Canal Ñandú 😀",
		RaiderChannelID: "raider-😀", RaiderChannelLogin: "raider-ñ", RaiderChannelName: "Saqueador Ñandú 😀",
		RaidViewers: 20, CreatedAt: occurred.UnixMilli(), ExpiresAt: occurred.UnixMilli() + 300_000,
	})
	if marker.EventID != "event-ñ" || marker.RaiderChannelID != "raider-😀" || marker.RaiderChannelName != "Saqueador Ñandú 😀" ||
		marker.RaidViewers != 20 || marker.CreatedAt != occurred.UnixMilli() || marker.ExpiresAt != occurred.UnixMilli()+300_000 {
		t.Fatalf("marker conversion = %+v", marker)
	}
	if !utf8.ValidString(marker.RaiderChannelName) {
		t.Fatal("marker conversion invalid UTF-8")
	}

	payload := bson.M{"event": bson.M{"from_broadcaster_user_id": "raider-😀", "viewers": 20}}
	document := raidHistoryDocument(domain.RaidHistoryEvent{
		Source: "twitch-eventsub", Type: "channel.raid.received", ChannelID: "channel-ñ", EventKey: "key-ñ",
		Payload: payload, OccurredAt: occurred, ExpiresAt: expires,
	})
	if document["source"] != "twitch-eventsub" || document["type"] != "channel.raid.received" ||
		document["channelID"] != "channel-ñ" || document["eventKey"] != "key-ñ" {
		t.Fatalf("raid document = %#v", document)
	}
	if !document["occurredAt"].(time.Time).Equal(occurred) || !document["expiresAt"].(time.Time).Equal(expires) {
		t.Fatalf("raid times = %#v / %#v", document["occurredAt"], document["expiresAt"])
	}
	if document["payload"].(bson.M)["event"].(bson.M)["from_broadcaster_user_id"] != "raider-😀" {
		t.Fatalf("raid payload = %#v", document["payload"])
	}
	noExpiry := raidHistoryDocument(domain.RaidHistoryEvent{Source: "twitch-eventsub", Type: "channel.raid.sent", ChannelID: "ch", EventKey: "k"})
	if _, exists := noExpiry["expiresAt"]; exists {
		t.Fatalf("zero expiry was written: %#v", noExpiry)
	}
}
