package activity

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"dimacron/internal/activity/fakes"
	"dimacron/internal/twitch"
)

type fakeHelix struct {
	headerErr error
}

func (f fakeHelix) AppHeaders(context.Context) (http.Header, error) {
	if f.headerErr != nil {
		return nil, f.headerErr
	}
	return http.Header{"Client-Id": {"client"}, "Authorization": {"Bearer token"}}, nil
}

func (fakeHelix) HelixURL(endpoint, rawQuery string) string {
	return "https://helix.test/" + endpoint + "?" + rawQuery
}

func emoteEnv(respond func(*http.Request) (*http.Response, error)) (*fakes.HTTP, *fakes.Log) {
	return &fakes.HTTP{Respond: respond}, &fakes.Log{}
}

func TestAppHelixAdapter(t *testing.T) {
	env := fakes.Env(nil, fakes.NewClock(time.Unix(0, 0)), nil, &fakes.Log{}, nil)
	helix := AppHelix(twitch.New(env))
	const query = "id=2&name=%E9%85%8D%E4%BF%A1&id=1"
	if got := helix.HelixURL("/chat/emotes", query); got != twitch.HelixBaseURL+"/chat/emotes?"+query {
		t.Fatalf("raw query changed: %q", got)
	}
	// The offline environment has no token store.
	headers, err := helix.AppHeaders(t.Context())
	var auth *twitch.AuthError
	if headers != nil || !errors.As(err, &auth) || auth.Role != twitch.RoleApp {
		t.Fatalf("expected app credential failure without headers, got %v", err)
	}
}

func TestFetchCatalogKeepsMultibyteNamesBounded(t *testing.T) {
	client, log := emoteEnv(func(*http.Request) (*http.Response, error) {
		return fakes.Response(200, `{"data":[{"id":"emotesv2_abc","name":"ñandú😀"},{"id":"25","name":"`+
			"界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界界"+`"}]}`), nil
	})
	env := fakes.Env(nil, fakes.NewClock(time.Unix(0, 0)), client, log, nil)
	emotes, err := fetchCatalog(context.Background(), env, fakeHelix{}, "123")
	if err != nil {
		t.Fatalf("fetchCatalog: %v", err)
	}
	if len(emotes) != 2 || emotes[0].Name != "ñandú😀" {
		t.Fatalf("emotes = %#v", emotes)
	}
	if got := []rune(emotes[1].Name); len(got) != 64 {
		t.Errorf("long name kept %d code points, want 64", len(got))
	}
	reqs := client.Requests()
	if len(reqs) != 1 || reqs[0].URL.String() != "https://helix.test/chat/emotes?broadcaster_id=123" {
		t.Fatalf("requests = %v", reqs)
	}
	if reqs[0].Header.Get("Authorization") != "Bearer token" {
		t.Error("app header not sent")
	}
}

func TestFetchCatalogProviderFailures(t *testing.T) {
	cases := map[string]*http.Response{
		"server error":  fakes.Response(500, `{"error":"Internal Server Error","status":500}`),
		"not json":      fakes.Response(200, `<html>bad gateway</html>`),
		"json array":    fakes.Response(200, `[]`),
		"missing data":  fakes.Response(200, `{"pagination":{}}`),
		"bad emote id":  fakes.Response(200, `{"data":[{"id":"../x","name":"a"}]}`),
		"name not text": fakes.Response(200, `{"data":[{"id":"1","name":5}]}`),
	}
	for name, response := range cases {
		client, log := emoteEnv(func(*http.Request) (*http.Response, error) { return response, nil })
		env := fakes.Env(nil, fakes.NewClock(time.Unix(0, 0)), client, log, nil)
		if _, err := fetchCatalog(context.Background(), env, fakeHelix{}, "1"); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}

	transport := errors.New("dial tcp: connection refused")
	client, log := emoteEnv(func(*http.Request) (*http.Response, error) { return nil, transport })
	env := fakes.Env(nil, fakes.NewClock(time.Unix(0, 0)), client, log, nil)
	if _, err := fetchCatalog(context.Background(), env, fakeHelix{}, "1"); !errors.Is(err, transport) {
		t.Errorf("transport error = %v", err)
	}

	// No app token: nothing is sent.
	client, log = emoteEnv(func(*http.Request) (*http.Response, error) { t.Fatal("request without a token"); return nil, nil })
	env = fakes.Env(nil, fakes.NewClock(time.Unix(0, 0)), client, log, nil)
	if _, err := fetchCatalog(context.Background(), env, fakeHelix{headerErr: errors.New("no token")}, "1"); err == nil {
		t.Error("expected token failure")
	}
}

func TestLeaseLostOnRejectedOrFailedRenewal(t *testing.T) {
	for name, renew := range map[string]func(context.Context) (bool, error){
		"taken":  func(context.Context) (bool, error) { return false, nil },
		"failed": func(context.Context) (bool, error) { return false, errors.New("store down") },
	} {
		clock := fakes.NewClock(time.Unix(0, 0))
		env := fakes.Env(nil, clock, nil, &fakes.Log{}, nil)
		calls := make(chan struct{}, 4)
		lease := NewLease(context.Background(), env, 10*time.Second, func(ctx context.Context) (bool, error) {
			calls <- struct{}{}
			return renew(ctx)
		})
		clock.Ticks <- time.Unix(10, 0)
		<-calls
		lease.Stop()
		if !lease.Lost() {
			t.Errorf("%s: lease not marked lost", name)
		}
	}
}

func TestLeaseKeepsRenewingUntilStopped(t *testing.T) {
	clock := fakes.NewClock(time.Unix(0, 0))
	env := fakes.Env(nil, clock, nil, &fakes.Log{}, nil)
	renewals := 0
	lease := NewLease(context.Background(), env, 10*time.Second, func(context.Context) (bool, error) {
		renewals++
		return true, nil
	})
	clock.Ticks <- time.Unix(10, 0)
	clock.Ticks <- time.Unix(20, 0)
	// The second send returns only once the first renewal finished.
	lease.Stop()
	if lease.Lost() || renewals < 1 {
		t.Fatalf("lost=%v renewals=%d", lease.Lost(), renewals)
	}
}
