package timers

import (
	"context"
	"errors"
	"math"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

type fakeAvailabilityCache struct {
	deleted []string
	err     error
}

func (c *fakeAvailabilityCache) Del(_ context.Context, key string) error {
	c.deleted = append(c.deleted, key)
	return c.err
}

type availabilityHelixCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type fakeAvailabilityTwitch struct {
	calls   []availabilityHelixCall
	handler func(ctx context.Context, call availabilityHelixCall) (platform.HelixResponse, error)
}

func (f *fakeAvailabilityTwitch) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	call := availabilityHelixCall{auth: auth, method: method, path: path, query: query, body: body}
	f.calls = append(f.calls, call)
	if f.handler != nil {
		return f.handler(ctx, call)
	}
	return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"is_enabled":false}]}`)}, nil
}

func TestAvailabilityExactPatternEscapesAndIsCaseInsensitive(t *testing.T) {
	value := `a.b[c](d)+?^$*|\ñ😀`
	pattern := availabilityExactPattern(value)
	if !strings.HasPrefix(pattern, "^") || !strings.HasSuffix(pattern, "$") {
		t.Fatalf("pattern = %q", pattern)
	}
	compiled, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		t.Fatalf("compile pattern: %v", err)
	}
	if !compiled.MatchString(strings.ToUpper(value)) {
		t.Fatalf("pattern %q did not match uppercase value", pattern)
	}
	if compiled.MatchString(value+"x") || compiled.MatchString("x"+value) {
		t.Fatalf("pattern %q was not anchored", pattern)
	}
}

func TestAvailabilityCommandSyncDeletesExactCacheKey(t *testing.T) {
	cache := &fakeAvailabilityCache{}
	adapter := &mongoAvailabilityAdapter{
		kind:         "command",
		enabledField: "enabled",
		cache: func(context.Context) (availabilityCache, error) {
			return cache, nil
		},
	}
	document := &AvailabilityDocument{ChannelID: "canal-ñ😀", Cmd: "cmd😀"}
	if err := adapter.Sync(context.Background(), document); err != nil {
		t.Fatalf("command Sync error = %v", err)
	}
	if !reflect.DeepEqual(cache.deleted, []string{"canal-ñ😀:commands:cmd😀"}) {
		t.Fatalf("deleted keys = %v", cache.deleted)
	}
	cacheErr := errors.New("cache ñ")
	cache.err = cacheErr
	if err := adapter.Sync(context.Background(), document); !errors.Is(err, cacheErr) {
		t.Fatalf("cache error = %v", err)
	}
	if err := (&mongoAvailabilityAdapter{kind: "command"}).Sync(context.Background(), document); err == nil {
		t.Fatal("missing cache did not error")
	}
	if err := (&mongoAvailabilityAdapter{kind: "command", cache: func(context.Context) (availabilityCache, error) {
		return nil, errors.New("cache client")
	}}).Sync(context.Background(), document); err == nil || err.Error() != "cache client" {
		t.Fatalf("cache provider error = %v", err)
	}
}

func TestAvailabilityRedemptionSyncProviderErrors(t *testing.T) {
	document := &AvailabilityDocument{
		ChannelID:  "canal-ñ😀",
		RewardID:   "recompensa😀",
		CreatedFor: "twitch",
		Enabled:    false,
	}
	t.Run("success and request contract", func(t *testing.T) {
		twitch := &fakeAvailabilityTwitch{}
		adapter := &mongoAvailabilityAdapter{kind: "redemption", enabledField: "isEnabled", twitch: twitch}
		if err := adapter.Sync(context.Background(), document); err != nil {
			t.Fatalf("Sync error = %v", err)
		}
		if len(twitch.calls) != 1 {
			t.Fatalf("calls = %d", len(twitch.calls))
		}
		call := twitch.calls[0]
		if call.auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: "canal-ñ😀"}) {
			t.Fatalf("auth = %+v", call.auth)
		}
		if call.method != "PATCH" || call.path != "channel_points/custom_rewards" {
			t.Fatalf("request = %s %s", call.method, call.path)
		}
		if call.query.Get("broadcaster_id") != "canal-ñ😀" || call.query.Get("id") != "recompensa😀" {
			t.Fatalf("query = %v", call.query)
		}
		if !reflect.DeepEqual(call.body, map[string]any{"is_enabled": false}) {
			t.Fatalf("body = %#v", call.body)
		}
	})

	t.Run("provider failures", func(t *testing.T) {
		cases := []struct {
			name     string
			response platform.HelixResponse
			err      error
			want     string
		}{
			{"http 503 message", platform.HelixResponse{Status: 503, Body: []byte(`{"error":"Unavailable","message":"Fixture Twitch failure"}`)}, nil, "Fixture Twitch failure"},
			{"http 400 no message", platform.HelixResponse{Status: 400, Body: []byte(`{"error":"bad"}`)}, nil, "Twitch rejected the reward update"},
			{"200 with error", platform.HelixResponse{Status: 200, Body: []byte(`{"error":"x","message":"rechazado"}`)}, nil, "rechazado"},
			{"unconfirmed state", platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"is_enabled":true}]}`)}, nil, "Twitch did not confirm the reward state"},
			{"missing data", platform.HelixResponse{Status: 200, Body: []byte(`{"data":[]}`)}, nil, "Twitch did not confirm the reward state"},
			{"null is_enabled", platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"is_enabled":null}]}`)}, nil, "Twitch did not confirm the reward state"},
			{"invalid json", platform.HelixResponse{Status: 200, Body: []byte(`not json`)}, nil, "invalid character"},
			{"transport error", platform.HelixResponse{}, errors.New("red caída ñ😀"), "red caída ñ😀"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				twitch := &fakeAvailabilityTwitch{handler: func(ctx context.Context, call availabilityHelixCall) (platform.HelixResponse, error) {
					if _, ok := ctx.Deadline(); !ok {
						t.Error("Helix call missing deadline")
					}
					if tc.err != nil {
						return platform.HelixResponse{}, tc.err
					}
					return tc.response, nil
				}}
				adapter := &mongoAvailabilityAdapter{kind: "redemption", enabledField: "isEnabled", twitch: twitch}
				err := adapter.Sync(context.Background(), document)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want substring %q", err, tc.want)
				}
			})
		}
	})

	t.Run("validation and timeout", func(t *testing.T) {
		nonTwitch := *document
		nonTwitch.CreatedFor = "kick"
		adapter := &mongoAvailabilityAdapter{kind: "redemption", enabledField: "isEnabled", twitch: &fakeAvailabilityTwitch{}}
		if err := adapter.Sync(context.Background(), &nonTwitch); err == nil || err.Error() != "Only Twitch redemptions are supported" {
			t.Fatalf("non-twitch error = %v", err)
		}
		noTwitch := &mongoAvailabilityAdapter{kind: "redemption", enabledField: "isEnabled"}
		if err := noTwitch.Sync(context.Background(), document); err == nil || err.Error() != "Twitch streamer header unavailable" {
			t.Fatalf("missing twitch error = %v", err)
		}
		deadlineSeen := false
		twitch := &fakeAvailabilityTwitch{handler: func(ctx context.Context, call availabilityHelixCall) (platform.HelixResponse, error) {
			deadline, ok := ctx.Deadline()
			if ok {
				remaining := time.Until(deadline)
				deadlineSeen = remaining > 0 && remaining <= availabilityRewardTimeout
			}
			return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[{"is_enabled":false}]}`)}, nil
		}}
		adapter = &mongoAvailabilityAdapter{kind: "redemption", enabledField: "isEnabled", twitch: twitch}
		if err := adapter.Sync(context.Background(), document); err != nil {
			t.Fatalf("timeout Sync error = %v", err)
		}
		if !deadlineSeen {
			t.Fatal("Helix deadline was not the 15 s request timeout")
		}
	})
}

func TestAvailabilityDocumentAndStateParsing(t *testing.T) {
	restoreAt := time.Date(2026, 12, 17, 12, 1, 0, 0, time.UTC)
	nextAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	adapter := &mongoAvailabilityAdapter{kind: "command", enabledField: "enabled"}
	raw := bson.M{
		"_id":       bson.NewObjectID(),
		"channelID": "canal-ñ😀",
		"cmd":       "hidratación😀",
		"enabled":   true,
		"availability": bson.M{
			"token":           "token-ñ😀",
			"previousEnabled": true,
			"restoreAt":       restoreAt,
			"pending":         false,
			"nextAt":          nextAt,
		},
	}
	document := adapter.documentFromRaw(raw)
	if document.IDString != raw["_id"].(bson.ObjectID).Hex() {
		t.Fatalf("IDString = %q", document.IDString)
	}
	if document.ChannelID != "canal-ñ😀" || document.Cmd != "hidratación😀" || !document.Enabled {
		t.Fatalf("document = %+v", document)
	}
	if document.Availability == nil {
		t.Fatal("availability missing")
	}
	state := document.Availability
	if state.Token != "token-ñ😀" || !state.TokenPresent || !state.PreviousEnabled || state.Pending {
		t.Fatalf("state = %+v", state)
	}
	if state.RestoreAt == nil || !state.RestoreAt.Equal(restoreAt) || !state.NextAt.Equal(nextAt) {
		t.Fatalf("state times = %+v", state)
	}
	rawWithoutToken := bson.M{
		"_id": "plain-id",
		"availability": bson.M{
			"previousEnabled": false,
			"pending":         true,
			"nextAt":          nextAt,
		},
	}
	document = adapter.documentFromRaw(rawWithoutToken)
	if document.IDString != "plain-id" || document.Availability == nil || document.Availability.TokenPresent {
		t.Fatalf("document without token = %+v availability=%+v", document, document.Availability)
	}
	if document.Availability.RestoreAt != nil {
		t.Fatalf("missing restoreAt parsed as %v", document.Availability.RestoreAt)
	}
	if document.Enabled {
		t.Fatal("missing enabled must be false")
	}
	if got := availabilityIDString(nil); got != "" {
		t.Fatalf("nil ID = %q", got)
	}
	if got := availabilityIDString(42.0); got != "42" {
		t.Fatalf("numeric ID = %q", got)
	}
	hexID := "0123456789abcdef01234567"
	if objectID, ok := availabilityIDFilter(hexID).(bson.ObjectID); !ok || objectID.Hex() != hexID {
		t.Fatalf("ObjectID filter = %#v", availabilityIDFilter(hexID))
	}
	if value, ok := availabilityIDFilter("plain-id").(string); !ok || value != "plain-id" {
		t.Fatalf("string filter = %#v", availabilityIDFilter("plain-id"))
	}
}

func TestAvailabilityStateBSONShape(t *testing.T) {
	restoreAt := time.Date(2026, 12, 17, 12, 1, 0, 0, time.UTC)
	nextAt := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	state := AvailabilityState{
		Token:           "token-ñ😀",
		TokenPresent:    true,
		PreviousEnabled: true,
		RestoreAt:       &restoreAt,
		Pending:         true,
		NextAt:          nextAt,
	}
	encoded := availabilityStateBSON(state)
	if encoded["token"] != "token-ñ😀" || encoded["previousEnabled"] != true || encoded["pending"] != true {
		t.Fatalf("encoded = %#v", encoded)
	}
	if value, ok := encoded["restoreAt"].(time.Time); !ok || !value.Equal(restoreAt) {
		t.Fatalf("restoreAt = %#v", encoded["restoreAt"])
	}
	if value, ok := encoded["nextAt"].(time.Time); !ok || !value.Equal(nextAt) {
		t.Fatalf("nextAt = %#v", encoded["nextAt"])
	}
	state.RestoreAt = nil
	encoded = availabilityStateBSON(state)
	if encoded["restoreAt"] != nil {
		t.Fatalf("nil restoreAt = %#v", encoded["restoreAt"])
	}
	parsed := parseAvailabilityState(encoded)
	if !parsed.TokenPresent || parsed.RestoreAt != nil || parsed.Token != "token-ñ😀" {
		t.Fatalf("parsed = %+v", parsed)
	}
	dateValue := bson.DateTime(restoreAt.UnixMilli())
	parsedDate := optionalAvailabilityTime(dateValue)
	if parsedDate == nil || !parsedDate.Equal(restoreAt) {
		t.Fatalf("bson date parse = %v", parsedDate)
	}
	if optionalAvailabilityTime(math.NaN()) != nil {
		t.Fatal("invalid time should be nil")
	}
}
