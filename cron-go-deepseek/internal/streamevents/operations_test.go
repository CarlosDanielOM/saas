package streamevents

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/platform"
)

func TestAuthSkipReasonFromDocument(t *testing.T) {
	document := bson.M{"accounts": bson.A{
		bson.M{"type": "kick", "id": "canal-ñ😀", "actived": false},
		bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": true, "has_permissions": true},
	}}
	reason, skip, err := authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || skip || reason != "" {
		t.Fatalf("active account reason=%q skip=%v err=%v", reason, skip, err)
	}

	document = bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": false}}}
	reason, skip, err = authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || !skip || reason != "account_deactivated" {
		t.Fatalf("deactivated reason=%q skip=%v err=%v", reason, skip, err)
	}

	document = bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": true, "has_permissions": false}}}
	reason, skip, err = authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || !skip || reason != "permissions_disabled" {
		t.Fatalf("permissions reason=%q skip=%v err=%v", reason, skip, err)
	}

	// Non-boolean flags are not treated as explicit false (strict === false).
	document = bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": "canal-ñ😀", "actived": "false", "has_permissions": nil}}}
	reason, skip, err = authSkipReasonFromDocument(document, "canal-ñ😀")
	if err != nil || skip || reason != "" {
		t.Fatalf("non-boolean flags reason=%q skip=%v err=%v", reason, skip, err)
	}

	for _, missing := range []bson.M{
		nil,
		{},
		{"accounts": bson.A{bson.M{"type": "twitch", "id": "otro"}}},
	} {
		if _, _, err := authSkipReasonFromDocument(missing, "canal-ñ😀"); err == nil ||
			err.Error() != "Twitch account canal-ñ😀 not found" {
			t.Fatalf("missing account err = %v", err)
		}
	}
}

func TestFetchEditorsWith401RetryRefreshUnavailable(t *testing.T) {
	ctx := context.Background()
	initial := map[string]string{"Authorization": "Bearer old-token"}
	calls := 0
	response, unavailable, err := fetchEditorsWith401Retry(ctx, initial,
		func(context.Context, string) (map[string]string, error) {
			return map[string]string{"Authorization": "Bearer old-token"}, nil
		},
		func(context.Context, map[string]string) (editorHTTPResponse, error) {
			calls++
			return editorHTTPResponse{status: 401, body: []byte(`{"message":"unauthorized"}`)}, nil
		},
		func(context.Context, time.Duration) error {
			t.Fatal("sleep must not run when refresh is unavailable")
			return nil
		},
		nil)
	if err != nil || !unavailable || response.status != 401 || calls != 1 {
		t.Fatalf("response=%+v unavailable=%v err=%v calls=%d", response, unavailable, err, calls)
	}

	// Refresh hook error also maps to refreshUnavailable.
	calls = 0
	response, unavailable, err = fetchEditorsWith401Retry(ctx, initial,
		func(context.Context, string) (map[string]string, error) {
			return nil, errors.New("refresh lock timeout ñ")
		},
		func(context.Context, map[string]string) (editorHTTPResponse, error) {
			calls++
			return editorHTTPResponse{status: 401}, nil
		},
		func(context.Context, time.Duration) error { return nil },
		nil)
	if err != nil || !unavailable || response.status != 401 || calls != 1 {
		t.Fatalf("refresh error response=%+v unavailable=%v err=%v calls=%d", response, unavailable, err, calls)
	}
}

func TestFetchEditorsWith401RetryRefreshesAndRetries(t *testing.T) {
	ctx := context.Background()
	initial := map[string]string{"Authorization": "Bearer old-token"}
	var rejectedTokens []string
	requests := 0
	var sleeps []time.Duration
	response, unavailable, err := fetchEditorsWith401Retry(ctx, initial,
		func(_ context.Context, rejected string) (map[string]string, error) {
			rejectedTokens = append(rejectedTokens, rejected)
			return map[string]string{"Authorization": "Bearer new-token"}, nil
		},
		func(_ context.Context, header map[string]string) (editorHTTPResponse, error) {
			requests++
			if header["Authorization"] == "Bearer old-token" {
				return editorHTTPResponse{status: 401}, nil
			}
			return editorHTTPResponse{status: 200, body: []byte(`{"data":[]}`)}, nil
		},
		func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		nil)
	if err != nil || unavailable || response.status != 200 || requests != 2 {
		t.Fatalf("response=%+v unavailable=%v err=%v requests=%d", response, unavailable, err, requests)
	}
	if len(rejectedTokens) != 1 || rejectedTokens[0] != "old-token" {
		t.Fatalf("rejected tokens = %#v", rejectedTokens)
	}
	if len(sleeps) != 1 || sleeps[0] != time.Second {
		t.Fatalf("sleeps = %#v", sleeps)
	}
}

func TestFetchEditorsWith401RetryExhaustsAndPropagatesTransportError(t *testing.T) {
	ctx := context.Background()
	initial := map[string]string{"Authorization": "Bearer token-0"}
	refreshCount := 0
	requests := 0
	var sleeps []time.Duration
	response, unavailable, err := fetchEditorsWith401Retry(ctx, initial,
		func(_ context.Context, rejected string) (map[string]string, error) {
			refreshCount++
			return map[string]string{"Authorization": "Bearer token-" + string(rune('0'+refreshCount))}, nil
		},
		func(_ context.Context, header map[string]string) (editorHTTPResponse, error) {
			requests++
			return editorHTTPResponse{status: 401}, nil
		},
		func(_ context.Context, d time.Duration) error {
			sleeps = append(sleeps, d)
			return nil
		},
		nil)
	if err != nil || unavailable || response.status != 401 || refreshCount != 3 || requests != 4 {
		t.Fatalf("response=%+v unavailable=%v err=%v refresh=%d requests=%d", response, unavailable, err, refreshCount, requests)
	}
	if len(sleeps) != 3 || sleeps[0] != time.Second || sleeps[1] != 3*time.Second || sleeps[2] != 5*time.Second {
		t.Fatalf("sleeps = %#v", sleeps)
	}

	transportErr := errors.New("socket down 😀")
	_, _, err = fetchEditorsWith401Retry(ctx, initial,
		func(context.Context, string) (map[string]string, error) { return initial, nil },
		func(context.Context, map[string]string) (editorHTTPResponse, error) {
			return editorHTTPResponse{}, transportErr
		},
		func(context.Context, time.Duration) error { return nil },
		nil)
	if !errors.Is(err, transportErr) {
		t.Fatalf("transport err = %v", err)
	}
}

func TestOperationsBackendGetChannelEditorsProviderResults(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		response platform.HelixResponse
		err      error
		wantErr  bool
		wantType string
		wantMsg  string
	}{
		{
			name:     "authorization required keeps UTF-8 message",
			response: platform.HelixResponse{Status: http.StatusUnauthorized, Body: []byte(`{"message":"No autorizado ñ😀"}`)},
			wantErr:  true,
			wantType: "auth_required",
			wantMsg:  "No autorizado ñ😀",
		},
		{
			name:     "provider transient error",
			response: platform.HelixResponse{Status: http.StatusServiceUnavailable, Body: []byte(`{"message":"proveedor caído 日本"}`)},
			wantErr:  true,
			wantType: "transient",
			wantMsg:  "proveedor caído 日本",
		},
		{
			name:     "malformed success body",
			response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{`)},
			wantErr:  true,
			wantType: "transient",
			wantMsg:  "Internal server error",
		},
		{
			name:     "transport error",
			err:      errors.New("socket down ñ"),
			wantErr:  true,
			wantType: "transient",
			wantMsg:  "socket down ñ",
		},
		{
			name:     "empty editors",
			response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[]}`)},
		},
		{
			name:     "multibyte editors without cache",
			response: platform.HelixResponse{Status: http.StatusOK, Body: []byte(`{"data":[{"user_id":"1","user_name":"Ñandú😀"}]}`)},
		},
	}
	for _, tc := range cases {
		fake := &fakeTwitch{response: tc.response, err: tc.err}
		ops := &operationsBackend{env: &platform.Env{Twitch: fake}}
		result, err := ops.GetChannelEditors(ctx, "canal-ñ😀", false)
		if err != nil {
			t.Fatalf("%s: unexpected error %v", tc.name, err)
		}
		if result.Error != tc.wantErr || result.Type != tc.wantType || result.Message != tc.wantMsg {
			t.Fatalf("%s: result = %+v", tc.name, result)
		}
		if len(fake.calls) != 1 {
			t.Fatalf("%s: calls = %d", tc.name, len(fake.calls))
		}
		call := fake.calls[0]
		if call.auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: "canal-ñ😀"}) ||
			call.method != http.MethodGet || call.path != "channels/editors" ||
			call.query.Get("broadcaster_id") != "canal-ñ😀" {
			t.Fatalf("%s: call = %#v", tc.name, call)
		}
	}
}

func TestOperationsBackendGetChannelEditorsNilTwitch(t *testing.T) {
	ops := &operationsBackend{env: &platform.Env{}}
	result, err := ops.GetChannelEditors(context.Background(), "channel-1", false)
	if err != nil || !result.Error || result.Type != "transient" {
		t.Fatalf("result = %+v err = %v", result, err)
	}
}

func TestStripBearerToken(t *testing.T) {
	cases := map[string]string{
		"Bearer old":   "old",
		"bearer  old ": "old",
		"old":          "old",
		"":             "",
	}
	for input, want := range cases {
		if got := stripBearerToken(input); got != want {
			t.Fatalf("stripBearerToken(%q) = %q, want %q", input, got, want)
		}
	}
}
