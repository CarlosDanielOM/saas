package eventsub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func activeUserDoc(id, name string) map[string]any {
	return map[string]any{
		"_id": "user-" + id,
		"accounts": []any{
			map[string]any{"type": "twitch", "id": id, "name": name, "actived": true, "has_permissions": true},
		},
	}
}

func expectedRemote(index int, subscription SubscriptionType, channelID string, status string, createdAt time.Time) map[string]any {
	condition := BuildExpectedEventsubCondition(subscription, channelID)
	return map[string]any{
		"id":         fmt.Sprintf("remote-%d", index),
		"status":     status,
		"type":       subscription.Type,
		"version":    subscription.Version,
		"condition":  condition,
		"created_at": createdAt.UTC().Format(time.RFC3339Nano),
		"transport":  map[string]any{"method": "webhook", "callback": webhookCallbackURL},
		"cost":       0,
	}
}

func allExpectedRemotes(channelID string, skip func(SubscriptionType) bool) []map[string]any {
	out := make([]map[string]any, 0, len(SubscriptionTypes))
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	for index, subscription := range SubscriptionTypes {
		if skip != nil && skip(subscription) {
			continue
		}
		out = append(out, expectedRemote(index, subscription, channelID, "enabled", now))
	}
	return out
}

type fakeProvider struct {
	remotes      []map[string]any
	nextID       int
	getCalls     int
	posts        []map[string]any
	deletes      []string
	getOverride  func(call int) (platform.HelixResponse, bool)
	postOverride func(body map[string]any) (platform.HelixResponse, bool)
}

func (p *fakeProvider) handleWithQuery(_ context.Context, _ platform.TwitchAuth, method, _ string, query url.Values, body any) (platform.HelixResponse, error) {
	switch method {
	case http.MethodGet:
		p.getCalls++
		if p.getOverride != nil {
			if response, handled := p.getOverride(p.getCalls); handled {
				return response, nil
			}
		}
		return jsonHelix(200, map[string]any{"data": p.remotes, "pagination": map[string]any{}}), nil
	case http.MethodPost:
		request, _ := body.(map[string]any)
		p.posts = append(p.posts, cloneMap(request))
		if p.postOverride != nil {
			if response, handled := p.postOverride(request); handled {
				return response, nil
			}
		}
		p.nextID++
		remote := map[string]any{
			"id":         fmt.Sprintf("remote-new-%d", p.nextID),
			"status":     "enabled",
			"type":       request["type"],
			"version":    request["version"],
			"condition":  request["condition"],
			"created_at": "2026-12-17T12:00:00.000Z",
			"transport":  request["transport"],
			"cost":       0,
		}
		p.remotes = append(p.remotes, remote)
		return jsonHelix(200, map[string]any{"data": []any{remote}}), nil
	case http.MethodDelete:
		id := query.Get("id")
		p.deletes = append(p.deletes, id)
		out := p.remotes[:0]
		for _, remote := range p.remotes {
			if docString(remote, "id") == id {
				continue
			}
			out = append(out, remote)
		}
		p.remotes = out
		return platform.HelixResponse{Status: 204}, nil
	}
	return platform.HelixResponse{Status: 500, Body: []byte(`{}`)}, nil
}

func (p *fakeProvider) twitch() *fakeTwitch {
	return &fakeTwitch{fn: p.handleWithQuery}
}

func TestActiveChannelsEligibilityAndOrder(t *testing.T) {
	users := []map[string]any{
		{"accounts": []any{
			map[string]any{"type": "twitch", "id": "1", "name": "Canal ñandú 😀", "actived": true, "has_permissions": true},
			map[string]any{"type": "twitch", "id": "inactive", "name": "No", "actived": false, "has_permissions": true},
			map[string]any{"type": "kick", "id": "kick-1", "actived": true, "has_permissions": true},
			map[string]any{"type": "twitch", "id": "", "name": "NoId", "actived": true, "has_permissions": true},
		}},
		{"accounts": []any{
			map[string]any{"type": "twitch", "id": "2", "actived": true, "has_permissions": true},
			map[string]any{"type": "twitch", "id": "3", "name": "NoPerms", "actived": true, "has_permissions": false},
		}},
		{"accounts": []any{
			map[string]any{"type": "twitch", "id": "1", "name": "Renamed", "actived": true, "has_permissions": true},
		}},
		{"accounts": "not-an-array"},
	}
	got := ActiveChannels(users)
	want := []Channel{{ID: "1", Name: "Renamed"}, {ID: "2", Name: "2"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ActiveChannels = %#v, want %#v", got, want)
	}
}

func TestReconcileCreatesMissingChatNotificationAndIsIdempotent(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("channel-1", "notice ñandú 😀")}
	provider := &fakeProvider{
		remotes: allExpectedRemotes("channel-1", func(sub SubscriptionType) bool {
			return sub.Type == "channel.chat.notification" && sub.Version == "1"
		}),
	}
	account := &twitch.Account{ID: "channel-1", Name: "notice ñandú 😀", HasPermissions: "true"}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"channel-1": account}, tokens: map[string]string{"channel-1": "token"}}
	clock := &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}
	logger := &fakeLogger{}
	client := &Client{
		Twitch:   provider.twitch(),
		Store:    repo,
		Accounts: directory,
		Vars:     platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret-😀"},
		Clock:    clock,
		Log:      logger,
	}
	result, err := client.Reconcile(context.Background(), ReconcileOptions{
		RequestDelay: 500 * time.Millisecond,
		MissingGrace: 12 * time.Hour,
	})
	if err != nil {
		t.Fatalf("Reconcile error = %v", err)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("errors = %#v", result.Errors)
	}
	if result.ActiveChannels != 1 || result.SubscriptionsCreated != 1 || result.RemoteSubscriptionsRemoved != 0 || result.StaleLocalRemoved != 0 {
		t.Fatalf("result = %+v", result)
	}
	if result.RemoteSubscriptions != 29 {
		t.Fatalf("remoteSubscriptions = %d, want 29", result.RemoteSubscriptions)
	}
	if len(provider.posts) != 1 {
		t.Fatalf("posts = %d, want 1", len(provider.posts))
	}
	post := provider.posts[0]
	if post["type"] != "channel.chat.notification" || post["version"] != "1" {
		t.Fatalf("post = %#v", post)
	}
	if !reflect.DeepEqual(post["condition"], map[string]any{"broadcaster_user_id": "channel-1", "user_id": BotAccountID}) {
		t.Fatalf("post condition = %#v", post["condition"])
	}
	transport := post["transport"].(map[string]any)
	if transport["method"] != "webhook" || transport["callback"] != webhookCallbackURL || transport["secret"] != "secret-😀" {
		t.Fatalf("post transport = %#v", transport)
	}
	if !reflect.DeepEqual(clock.sleeps, []time.Duration{500 * time.Millisecond}) {
		t.Fatalf("request delay sleeps = %#v", clock.sleeps)
	}
	stored, _ := repo.FindOneLocal(context.Background(), "channel-1", "channel.chat.notification")
	if stored == nil {
		t.Fatal("chat notification not stored")
	}
	if stored["channel"] != "notice ñandú 😀" {
		t.Fatalf("stored channel = %#v", stored["channel"])
	}
	if stored["message"] != "$(user) has a streak of $(twitch.streak) days!" {
		t.Fatalf("stored message = %#v", stored["message"])
	}
	condition := ConditionFromValue(stored["condition"])
	if condition["broadcaster_user_id"] != "channel-1" || condition["user_id"] != BotAccountID {
		t.Fatalf("stored condition = %#v", condition)
	}

	second, err := client.Reconcile(context.Background(), ReconcileOptions{RequestDelay: 0, MissingGrace: 12 * time.Hour})
	if err != nil {
		t.Fatalf("second Reconcile error = %v", err)
	}
	if second.SubscriptionsCreated != 0 || len(second.Errors) != 0 || len(provider.posts) != 1 {
		t.Fatalf("second result = %+v posts=%d", second, len(provider.posts))
	}
}

func TestReconcileCircuitBreakerTripsBeforeMutation(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{}
	condition := map[string]any{"broadcaster_user_id": "c1", "moderator_user_id": BotAccountID}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 20; i++ {
		status := "enabled"
		createdAt := now
		if i < 6 {
			status = "webhook_callback_verification_pending"
			createdAt = now.Add(-2 * time.Hour)
		}
		provider.remotes = append(provider.remotes, map[string]any{
			"id": fmt.Sprintf("follow-%d", i), "status": status, "type": "channel.follow", "version": "2",
			"condition": condition, "created_at": createdAt.Format(time.RFC3339), "cost": 0,
			"transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL},
		})
	}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": {ID: "c1", Name: "C1", HasPermissions: "true"}}, tokens: map[string]string{"c1": "token"}}
	client := &Client{
		Twitch: provider.twitch(), Store: repo, Accounts: directory,
		Vars:  platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"},
		Clock: &fakeClock{now: now}, Log: &fakeLogger{},
	}
	ratio := 0.25
	minCount := 5
	_, err := client.Reconcile(context.Background(), ReconcileOptions{
		MissingGrace: 12 * time.Hour, CircuitBreakerRatio: &ratio, CircuitBreakerMinCount: &minCount,
	})
	if err == nil || err.Error() != "EventSub reconciliation circuit breaker tripped: 6/20 managed subscriptions are unhealthy" {
		t.Fatalf("breaker error = %v", err)
	}
	if len(provider.posts) != 0 || len(provider.deletes) != 0 || len(repo.upsertCalls) != 0 {
		t.Fatal("circuit breaker must stop before mutations")
	}
}

func TestReconcileLeavesUnregisteredSubscriptionsAlone(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{}
	for i := 0; i < 6; i++ {
		provider.remotes = append(provider.remotes, map[string]any{
			"id": fmt.Sprintf("chat-mod-%d", i), "status": "authorization_revoked",
			"type": "channel.chat.message", "version": "9",
			"condition":  map[string]any{"broadcaster_user_id": "c1", "user_id": "bot"},
			"created_at": "2026-12-17T12:00:00.000Z", "cost": 0,
			"transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL},
		})
	}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": {ID: "c1", Name: "C1", HasPermissions: "true"}}, tokens: map[string]string{"c1": "token"}}
	client := &Client{
		Twitch: provider.twitch(), Store: repo, Accounts: directory,
		Vars:  platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"},
		Clock: &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}, Log: &fakeLogger{},
	}
	result, err := client.Reconcile(context.Background(), ReconcileOptions{MissingGrace: 12 * time.Hour})
	if err != nil {
		t.Fatalf("Reconcile error = %v", err)
	}
	if len(provider.deletes) != 0 {
		t.Fatalf("unregistered subscriptions deleted: %#v", provider.deletes)
	}
	if result.RemoteSubscriptionsRemoved != 0 {
		t.Fatalf("result = %+v", result)
	}
}

func TestReconcileChoosesHealthyRemoteAndRemovesDuplicates(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{
		remotes: allExpectedRemotes("c1", func(sub SubscriptionType) bool {
			return sub.Type == "channel.follow" && sub.Version == "2"
		}),
	}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	condition := map[string]any{"broadcaster_user_id": "c1", "moderator_user_id": BotAccountID}
	provider.remotes = append(provider.remotes,
		map[string]any{
			"id": "follow-pending", "status": "webhook_callback_verification_pending",
			"type": "channel.follow", "version": "2", "condition": condition,
			"created_at": now.Add(-5 * time.Minute).Format(time.RFC3339), "cost": 0,
			"transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL},
		},
		map[string]any{
			"id": "follow-bad", "status": "authorization_revoked",
			"type": "channel.follow", "version": "2", "condition": condition,
			"created_at": now.Add(-10 * time.Minute).Format(time.RFC3339), "cost": 0,
			"transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL},
		},
		map[string]any{
			"id": "follow-enabled", "status": "enabled",
			"type": "channel.follow", "version": "2", "condition": condition,
			"created_at": now.Add(-2 * time.Minute).Format(time.RFC3339), "cost": 0,
			"transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL},
		},
	)
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": {ID: "c1", Name: "C1", HasPermissions: "true"}}, tokens: map[string]string{"c1": "token"}}
	client := &Client{
		Twitch: provider.twitch(), Store: repo, Accounts: directory,
		Vars:  platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"},
		Clock: &fakeClock{now: now}, Log: &fakeLogger{},
	}
	result, err := client.Reconcile(context.Background(), ReconcileOptions{MissingGrace: 12 * time.Hour})
	if err != nil {
		t.Fatalf("Reconcile error = %v", err)
	}
	if result.RemoteSubscriptionsRemoved != 2 || len(result.Errors) != 0 {
		t.Fatalf("result = %+v", result)
	}
	if len(provider.deletes) != 2 || !strings.Contains(strings.Join(provider.deletes, ","), "follow-pending") || !strings.Contains(strings.Join(provider.deletes, ","), "follow-bad") {
		t.Fatalf("deletes = %#v", provider.deletes)
	}
	ids := []string{}
	for _, remote := range provider.remotes {
		ids = append(ids, docString(remote, "id"))
	}
	if !strings.Contains(strings.Join(ids, ","), "follow-enabled") || strings.Contains(strings.Join(ids, ","), "follow-pending") || strings.Contains(strings.Join(ids, ","), "follow-bad") {
		t.Fatalf("remaining remotes = %#v", ids)
	}
	stored, _ := repo.FindOneLocal(context.Background(), "c1", "channel.follow")
	if stored == nil || stored["id"] != "follow-enabled" {
		t.Fatalf("selected follow = %#v", stored)
	}
}

func TestReconcileMissingGraceAndRemoteClear(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{remotes: allExpectedRemotes("c1", nil)}
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	old := now.Add(-13 * time.Hour)
	recent := now.Add(-1 * time.Hour)
	repo.addDoc(map[string]any{
		"id": "missing-new", "channelID": "c1", "type": "channel.custom.new", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c1"},
	})
	repo.addDoc(map[string]any{
		"id": "missing-grace", "channelID": "c1", "type": "channel.custom.grace", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c1"}, "remote_missing_since": recent,
	})
	repo.addDoc(map[string]any{
		"id": "missing-old", "channelID": "c1", "type": "channel.custom.old", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c1"}, "remote_missing_since": old,
	})
	repo.addDoc(map[string]any{
		"id": "remote-0", "channelID": "c1", "type": "channel.custom.clear", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c1"}, "remote_missing_since": old,
	})
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": {ID: "c1", Name: "C1", HasPermissions: "true"}}, tokens: map[string]string{"c1": "token"}}
	client := &Client{
		Twitch: provider.twitch(), Store: repo, Accounts: directory,
		Vars: platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"}, Clock: &fakeClock{now: now}, Log: &fakeLogger{},
	}
	result, err := client.Reconcile(context.Background(), ReconcileOptions{MissingGrace: 12 * time.Hour})
	if err != nil {
		t.Fatalf("Reconcile error = %v", err)
	}
	if result.StaleLocalRemoved != 1 {
		t.Fatalf("staleLocalRemoved = %d, want 1", result.StaleLocalRemoved)
	}
	findLocal := func(id string) map[string]any {
		for _, document := range repo.docs {
			if docString(document, "id") == id {
				return document
			}
		}
		return nil
	}
	newDoc := findLocal("missing-new")
	if newDoc == nil {
		t.Fatal("missing-new deleted")
	}
	newSince, ok := newDoc["remote_missing_since"].(time.Time)
	if !ok || !newSince.Equal(now) {
		t.Fatalf("missing-new since = %#v", newDoc["remote_missing_since"])
	}
	graceDoc := findLocal("missing-grace")
	if graceDoc == nil {
		t.Fatal("missing-grace deleted")
	}
	graceSince, ok := graceDoc["remote_missing_since"].(time.Time)
	if !ok || !graceSince.Equal(recent) {
		t.Fatalf("missing-grace since = %#v", graceDoc["remote_missing_since"])
	}
	if findLocal("missing-old") != nil {
		t.Fatal("missing-old should be deleted after grace")
	}
	cleared := findLocal("remote-0")
	if cleared == nil {
		t.Fatal("remote-0 missing after sync")
	}
	if cleared["remote_missing_since"] != nil {
		t.Fatalf("remote-0 missing_since = %#v, want nil", cleared["remote_missing_since"])
	}
}

func TestReconcileRaidPreferenceGating(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{
		remotes: allExpectedRemotes("c1", func(sub SubscriptionType) bool {
			return sub.Type == "channel.raid"
		}),
	}
	repo.prefs["c1:incoming"] = map[string]any{"_id": "c1:incoming", "channelID": "c1", "direction": "incoming", "deleted": true}
	repo.prefs["c1:outgoing"] = map[string]any{"_id": "c1:outgoing", "channelID": "c1", "direction": "outgoing", "deleted": false}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": {ID: "c1", Name: "C1", HasPermissions: "true"}}, tokens: map[string]string{"c1": "token"}}
	client := &Client{
		Twitch: provider.twitch(), Store: repo, Accounts: directory,
		Vars:  platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"},
		Clock: &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}, Log: &fakeLogger{},
	}
	result, err := client.Reconcile(context.Background(), ReconcileOptions{MissingGrace: 12 * time.Hour})
	if err != nil {
		t.Fatalf("Reconcile error = %v", err)
	}
	if len(result.Errors) != 0 || result.SubscriptionsCreated != 1 {
		t.Fatalf("result = %+v", result)
	}
	raidPosts := make([]map[string]any, 0)
	for _, post := range provider.posts {
		if post["type"] == "channel.raid" {
			raidPosts = append(raidPosts, post)
		}
	}
	if len(raidPosts) != 1 {
		t.Fatalf("raid posts = %#v", raidPosts)
	}
	if !reflect.DeepEqual(raidPosts[0]["condition"], map[string]any{"from_broadcaster_user_id": "c1"}) {
		t.Fatalf("outgoing raid condition = %#v", raidPosts[0]["condition"])
	}
	stored, _ := repo.FindOneLocal(context.Background(), "c1", "channel.raid")
	if stored == nil || docString(stored, "status") != "enabled" {
		t.Fatalf("stored outgoing raid = %#v", stored)
	}
	if stored["message"] != "" || stored["minViewers"] != int32(0) || stored["clipEnabled"] != false {
		t.Fatalf("outgoing raid config = %#v", stored)
	}
}

func TestReconcileLegacyBitsMigrationFlow(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{
		remotes: allExpectedRemotes("c1", func(sub SubscriptionType) bool {
			return sub.Type == CanonicalBitsEventType
		}),
	}
	provider.remotes = append(provider.remotes, map[string]any{
		"id": "legacy-remote", "status": "enabled", "type": "channel.cheer", "version": "1",
		"condition":  map[string]any{"broadcaster_user_id": "c1"},
		"created_at": "2026-12-17T10:00:00.000Z", "cost": 0,
		"transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL},
	})
	repo.addDoc(map[string]any{
		"_id": "legacy-local-oid", "id": "legacy-local", "channelID": "c1", "type": "channel.cheer", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c1"}, "message": "Cheer old", "channel": "C1",
	})
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": {ID: "c1", Name: "C1", HasPermissions: "true"}}, tokens: map[string]string{"c1": "token"}}
	client := &Client{
		Twitch: provider.twitch(), Store: repo, Accounts: directory,
		Vars:  platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"},
		Clock: &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}, Log: &fakeLogger{},
	}
	result, err := client.Reconcile(context.Background(), ReconcileOptions{MissingGrace: 12 * time.Hour})
	if err != nil {
		t.Fatalf("Reconcile error = %v", err)
	}
	if len(result.Errors) != 0 {
		t.Fatalf("errors = %#v", result.Errors)
	}
	if result.SubscriptionsCreated != 1 || result.RemoteSubscriptionsRemoved != 2 {
		t.Fatalf("result = %+v", result)
	}
	canonical, _ := repo.FindOneLocal(context.Background(), "c1", CanonicalBitsEventType)
	if canonical == nil || canonical["message"] != "Cheer old" {
		t.Fatalf("canonical = %#v", canonical)
	}
	legacy, _ := repo.FindLocalByType(context.Background(), "c1", LegacyBitsEventTypes)
	if len(legacy) != 0 {
		t.Fatalf("legacy docs remain: %#v", legacy)
	}
	postTypes := []string{}
	for _, post := range provider.posts {
		postTypes = append(postTypes, fmt.Sprint(post["type"]))
	}
	if !reflect.DeepEqual(postTypes, []string{CanonicalBitsEventType}) {
		t.Fatalf("posts = %#v", postTypes)
	}
}

func TestReconcileProviderListErrorAndRefreshError(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{}
	provider.getOverride = func(call int) (platform.HelixResponse, bool) {
		return jsonHelix(502, map[string]any{"error": "upstream", "message": "list failed"}), true
	}
	client := &Client{Twitch: provider.twitch(), Store: repo, Vars: platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"}, Clock: &fakeClock{}, Log: &fakeLogger{}}
	if _, err := client.Reconcile(context.Background(), ReconcileOptions{MissingGrace: 12 * time.Hour}); err == nil || err.Error() != "list failed" {
		t.Fatalf("list error = %v", err)
	}

	repoRefresh := newFakeRepository()
	repoRefresh.users = []map[string]any{activeUserDoc("c1", "C1")}
	repoRefresh.addDoc(map[string]any{
		"_id": "legacy-oid", "id": "legacy-remote", "channelID": "c1", "type": "channel.cheer", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c1"}, "message": "Cheer old", "channel": "C1",
	})
	refreshProvider := &fakeProvider{remotes: []map[string]any{{
		"id": "legacy-remote", "status": "enabled", "type": "channel.cheer", "version": "1",
		"condition":  map[string]any{"broadcaster_user_id": "c1"},
		"created_at": "2026-12-17T10:00:00.000Z", "cost": 0,
		"transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL},
	}}}
	refreshProvider.postOverride = func(map[string]any) (platform.HelixResponse, bool) {
		return jsonHelix(200, map[string]any{"data": []any{map[string]any{
			"id": "canonical-new", "status": "enabled", "type": CanonicalBitsEventType, "version": "1",
			"condition":  map[string]any{"broadcaster_user_id": "c1"},
			"created_at": "2026-12-17T12:00:00.000Z", "transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL}, "cost": 0,
		}}}), true
	}
	refreshProvider.getOverride = func(call int) (platform.HelixResponse, bool) {
		if call == 1 {
			return jsonHelix(200, map[string]any{"data": refreshProvider.remotes, "pagination": map[string]any{}}), true
		}
		return jsonHelix(500, map[string]any{}), true
	}
	refreshDir := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": {ID: "c1", Name: "C1", HasPermissions: "true"}}, tokens: map[string]string{"c1": "token"}}
	refreshClient := &Client{
		Twitch: refreshProvider.twitch(), Store: repoRefresh, Accounts: refreshDir,
		Vars:  platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"},
		Clock: &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)}, Log: &fakeLogger{},
	}
	_, err := refreshClient.Reconcile(context.Background(), ReconcileOptions{MissingGrace: 12 * time.Hour})
	if err == nil || err.Error() != "Failed to refresh Twitch EventSub subscriptions after bits migration" {
		t.Fatalf("refresh error = %v", err)
	}
}

func TestReconcileOwnershipLossStopsWithoutMutations(t *testing.T) {
	repo := newFakeRepository()
	repo.users = []map[string]any{activeUserDoc("c1", "C1")}
	provider := &fakeProvider{remotes: allExpectedRemotes("c1", nil)}
	calls := 0
	client := &Client{
		Twitch: provider.twitch(), Store: repo,
		Vars: platform.MapVars{"CLIENT_ID": "test-client", "TWITCH_EVENTSUB_SECRET": "secret"}, Clock: &fakeClock{}, Log: &fakeLogger{},
	}
	_, err := client.Reconcile(context.Background(), ReconcileOptions{
		MissingGrace: 12 * time.Hour,
		ShouldContinue: func(context.Context) (bool, error) {
			calls++
			return calls < 2, nil
		},
	})
	if !errors.Is(err, ErrOwnershipLost) || err.Error() != "EventSub reconciliation cancelled because worker ownership was lost" {
		t.Fatalf("ownership error = %v", err)
	}
	if len(provider.posts) != 0 || len(provider.deletes) != 0 {
		t.Fatal("ownership loss must stop before provider mutations")
	}
}
