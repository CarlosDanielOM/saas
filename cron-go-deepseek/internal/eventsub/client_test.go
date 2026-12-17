package eventsub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"
	"unicode/utf8"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

func jsonHelix(status int, value any) platform.HelixResponse {
	body, _ := json.Marshal(value)
	return platform.HelixResponse{Status: status, Body: body}
}

func newTestClient(repo Repository, fakeTwitch platform.Twitch, directory AccountDirectory, vars platform.Vars) *Client {
	if mapVars, ok := vars.(platform.MapVars); ok {
		copied := make(platform.MapVars, len(mapVars)+1)
		for key, value := range mapVars {
			copied[key] = value
		}
		if _, present := copied["CLIENT_ID"]; !present {
			copied["CLIENT_ID"] = "test-client"
		}
		vars = copied
	} else if vars == nil {
		vars = platform.MapVars{"CLIENT_ID": "test-client"}
	}
	return &Client{
		Twitch:   fakeTwitch,
		Store:    repo,
		Accounts: directory,
		Vars:     vars,
		Clock:    &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)},
	}
}

func TestGetEventsubsPaginatesWithAppAuth(t *testing.T) {
	repo := newFakeRepository()
	fake := &fakeTwitch{}
	page := 0
	fake.fn = func(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
		page++
		if method != http.MethodGet || path != "eventsub/subscriptions" || auth.Kind != platform.TwitchAuthApp || body != nil {
			t.Fatalf("unexpected call method=%s path=%s auth=%+v body=%#v", method, path, auth, body)
		}
		if query.Get("first") != "100" {
			t.Fatalf("first = %q", query.Get("first"))
		}
		if page == 1 {
			if query.Get("after") != "" {
				t.Fatalf("page 1 after = %q", query.Get("after"))
			}
			return jsonHelix(200, map[string]any{
				"data": []any{map[string]any{
					"id": "sub-1", "status": "enabled", "type": "channel.chat.message", "version": "1",
					"condition":  map[string]any{"broadcaster_user_id": "canal-ñandú", "user_id": BotAccountID},
					"created_at": "2026-12-17T11:00:00.000Z",
					"transport":  map[string]any{"method": "webhook", "callback": webhookCallbackURL},
					"cost":       0,
				}},
				"pagination": map[string]any{"cursor": "next-😀"},
				"total":      2,
			}), nil
		}
		if query.Get("after") != "next-😀" {
			t.Fatalf("page 2 after = %q", query.Get("after"))
		}
		return jsonHelix(200, map[string]any{
			"data": []any{map[string]any{
				"id": "sub-2", "status": "enabled", "type": "channel.follow", "version": "2",
				"condition":  map[string]any{"broadcaster_user_id": "canal-ñandú", "moderator_user_id": BotAccountID},
				"created_at": "2026-12-17T11:10:00.000Z",
				"transport":  map[string]any{"method": "webhook", "callback": webhookCallbackURL},
				"cost":       1,
			}},
			"pagination": map[string]any{},
		}), nil
	}
	client := newTestClient(repo, fake, nil, platform.MapVars{})
	result, err := client.GetEventsubs(context.Background(), "")
	if err != nil {
		t.Fatalf("GetEventsubs error = %v", err)
	}
	if !result.Complete || !result.DataValid || result.Total != 2 || len(result.Subscriptions) != 2 {
		t.Fatalf("result = %+v", result)
	}
	if result.Subscriptions[0].ID != "sub-1" || result.Subscriptions[0].Condition["broadcaster_user_id"] != "canal-ñandú" {
		t.Fatalf("first subscription = %+v", result.Subscriptions[0])
	}
	if !utf8.ValidString(result.Subscriptions[0].Condition["broadcaster_user_id"].(string)) {
		t.Fatal("pagination corrupted UTF-8")
	}
	if page != 2 {
		t.Fatalf("pages = %d, want 2", page)
	}
}

func TestGetEventsubsUserFilterAndPaginationGuards(t *testing.T) {
	repo := newFakeRepository()
	fake := &fakeTwitch{}
	fake.fn = func(_ context.Context, _ platform.TwitchAuth, _ string, _ string, query url.Values, _ any) (platform.HelixResponse, error) {
		if query.Get("user_id") != "u-1" {
			t.Fatalf("user_id = %q", query.Get("user_id"))
		}
		return jsonHelix(200, map[string]any{"data": []any{}, "pagination": map[string]any{"cursor": "repeat"}}), nil
	}
	client := newTestClient(repo, fake, nil, platform.MapVars{})
	result, err := client.GetEventsubs(context.Background(), "u-1")
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	if result.Error != "EventSub pagination returned a repeated cursor" || result.Status != 502 {
		t.Fatalf("repeated cursor result = %+v", result)
	}

	// The 1000-page guard stops a provider that keeps returning fresh cursors.
	uniqueCounter := 0
	limitFake := &fakeTwitch{fn: func(_ context.Context, _ platform.TwitchAuth, _ string, _ string, _ url.Values, _ any) (platform.HelixResponse, error) {
		uniqueCounter++
		return jsonHelix(200, map[string]any{
			"data":       []any{},
			"pagination": map[string]any{"cursor": "cursor-" + itoa(uniqueCounter)},
		}), nil
	}}
	limitClient := newTestClient(repo, limitFake, nil, platform.MapVars{})
	limitResult, err := limitClient.GetEventsubs(context.Background(), "")
	if err != nil {
		t.Fatalf("limit unexpected error %v", err)
	}
	if limitResult.Error != "EventSub pagination exceeded safety limit" || limitResult.Status != 502 {
		t.Fatalf("limit result = %+v", limitResult)
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func TestMissingClientIDReturnsCredentialErrorsWithoutProviderCall(t *testing.T) {
	repo := newFakeRepository()
	var calls int
	fake := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		calls++
		return jsonHelix(200, map[string]any{"data": []any{}}), nil
	}}
	client := &Client{
		Twitch: fake, Store: repo,
		Vars:  platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret"},
		Clock: &fakeClock{now: time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)},
	}
	list, err := client.GetEventsubs(context.Background(), "")
	if err != nil || list.Error != listCredentialsError || list.Message != listCredentialsMessage || list.Status != 500 {
		t.Fatalf("missing CLIENT_ID list = %+v err=%v", list, err)
	}
	unsub, err := client.Unsubscribe(context.Background(), "sub-1")
	if err != nil || unsub.Error != appCredentialsError || unsub.Message != appCredentialsMessage || unsub.Status != 500 {
		t.Fatalf("missing CLIENT_ID unsubscribe = %+v err=%v", unsub, err)
	}
	account := &twitch.Account{ID: "c1", Name: "C1", HasPermissions: "true"}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c1": account}, tokens: map[string]string{"c1": "token"}}
	client.Accounts = directory
	sub, err := client.Subscribe(context.Background(), "c1", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{})
	if err != nil || sub.Error == nil || sub.Error.Error != appCredentialsError || sub.Error.Message != appCredentialsMessage {
		t.Fatalf("missing CLIENT_ID subscribe = %+v err=%v", sub, err)
	}
	if calls != 0 {
		t.Fatalf("provider called %d times without CLIENT_ID", calls)
	}
}

func TestGetEventsubsProviderErrorsAndAuthErrors(t *testing.T) {
	repo := newFakeRepository()
	fake := &fakeTwitch{}
	fake.fn = func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return jsonHelix(400, map[string]any{"error": "Bad Request", "message": "invalid query"}), nil
	}
	client := newTestClient(repo, fake, nil, platform.MapVars{})
	result, err := client.GetEventsubs(context.Background(), "")
	if err != nil {
		t.Fatalf("error = %v", err)
	}
	if result.Error != "Bad Request" || result.Message != "invalid query" || result.Status != 400 {
		t.Fatalf("provider error = %+v", result)
	}

	authFake := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitch.AuthError{Kind: "app_token", Status: 500, Message: "no token"}
	}}
	result, err = newTestClient(repo, authFake, nil, platform.MapVars{}).GetEventsubs(context.Background(), "")
	if err != nil {
		t.Fatalf("auth error should be handled response: %v", err)
	}
	if result.Error != listCredentialsError || result.Message != listCredentialsMessage || result.Status != 500 {
		t.Fatalf("auth error result = %+v", result)
	}

	invalidFake := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte("{bad")}, nil
	}}
	if _, err := newTestClient(repo, invalidFake, nil, platform.MapVars{}).GetEventsubs(context.Background(), ""); err == nil {
		t.Fatal("invalid JSON must return error")
	}
}

func TestSubscribeSendsExactWebhookBodyAndStoresRecord(t *testing.T) {
	repo := newFakeRepository()
	account := &twitch.Account{ID: "channel-1", Name: "Canal ñandú 😀", HasPermissions: "true"}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"channel-1": account}, tokens: map[string]string{"channel-1": "streamer-token"}}
	fake := &fakeTwitch{}
	condition := map[string]any{"broadcaster_user_id": "channel-1", "user_id": BotAccountID}
	fake.fn = func(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
		if auth.Kind != platform.TwitchAuthApp || method != http.MethodPost || path != "eventsub/subscriptions" || query != nil {
			t.Fatalf("call auth=%+v method=%s path=%s query=%v", auth, method, path, query)
		}
		requestBody, ok := body.(map[string]any)
		if !ok {
			t.Fatalf("body type = %T", body)
		}
		if requestBody["type"] != "channel.chat.notification" || requestBody["version"] != "1" {
			t.Fatalf("body = %#v", requestBody)
		}
		if !reflect.DeepEqual(requestBody["condition"], condition) {
			t.Fatalf("condition = %#v", requestBody["condition"])
		}
		transport := requestBody["transport"].(map[string]any)
		if transport["method"] != "webhook" || transport["callback"] != webhookCallbackURL || transport["secret"] != "secret-😀" {
			t.Fatalf("transport = %#v", transport)
		}
		return jsonHelix(200, map[string]any{"data": []any{map[string]any{
			"id": "remote-1", "status": "webhook_callback_verification_pending",
			"type": "channel.chat.notification", "version": "1",
			"condition":  condition,
			"created_at": "2026-12-17T12:00:00.000Z",
			"transport":  map[string]any{"method": "webhook", "callback": webhookCallbackURL},
			"cost":       0,
		}}}), nil
	}
	client := newTestClient(repo, fake, directory, platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret-😀"})
	config := map[string]any{"message": "$(user) has a streak of $(twitch.streak) days!"}
	result, err := client.Subscribe(context.Background(), "channel-1", "channel.chat.notification", "1", condition, config, SubscribeOptions{})
	if err != nil {
		t.Fatalf("Subscribe error = %v", err)
	}
	if result.Error != nil {
		t.Fatalf("Subscribe error result = %+v", result.Error)
	}
	if result.Response["id"] != "remote-1" || result.Response["channel"] != "Canal ñandú 😀" || result.Response["channelID"] != "channel-1" {
		t.Fatalf("response = %#v", result.Response)
	}
	if result.Response["enabled"] != true || result.Response["minViewers"] != float64(2) {
		t.Fatalf("response defaults = %#v", result.Response)
	}
	if len(repo.upsertCalls) != 1 {
		t.Fatalf("upsert calls = %d", len(repo.upsertCalls))
	}
	if repo.upsertCalls[0]["channel"] != "Canal ñandú 😀" || repo.upsertCalls[0]["message"] != config["message"] {
		t.Fatalf("stored set = %#v", repo.upsertCalls[0])
	}
	if !utf8.ValidString(repo.upsertCalls[0]["channel"].(string)) {
		t.Fatal("channel name lost UTF-8")
	}
	if len(directory.tokenCalls) != 1 || directory.tokenCalls[0] != "channel-1:twitch:" {
		t.Fatalf("token calls = %#v", directory.tokenCalls)
	}
}

func TestSubscribeHandledAccountSecretAndProviderErrors(t *testing.T) {
	repo := newFakeRepository()
	account := &twitch.Account{ID: "channel-1", Name: "Streamer", HasPermissions: "true"}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"channel-1": account}, tokens: map[string]string{"channel-1": "token"}}
	client := newTestClient(repo, &fakeTwitch{}, directory, platform.MapVars{})
	result, err := client.Subscribe(context.Background(), "channel-1", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{})
	if err != nil || result.Error == nil || result.Error.Error != eventsubSecretMissingError || result.Error.Message != eventsubSecretMissingMessage || result.Error.Status != 500 {
		t.Fatalf("missing secret result = %+v err=%v", result, err)
	}

	vars := platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret"}
	emptyDir := &fakeDirectory{}
	result, err = newTestClient(repo, &fakeTwitch{}, emptyDir, vars).Subscribe(
		context.Background(), "missing", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{})
	if err != nil || result.Error == nil || result.Error.Error != "Streamer not found" || result.Error.Status != 404 {
		t.Fatalf("missing streamer result = %+v err=%v", result, err)
	}

	noPermissions := &twitch.Account{ID: "channel-1", Name: "Streamer", HasPermissions: "false"}
	dirNoPermissions := &fakeDirectory{accounts: map[string]*twitch.Account{"channel-1": noPermissions}, tokens: map[string]string{"channel-1": "token"}}
	result, err = newTestClient(repo, &fakeTwitch{}, dirNoPermissions, vars).Subscribe(
		context.Background(), "channel-1", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{})
	if err != nil || result.Error == nil || result.Error.Error != "Failed to get streamer header" || result.Error.Message != streamerPermissionsMessage {
		t.Fatalf("permissions result = %+v err=%v", result, err)
	}

	dirTokenError := &fakeDirectory{accounts: map[string]*twitch.Account{"channel-1": account}, tokenErr: errors.New("cache down")}
	result, err = newTestClient(repo, &fakeTwitch{}, dirTokenError, vars).Subscribe(
		context.Background(), "channel-1", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{})
	if err != nil || result.Error == nil || result.Error.Message != streamerTokenMessage {
		t.Fatalf("token error result = %+v err=%v", result, err)
	}

	provider := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return jsonHelix(400, map[string]any{"error": "Bad Request", "message": "duplicate condition"}), nil
	}}
	result, err = newTestClient(repo, provider, directory, vars).Subscribe(
		context.Background(), "channel-1", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{})
	if err != nil || result.Error == nil || result.Error.Error != "Bad Request" || result.Error.Message != "duplicate condition" || result.Error.Status != 400 {
		t.Fatalf("provider error result = %+v err=%v", result, err)
	}
	if len(repo.upsertCalls) != 0 {
		t.Fatal("failed subscribe must not upsert")
	}

	providerNoMessage := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return jsonHelix(500, map[string]any{"message": "server exploded"}), nil
	}}
	result, err = newTestClient(repo, providerNoMessage, directory, vars).Subscribe(
		context.Background(), "channel-1", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{})
	if err != nil || result.Error == nil || result.Error.Error != "Twitch returned HTTP 500" || result.Error.Message != "server exploded" {
		t.Fatalf("provider no error result = %+v err=%v", result, err)
	}
}

func TestSubscribeExistingConditionMatchAndAppAuthOnly(t *testing.T) {
	repo := newFakeRepository()
	repo.addDoc(map[string]any{
		"_id": "local-1", "id": "existing-1", "channelID": "channel-1",
		"type": "channel.chat.message", "version": "1",
		"condition": map[string]any{
			"user_id": BotAccountID, "broadcaster_user_id": "channel-1", "to_broadcaster_user_id": "",
		},
		"status": "enabled", "created_at": "2026-12-17T10:00:00.000Z",
	})
	fake := &fakeTwitch{}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"channel-1": {ID: "channel-1", Name: "S", HasPermissions: "true"}}}
	client := newTestClient(repo, fake, directory, platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret"})
	condition := map[string]any{"broadcaster_user_id": "channel-1", "user_id": BotAccountID}
	result, err := client.Subscribe(context.Background(), "channel-1", "channel.chat.message", "1", condition, nil, SubscribeOptions{})
	if err != nil || result.Error != nil || result.Response["id"] != "existing-1" {
		t.Fatalf("existing result = %+v err=%v", result, err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("existing match made provider calls: %d", len(fake.calls))
	}

	// AppAuthOnly skips streamer token validation (but still requires account).
	fakePost := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return jsonHelix(200, map[string]any{"data": []any{map[string]any{
			"id": "remote-2", "status": "enabled", "type": "channel.bits.use", "version": "1",
			"condition":  map[string]any{"broadcaster_user_id": "channel-1"},
			"created_at": "2026-12-17T12:00:00.000Z", "transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL}, "cost": 0,
		}}}), nil
	}}
	noTokenDir := &fakeDirectory{accounts: map[string]*twitch.Account{"channel-1": accountWithoutPermissions("channel-1")}}
	client = newTestClient(repo, fakePost, noTokenDir, platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret"})
	result, err = client.Subscribe(context.Background(), "channel-1", "channel.bits.use", "1",
		map[string]any{"broadcaster_user_id": "channel-1"}, map[string]any{"message": "bits"}, SubscribeOptions{AppAuthOnly: true})
	if err != nil || result.Error != nil || result.Response["id"] != "remote-2" {
		t.Fatalf("appAuthOnly result = %+v err=%v", result, err)
	}
	if len(noTokenDir.tokenCalls) != 0 {
		t.Fatal("AppAuthOnly should not validate streamer token")
	}
}

func accountWithoutPermissions(id string) *twitch.Account {
	return &twitch.Account{ID: id, Name: "S", HasPermissions: "false"}
}

func TestUnsubscribeStatusHandling(t *testing.T) {
	repo := newFakeRepository()
	repo.addDoc(map[string]any{"_id": "oid-1", "id": "sub-1", "channelID": "c"})
	fake := &fakeTwitch{fn: func(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
		if auth.Kind != platform.TwitchAuthApp || method != http.MethodDelete || path != "eventsub/subscriptions" || query.Get("id") != "sub-1" || body != nil {
			t.Fatalf("unexpected unsubscribe call auth=%+v method=%s path=%s query=%v body=%#v", auth, method, path, query, body)
		}
		return platform.HelixResponse{Status: 204}, nil
	}}
	client := newTestClient(repo, fake, nil, platform.MapVars{})
	result, err := client.Unsubscribe(context.Background(), "sub-1")
	if err != nil || !result.OK || result.Status != 204 {
		t.Fatalf("unsubscribe 204 = %+v err=%v", result, err)
	}
	if len(repo.deleteByIDCalls) != 1 || repo.deleteByIDCalls[0] != "sub-1" {
		t.Fatalf("delete calls = %#v", repo.deleteByIDCalls)
	}

	repo404 := newFakeRepository()
	repo404.addDoc(map[string]any{"_id": "oid-2", "id": "sub-2", "channelID": "c"})
	fake404 := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 404}, nil
	}}
	result, err = newTestClient(repo404, fake404, nil, platform.MapVars{}).Unsubscribe(context.Background(), "sub-2")
	if err != nil || !result.OK || result.Status != 404 {
		t.Fatalf("unsubscribe 404 = %+v err=%v", result, err)
	}
	if len(repo404.deleteByIDCalls) != 1 {
		t.Fatal("404 must delete local subscription")
	}

	repoErr := newFakeRepository()
	repoErr.addDoc(map[string]any{"_id": "oid-3", "id": "sub-3", "channelID": "c"})
	fakeErr := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return jsonHelix(403, map[string]any{"error": "Forbidden", "message": "bad token"}), nil
	}}
	result, err = newTestClient(repoErr, fakeErr, nil, platform.MapVars{}).Unsubscribe(context.Background(), "sub-3")
	if err != nil || result.OK || result.Error != "Forbidden" || result.Message != "bad token" || result.Status != 403 {
		t.Fatalf("unsubscribe error = %+v err=%v", result, err)
	}
	if len(repoErr.deleteByIDCalls) != 0 {
		t.Fatal("failed unsubscribe must not delete local row")
	}

	repoDefault := newFakeRepository()
	fakeDefault := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return jsonHelix(500, map[string]any{}), nil
	}}
	result, err = newTestClient(repoDefault, fakeDefault, nil, platform.MapVars{}).Unsubscribe(context.Background(), "sub-4")
	if err != nil || result.OK || result.Error != "Failed to unsubscribe EventSub" || result.Message != "Twitch returned HTTP 500" {
		t.Fatalf("unsubscribe default error = %+v err=%v", result, err)
	}

	authFake := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return platform.HelixResponse{}, &twitch.AuthError{Message: "no app token"}
	}}
	result, err = newTestClient(repoDefault, authFake, nil, platform.MapVars{}).Unsubscribe(context.Background(), "sub-5")
	if err != nil || result.Error != appCredentialsError || result.Message != appCredentialsMessage || result.Status != 500 {
		t.Fatalf("unsubscribe auth error = %+v err=%v", result, err)
	}
}

func TestMigrateLegacyBitsCreatesCanonicalAndRemovesLegacy(t *testing.T) {
	repo := newFakeRepository()
	repo.addDoc(map[string]any{
		"_id": "legacy-1", "id": "cheer-1", "channelID": "café-1", "type": "channel.cheer", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "café-1"},
		"message":   "Cheer received", "enabled": false,
	})
	repo.addDoc(map[string]any{
		"_id": "legacy-2", "id": "bit-1", "channelID": "café-1", "type": "channel.bit.use", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "café-1"},
		"delay":     10, "clipEnabled": true,
	})
	account := &twitch.Account{ID: "café-1", Name: "Café 😀", HasPermissions: "true"}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"café-1": account}, tokens: map[string]string{"café-1": "token"}}
	fake := &fakeTwitch{}
	fake.fn = func(_ context.Context, _ platform.TwitchAuth, method, _ string, query url.Values, body any) (platform.HelixResponse, error) {
		if method == http.MethodPost {
			requestBody := body.(map[string]any)
			if requestBody["type"] != CanonicalBitsEventType {
				t.Fatalf("created type = %#v", requestBody["type"])
			}
			return jsonHelix(200, map[string]any{"data": []any{map[string]any{
				"id": "canonical-1", "status": "enabled", "type": CanonicalBitsEventType, "version": "1",
				"condition":  map[string]any{"broadcaster_user_id": "café-1"},
				"created_at": "2026-12-17T12:00:00.000Z", "transport": map[string]any{"method": "webhook", "callback": webhookCallbackURL}, "cost": 0,
			}}}), nil
		}
		if method == http.MethodDelete {
			return platform.HelixResponse{Status: 204}, nil
		}
		t.Fatalf("unexpected method %s", method)
		return platform.HelixResponse{}, nil
	}
	client := newTestClient(repo, fake, directory, platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret"})
	result, err := client.MigrateLegacyBitsEventsubs(context.Background(), "café-1")
	if err != nil {
		t.Fatalf("migration error = %v", err)
	}
	if !result.CreatedCanonical || result.RemovedLegacyCount != 2 || len(result.Errors) != 0 {
		t.Fatalf("migration result = %+v", result)
	}
	canonical, _ := repo.FindOneLocal(context.Background(), "café-1", CanonicalBitsEventType)
	if canonical == nil {
		t.Fatal("canonical bits document missing")
	}
	if canonical["message"] != "Cheer received" || canonical["enabled"] != false || canonical["delay"] != 10 || canonical["clipEnabled"] != true {
		t.Fatalf("merged canonical = %#v", canonical)
	}
	remainingLegacy, _ := repo.FindLocalByType(context.Background(), "café-1", LegacyBitsEventTypes)
	if len(remainingLegacy) != 0 {
		t.Fatalf("legacy remained: %#v", remainingLegacy)
	}
}

func TestMigrateLegacyBitsUpdatesExistingCanonicalAndIsolatesErrors(t *testing.T) {
	repo := newFakeRepository()
	repo.addDoc(map[string]any{
		"_id": "canonical-existing", "id": "canonical-1", "channelID": "c-1", "type": CanonicalBitsEventType, "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c-1"}, "message": "Canonical custom", "enabled": false,
	})
	repo.addDoc(map[string]any{
		"_id": "legacy-1", "id": "cheer-1", "channelID": "c-1", "type": "channel.cheer", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c-1"}, "message": "Legacy custom",
	})
	repo.addDoc(map[string]any{
		"_id": "legacy-2", "id": "bit-1", "channelID": "c-1", "type": "channel.bit.use", "version": "1",
		"condition": map[string]any{"broadcaster_user_id": "c-1"}, "delay": 10,
	})
	fake := &fakeTwitch{fn: func(_ context.Context, _ platform.TwitchAuth, method, _ string, query url.Values, _ any) (platform.HelixResponse, error) {
		if method == http.MethodDelete {
			if query.Get("id") == "cheer-1" {
				return jsonHelix(400, map[string]any{"error": "Bad Request", "message": "cannot delete"}), nil
			}
			return platform.HelixResponse{Status: 204}, nil
		}
		t.Fatalf("unexpected method %s", method)
		return platform.HelixResponse{}, nil
	}}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c-1": {ID: "c-1", Name: "C", HasPermissions: "true"}}, tokens: map[string]string{"c-1": "token"}}
	client := newTestClient(repo, fake, directory, platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret"})
	result, err := client.MigrateLegacyBitsEventsubs(context.Background(), "c-1")
	if err != nil {
		t.Fatalf("migration error = %v", err)
	}
	if result.CreatedCanonical || result.RemovedLegacyCount != 1 || len(result.Errors) != 1 || result.Errors[0] != "Failed to remove channel.cheer" {
		t.Fatalf("migration result = %+v", result)
	}
	canonical, _ := repo.FindOneLocal(context.Background(), "c-1", CanonicalBitsEventType)
	if canonical["message"] != "Canonical custom" || canonical["enabled"] != false || canonical["delay"] != 10 {
		t.Fatalf("updated canonical = %#v", canonical)
	}
	if !result.HadCanonicalBefore || !result.HadLegacyBefore {
		t.Fatalf("migration flags = %+v", result)
	}
}

func TestSubscribeRejectsInvalidJSON(t *testing.T) {
	repo := newFakeRepository()
	account := &twitch.Account{ID: "c", Name: "C", HasPermissions: "true"}
	directory := &fakeDirectory{accounts: map[string]*twitch.Account{"c": account}, tokens: map[string]string{"c": "token"}}
	fake := &fakeTwitch{fn: func(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
		return platform.HelixResponse{Status: 200, Body: []byte("not json")}, nil
	}}
	client := newTestClient(repo, fake, directory, platform.MapVars{"TWITCH_EVENTSUB_SECRET": "secret"})
	if _, err := client.Subscribe(context.Background(), "c", "channel.follow", "2", map[string]any{}, nil, SubscribeOptions{}); err == nil {
		t.Fatal("invalid JSON must return error")
	}
}
