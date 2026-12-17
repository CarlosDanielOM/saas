package ledger

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

type helixCall struct {
	auth   platform.TwitchAuth
	method string
	path   string
	query  url.Values
	body   any
}

type fakeTwitch struct {
	calls    []helixCall
	response platform.HelixResponse
	err      error
	fn       func(platform.TwitchAuth, string, string, url.Values) (platform.HelixResponse, error)
}

func (f *fakeTwitch) Helix(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any) (platform.HelixResponse, error) {
	copied := url.Values{}
	for key, values := range query {
		copied[key] = append([]string(nil), values...)
	}
	f.calls = append(f.calls, helixCall{auth: auth, method: method, path: path, query: copied, body: body})
	if f.fn != nil {
		return f.fn(auth, method, path, copied)
	}
	return f.response, f.err
}

func TestTwitchFetcherFollowersSuccessAndQuery(t *testing.T) {
	twitch := &fakeTwitch{response: platform.HelixResponse{
		Status: 200,
		Header: http.Header{},
		Body:   []byte(`{"data":[{"user_id":"42","user_login":"  ñandú  ","user_name":"Nombre 世界","followed_at":"2026-01-02T03:04:05Z"}],"total":1,"pagination":{"cursor":"next-ñ"},"extra":true}`),
	}}
	fetcher := &TwitchFetcher{Twitch: twitch}
	page := fetcher.FetchFollowersPage(context.Background(), " ch-1 ", "cur-1")
	if page.Error || page.Message != msgFollowersPageDone || page.Total != 1 || page.NextCursor != "next-ñ" || len(page.Followers) != 1 {
		t.Fatalf("page = %+v", page)
	}
	if itemString(page.Followers[0], "user_id") != "42" || itemString(page.Followers[0], "user_login") != "ñandú" {
		t.Fatalf("item = %+v", page.Followers[0])
	}
	if len(twitch.calls) != 1 {
		t.Fatalf("calls = %d", len(twitch.calls))
	}
	call := twitch.calls[0]
	if call.method != http.MethodGet || call.path != "channels/followers" || call.body != nil {
		t.Fatalf("call = %+v", call)
	}
	if call.auth != (platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: " ch-1 "}) {
		t.Fatalf("auth = %+v", call.auth)
	}
	if call.query.Get("broadcaster_id") != " ch-1 " || call.query.Get("first") != "100" || call.query.Get("after") != "cur-1" {
		t.Fatalf("query = %v", call.query)
	}
	// Empty cursor omits after and non-array data yields an empty page.
	twitch.response.Body = []byte(`{"data":"bad","total":"7","pagination":{"cursor":""}}`)
	empty := fetcher.FetchFollowersPage(context.Background(), "ch", "")
	if empty.Error || len(empty.Followers) != 0 || empty.Total != 0 || empty.NextCursor != "" {
		t.Fatalf("empty page = %+v", empty)
	}
	if twitch.calls[1].query.Has("after") {
		t.Fatalf("empty cursor sent after: %v", twitch.calls[1].query)
	}
}

type fakeTwitchOptions struct {
	fakeTwitch
	options []twitch.HelixOptions
}

func (f *fakeTwitchOptions) HelixWithOptions(_ context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options twitch.HelixOptions) (platform.HelixResponse, error) {
	f.calls = append(f.calls, helixCall{auth: auth, method: method, path: path, query: query, body: body})
	f.options = append(f.options, options)
	return f.response, f.err
}

func TestTwitchFetcherUsesHelixOptionsWhenAvailable(t *testing.T) {
	twitchClient := &fakeTwitchOptions{fakeTwitch: fakeTwitch{response: platform.HelixResponse{
		Status: 200,
		Body:   []byte(`{"data":[],"total":0}`),
	}}}
	fetcher := &TwitchFetcher{Twitch: twitchClient}
	if page := fetcher.FetchFollowersPage(context.Background(), "ch", "cur-1"); page.Error {
		t.Fatalf("page = %+v", page)
	}
	if page := fetcher.FetchFollowedPage(context.Background(), "ch", ""); page.Error {
		t.Fatalf("page = %+v", page)
	}
	if len(twitchClient.options) != 2 {
		t.Fatalf("options = %d", len(twitchClient.options))
	}
	first := twitchClient.options[0]
	if first.Worker != "follow_ledger" || first.Operation != "fetch_followers_page" ||
		first.RequestMethod != http.MethodGet || first.Context["cursor"] != "cur-1" {
		t.Fatalf("first options = %+v", first)
	}
	second := twitchClient.options[1]
	if second.Worker != "follow_ledger" || second.Operation != "fetch_followed_page" ||
		second.Context["cursor"] != nil {
		t.Fatalf("second options = %+v", second)
	}
}

func TestTwitchFetcherFollowedSuccessAndQuery(t *testing.T) {
	twitch := &fakeTwitch{response: platform.HelixResponse{
		Status: 200,
		Body:   []byte(`{"data":[{"broadcaster_id":"9","broadcaster_login":"canal","broadcaster_name":"Canal ñ","followed_at":"2026-01-02T03:04:05Z"}],"total":2,"pagination":{"cursor":"n2"}}`),
	}}
	page := (&TwitchFetcher{Twitch: twitch}).FetchFollowedPage(context.Background(), "ch-2", "")
	if page.Error || page.Message != msgFollowedPageDone || page.Total != 2 || page.NextCursor != "n2" || len(page.Followed) != 1 {
		t.Fatalf("page = %+v", page)
	}
	call := twitch.calls[0]
	if call.path != "channels/followed" || call.query.Get("user_id") != "ch-2" || call.query.Get("first") != "100" {
		t.Fatalf("call = %+v", call)
	}
	if call.query.Has("after") {
		t.Fatalf("unexpected after: %v", call.query)
	}
}

func TestTwitchFetcherProviderErrors(t *testing.T) {
	t.Run("non-2xx payload error uses payload message and status", func(t *testing.T) {
		twitch := &fakeTwitch{response: platform.HelixResponse{
			Status: 401,
			Body:   []byte(`{"error":true,"status":403,"message":"Invalid OAuth token"}`),
		}}
		page := (&TwitchFetcher{Twitch: twitch}).FetchFollowersPage(context.Background(), "ch", "")
		if !page.Error || page.Message != "Invalid OAuth token" || page.Status != 403 || len(page.Followers) != 0 {
			t.Fatalf("page = %+v", page)
		}
	})
	t.Run("payload error on 200 without message uses channel fallback", func(t *testing.T) {
		twitch := &fakeTwitch{response: platform.HelixResponse{
			Status: 200,
			Body:   []byte(`{"error":true}`),
		}}
		page := (&TwitchFetcher{Twitch: twitch}).FetchFollowedPage(context.Background(), "ch-ñ", "")
		want := "Failed to fetch channels followed by ch-ñ"
		if !page.Error || page.Message != want || page.Status != 200 || len(page.Followed) != 0 {
			t.Fatalf("page = %+v", page)
		}
	})
	t.Run("non-2xx without error flag uses status fallback", func(t *testing.T) {
		twitch := &fakeTwitch{response: platform.HelixResponse{Status: 503, Body: []byte(`{}`)}}
		page := (&TwitchFetcher{Twitch: twitch}).FetchFollowersPage(context.Background(), "ch", "")
		if !page.Error || page.Message != "Failed to fetch followers for ch" || page.Status != 503 {
			t.Fatalf("page = %+v", page)
		}
	})
	t.Run("transport error", func(t *testing.T) {
		twitch := &fakeTwitch{err: errors.New("dial failed")}
		page := (&TwitchFetcher{Twitch: twitch}).FetchFollowersPage(context.Background(), "ch", "")
		if !page.Error || page.Message != "dial failed" || page.Status != 0 {
			t.Fatalf("page = %+v", page)
		}
	})
	t.Run("malformed json does not leak body", func(t *testing.T) {
		body := strings.Repeat("ñ", 900)
		twitch := &fakeTwitch{response: platform.HelixResponse{Status: 200, Body: []byte("secret-token-" + body)}}
		page := (&TwitchFetcher{Twitch: twitch}).FetchFollowersPage(context.Background(), "ch", "")
		if !page.Error || page.Message == "" || strings.Contains(page.Message, "secret-token-ññ") {
			t.Fatalf("page = %+v", page)
		}
		if len(page.Message) > 1024 || !utf8.ValidString(page.Message) {
			t.Fatalf("unsafe message length=%d valid=%v", len(page.Message), utf8.ValidString(page.Message))
		}
	})
	t.Run("long provider message is bounded valid utf8", func(t *testing.T) {
		long := strings.Repeat("世界", 1000)
		body := []byte(`{"error":true,"message":"` + long + `"}`)
		twitch := &fakeTwitch{response: platform.HelixResponse{Status: 429, Body: body}}
		page := (&TwitchFetcher{Twitch: twitch}).FetchFollowersPage(context.Background(), "ch", "")
		if !page.Error || len(page.Message) > 1024 || !utf8.ValidString(page.Message) || !strings.HasPrefix(long, page.Message) {
			t.Fatalf("page error=%v len=%d valid=%v", page.Error, len(page.Message), utf8.ValidString(page.Message))
		}
	})
	t.Run("null body and array body", func(t *testing.T) {
		twitch := &fakeTwitch{response: platform.HelixResponse{Status: 200, Body: []byte("null")}}
		page := (&TwitchFetcher{Twitch: twitch}).FetchFollowersPage(context.Background(), "ch", "")
		if !page.Error || page.Message != "Invalid Twitch response" {
			t.Fatalf("null page = %+v", page)
		}
		twitch.response.Body = []byte(`[]`)
		page = (&TwitchFetcher{Twitch: twitch}).FetchFollowersPage(context.Background(), "ch", "")
		if page.Error || len(page.Followers) != 0 || page.Total != 0 {
			t.Fatalf("array page = %+v", page)
		}
	})
	t.Run("nil client", func(t *testing.T) {
		page := (&TwitchFetcher{}).FetchFollowersPage(context.Background(), "ch", "")
		if !page.Error || page.Message != "Twitch client is not configured" {
			t.Fatalf("page = %+v", page)
		}
		page2 := (*TwitchFetcher)(nil).FetchFollowedPage(context.Background(), "ch", "")
		if !page2.Error || page2.Message != "Twitch client is not configured" {
			t.Fatalf("nil fetcher page = %+v", page2)
		}
	})
}
