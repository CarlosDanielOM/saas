package widgets

import (
	"context"
	"errors"
	"net/url"
	"testing"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type fakeTwitchClient struct {
	responses []platform.HelixResponse
	errs      []error
	calls     int
	auths     []platform.TwitchAuth
	methods   []string
	paths     []string
	queries   []url.Values
}

func (f *fakeTwitchClient) Helix(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	if ctx != nil && ctx.Err() != nil {
		return platform.HelixResponse{}, ctx.Err()
	}
	index := f.calls
	f.calls++
	f.auths = append(f.auths, auth)
	f.methods = append(f.methods, method)
	f.paths = append(f.paths, path)
	copiedQuery := url.Values{}
	for key, values := range query {
		copiedQuery[key] = append([]string{}, values...)
	}
	f.queries = append(f.queries, copiedQuery)
	if index < len(f.errs) && f.errs[index] != nil {
		return platform.HelixResponse{}, f.errs[index]
	}
	if len(f.responses) == 0 {
		return platform.HelixResponse{Status: 200, Body: []byte(`{"data":[]}`)}, nil
	}
	if index >= len(f.responses) {
		return f.responses[len(f.responses)-1], nil
	}
	return f.responses[index], nil
}

func TestTwitchPollProviderErrorsAndUTF8(t *testing.T) {
	ctx := context.Background()
	authErr := &twitch.AuthError{Kind: platform.TwitchAuthStreamer, Status: 403, Message: "Streamer not found ñ😀"}
	source := newTwitchPollSource(&platform.Env{Twitch: &fakeTwitchClient{errs: []error{authErr}}})
	result, err := source.GetPoll(ctx, "123", nil)
	if err != nil {
		t.Fatalf("auth error returned %v", err)
	}
	if !result.Error || result.Status != 403 || result.Type != "permission_error" || result.Message != "Streamer not found ñ😀" {
		t.Fatalf("auth result = %+v", result)
	}

	network := newTwitchPollSource(&platform.Env{Twitch: &fakeTwitchClient{errs: []error{errors.New("dial ñ😀")}}})
	result, err = network.GetPoll(ctx, "123", nil)
	if err != nil {
		t.Fatalf("network error returned %v", err)
	}
	if !result.Error || result.Message != "Internal server error" {
		t.Fatalf("network result = %+v", result)
	}

	client := &fakeTwitchClient{responses: []platform.HelixResponse{{
		Status: 403,
		Body:   []byte(`{"error":"Forbidden","message":"Permiso denegado ñ😀"}`),
	}}}
	source = newTwitchPollSource(&platform.Env{Twitch: client})
	result, err = source.GetPoll(ctx, "123", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Error || result.Status != 403 || result.Type != "Forbidden" || result.Message != "Permiso denegado ñ😀" {
		t.Fatalf("message error result = %+v", result)
	}
	if client.calls != 1 || client.auths[0].Kind != platform.TwitchAuthStreamer || client.auths[0].ChannelID != "123" ||
		client.methods[0] != "GET" || client.paths[0] != "polls" || client.queries[0].Get("broadcaster_id") != "123" || client.queries[0].Get("id") != "" {
		t.Fatalf("helix request = calls=%d auth=%+v method=%s path=%s query=%v", client.calls, client.auths, client.methods, client.paths, client.queries)
	}

	invalid := newTwitchPollSource(&platform.Env{Twitch: &fakeTwitchClient{responses: []platform.HelixResponse{{Status: 200, Body: []byte("{invalid")}}}})
	result, err = invalid.GetPoll(ctx, "123", nil)
	if err != nil || !result.Error || result.Message != "Internal server error" {
		t.Fatalf("invalid json result = %+v err=%v", result, err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := source.GetPoll(canceled, "123", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
}

func TestTwitchPollSelectionAndMultibyteChoices(t *testing.T) {
	body := []byte(`{
		"data": [
			{"id":"poll-1","title":"Vieja","broadcaster_id":"123","broadcaster_login":"canal","status":"TERMINATED","started_at":"2026-12-17T00:00:00Z","duration":"30","choices":[{"id":"c1","title":"Uno","votes":1,"channel_points_votes":2}]},
			{"id":"poll-2","title":"Elige carta ñ😀","broadcaster_id":"123","broadcaster_login":"canal","status":"ACTIVE","started_at":"2026-12-17T01:00:00Z","duration":45,"choices":[{"id":"a","title":"Café ☕","votes":3},{"id":"b","title":"Niño 😀","votes":4,"channel_points_votes":7}]}
		]
	}`)
	client := &fakeTwitchClient{responses: []platform.HelixResponse{{Status: 200, Body: body}}}
	source := newTwitchPollSource(&platform.Env{Twitch: client})
	result, err := source.GetPoll(context.Background(), "123", nil)
	if err != nil || result.Error || result.Data == nil {
		t.Fatalf("active poll = %+v err=%v", result, err)
	}
	data := result.Data
	if data.ID != "poll-2" || data.Title != "Elige carta ñ😀" || data.Status != "ACTIVE" || data.ChannelID != "123" ||
		data.Channel != "canal" || data.StartedAt != "2026-12-17T01:00:00Z" || data.Duration != 45 {
		t.Fatalf("selected poll = %+v", data)
	}
	if len(data.Choices) != 2 || data.Choices[0].Title != "Café ☕" || data.Choices[0].Votes != 3 || data.Choices[0].ChannelPointsVotes != 0 ||
		data.Choices[1].Title != "Niño 😀" || data.Choices[1].Votes != 4 || data.Choices[1].ChannelPointsVotes != 7 {
		t.Fatalf("choices = %+v", data.Choices)
	}

	pollID := "poll-1"
	selected, err := source.GetPoll(context.Background(), "123", &pollID)
	if err != nil || selected.Error || selected.Data == nil {
		t.Fatalf("explicit poll = %+v err=%v", selected, err)
	}
	if selected.Data.ID != "poll-1" || selected.Data.Status != "TERMINATED" {
		t.Fatalf("explicit selection = %+v", selected.Data)
	}
	lastQuery := client.queries[len(client.queries)-1]
	if lastQuery.Get("id") != "poll-1" || lastQuery.Get("broadcaster_id") != "123" {
		t.Fatalf("explicit query = %v", lastQuery)
	}

	emptyID := ""
	selected, err = source.GetPoll(context.Background(), "123", &emptyID)
	if err != nil || selected.Error || selected.Data == nil || selected.Data.ID != "poll-2" {
		t.Fatalf("empty id selection = %+v err=%v", selected, err)
	}
	lastQuery = client.queries[len(client.queries)-1]
	if lastQuery.Get("id") != "" {
		t.Fatalf("empty id leaked into query = %v", lastQuery)
	}

	notFound := newTwitchPollSource(&platform.Env{Twitch: &fakeTwitchClient{responses: []platform.HelixResponse{{Status: 404, Body: []byte(`{"data":[]}`)}}}})
	result, err = notFound.GetPoll(context.Background(), "123", nil)
	if err != nil || !result.Error || result.Message != "Poll not found" || result.Status != 404 || result.Type != "not_found" {
		t.Fatalf("not found = %+v err=%v", result, err)
	}
	empty := newTwitchPollSource(&platform.Env{Twitch: &fakeTwitchClient{responses: []platform.HelixResponse{{Status: 200, Body: []byte(`{"data":[]}`)}}}})
	result, err = empty.GetPoll(context.Background(), "123", nil)
	if err != nil || !result.Error || result.Message != "Poll not found" || result.Type != "not_found" {
		t.Fatalf("empty data = %+v err=%v", result, err)
	}
}
