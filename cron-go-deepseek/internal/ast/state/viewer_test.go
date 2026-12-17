package state

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func helixJSON(status int, body string) platform.HelixResponse {
	return platform.HelixResponse{Status: status, Body: []byte(body)}
}

func TestResolveViewerIDHelixLookup(t *testing.T) {
	twitch := &fakeTwitch{resp: helixJSON(http.StatusOK, `{"data":[{"id":"101","login":"alice"}]}`)}
	st := New(&platform.Env{Twitch: twitch})

	id, found, err := st.ResolveViewerID(context.Background(), "alice")
	if err != nil || !found || id != "101" {
		t.Fatalf("ResolveViewerID = %q, %v, %v", id, found, err)
	}
	calls := twitch.recorded()
	if len(calls) != 1 {
		t.Fatalf("Helix calls = %d", len(calls))
	}
	call := calls[0]
	wantAuth := platform.TwitchAuth{Kind: platform.TwitchAuthApp}
	if call.auth != wantAuth {
		t.Fatalf("Helix auth = %+v", call.auth)
	}
	if call.method != http.MethodGet || call.path != helixUsersPath || call.body != nil {
		t.Fatalf("Helix request = %+v", call)
	}
	if got := call.query.Get("login"); got != "alice" || len(call.query["login"]) != 1 {
		t.Fatalf("Helix login query = %v", call.query)
	}

	twitch.mu.Lock()
	twitch.calls = nil
	twitch.resp = helixJSON(http.StatusOK, `{"data":[{"id":"202","login":"SomeOne"}]}`)
	twitch.mu.Unlock()
	id, found, err = st.ResolveViewerID(context.Background(), "someone")
	if err != nil || !found || id != "202" {
		t.Fatalf("ResolveViewerID(case-insensitive response) = %q, %v, %v", id, found, err)
	}
}

func TestResolveViewerIDInvalidLoginsDoNotCallHelix(t *testing.T) {
	twitch := &fakeTwitch{resp: helixJSON(http.StatusOK, `{"data":[{"id":"101","login":"alice"}]}`)}
	st := New(&platform.Env{Twitch: twitch})
	invalid := []string{
		"", "Alice", "@alice", "alice-bob", "alice.bob", "alice bob",
		strings.Repeat("a", 26), "ñandú", "alice\n",
	}
	for _, login := range invalid {
		id, found, err := st.ResolveViewerID(context.Background(), login)
		if err != nil || found || id != "" {
			t.Fatalf("ResolveViewerID(%q) = %q, %v, %v", login, id, found, err)
		}
	}
	if len(twitch.recorded()) != 0 {
		t.Fatalf("invalid logins called Helix %d times", len(twitch.recorded()))
	}
}

func TestResolveViewerIDResponseValidation(t *testing.T) {
	longID := strings.Repeat("9", 30)
	valid := []struct {
		body  string
		login string
		id    string
	}{
		{body: `{"data":[{"id":"1","login":"a"}]}`, login: "a", id: "1"},
		{body: `{"data":[{"id":"101","login":"alice"}]}`, login: "alice", id: "101"},
		{body: `{"data":[{"id":"101","login":"ALICE"}]}`, login: "alice", id: "101"},
		{body: `{"data":[{"id":"` + longID + `","login":"alice"}]}`, login: "alice", id: longID},
		{body: `{"error":false,"data":[{"id":"101","login":"alice"}]}`, login: "alice", id: "101"},
		{body: `{"data":[{"id":"101","login":"alice"},{"id":"102","login":"bob"}]}`, login: "alice", id: "101"},
	}
	for _, tc := range valid {
		id, found, err := parseTwitchUserLookup([]byte(tc.body), tc.login)
		if err != nil || !found || id != tc.id {
			t.Fatalf("parseTwitchUserLookup(%s, %q) = %q, %v, %v", tc.body, tc.login, id, found, err)
		}
	}

	notFound := []struct {
		body  string
		login string
	}{
		{body: `{"data":[]}`, login: "alice"},
		{body: `{"data":{}}`, login: "alice"},
		{body: `{"data":[{"id":"101","login":"bob"}]}`, login: "alice"},
		{body: `{"data":[{"login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"101"}]}`, login: "alice"},
		{body: `{"data":[{"id":"0","login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"0123","login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"-1","login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"abc","login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"123abc","login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"` + strings.Repeat("1", 31) + `","login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"１２３","login":"alice"}]}`, login: "alice"},
		{body: `{"data":[{"id":"101 ","login":"alice"}]}`, login: "alice"},
	}
	for _, tc := range notFound {
		id, found, err := parseTwitchUserLookup([]byte(tc.body), tc.login)
		if err != nil || found || id != "" {
			t.Fatalf("parseTwitchUserLookup(%s, %q) = %q, %v, %v", tc.body, tc.login, id, found, err)
		}
	}
}

func TestResolveViewerIDFailures(t *testing.T) {
	ctx := context.Background()

	transportErr := errors.New("helix offline")
	twitch := &fakeTwitch{err: transportErr}
	st := New(&platform.Env{Twitch: twitch})
	if id, found, err := st.ResolveViewerID(ctx, "alice"); found || id != "" || !errors.Is(err, transportErr) {
		t.Fatalf("ResolveViewerID(transport error) = %q, %v, %v", id, found, err)
	}

	twitch = &fakeTwitch{resp: helixJSON(http.StatusServiceUnavailable, `{"data":[]}`)}
	st = New(&platform.Env{Twitch: twitch})
	if id, found, err := st.ResolveViewerID(ctx, "alice"); found || id != "" || err == nil || !strings.Contains(err.Error(), "503") {
		t.Fatalf("ResolveViewerID(503) = %q, %v, %v", id, found, err)
	}

	twitch = &fakeTwitch{resp: helixJSON(http.StatusOK, `{"error":"Unauthorized","status":401,"message":"Invalid token"}`)}
	st = New(&platform.Env{Twitch: twitch})
	if _, found, err := st.ResolveViewerID(ctx, "alice"); found || err == nil {
		t.Fatalf("ResolveViewerID(error payload) = %v, %v", found, err)
	}

	for _, body := range []string{``, `{`, `null`, `[]`, `{"data":`} {
		twitch = &fakeTwitch{resp: helixJSON(http.StatusOK, body)}
		st = New(&platform.Env{Twitch: twitch})
		if _, found, err := st.ResolveViewerID(ctx, "alice"); found || err == nil {
			t.Fatalf("ResolveViewerID(malformed %q) = %v, %v", body, found, err)
		}
	}

	twitch = &fakeTwitch{}
	st = New(&platform.Env{Twitch: twitch})
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, found, err := st.ResolveViewerID(canceled, "alice"); found || !errors.Is(err, context.Canceled) {
		t.Fatalf("ResolveViewerID(canceled) = %v, %v", found, err)
	}
	if len(twitch.recorded()) != 0 {
		t.Fatal("canceled lookup called Helix")
	}

	st = New(&platform.Env{})
	if _, found, err := st.ResolveViewerID(ctx, "alice"); found || err == nil {
		t.Fatalf("ResolveViewerID(no Twitch) = %v, %v", found, err)
	}

	twitch = &fakeTwitch{}
	var sawDeadline bool
	twitch.fn = func(callCtx context.Context, _ helixCall) (platform.HelixResponse, error) {
		deadline, ok := callCtx.Deadline()
		if !ok {
			return platform.HelixResponse{}, errors.New("missing deadline")
		}
		remaining := time.Until(deadline)
		sawDeadline = remaining > 0 && remaining <= viewerLookupTimeout
		return platform.HelixResponse{}, context.DeadlineExceeded
	}
	st = New(&platform.Env{Twitch: twitch})
	if id, found, err := st.ResolveViewerID(ctx, "alice"); found || id != "" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ResolveViewerID(timeout) = %q, %v, %v", id, found, err)
	}
	if !sawDeadline {
		t.Fatal("Helix call did not carry the 2.5 s deadline")
	}
}
