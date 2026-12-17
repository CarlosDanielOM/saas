package core

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
)

type coreTransport func(*http.Request) (*http.Response, error)

func (f coreTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestHTTPServiceSigningAndRedirect(t *testing.T) {
	e := NewEnv(nil)
	e.Vars = MapVars{"SECRET_KEY": "fixture"}
	svc := e.HTTP.(*httpService)
	calls := 0
	svc.client.Transport = coreTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls > 2 {
			t.Fatal("followed redirect")
		}
		tp, sig := req.Header.Get("traceparent"), req.Header.Get("x-observability-signature")
		if req.URL.Hostname() == "dima-server" {
			mac := hmac.New(sha256.New, []byte("fixture"))
			mac.Write([]byte(tp))
			if len(tp) != 55 || sig != hex.EncodeToString(mac.Sum(nil)) {
				t.Fatal("incorrect internal signature")
			}
		} else if tp != "" || sig != "" {
			t.Fatal("trace headers escaped to external provider")
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://other.invalid"}}, Body: io.NopCloser(strings.NewReader("猫🌍"))}, nil
	})
	for _, url := range []string{"http://dima-server/path", "https://api.twitch.tv/helix/users?private=1"} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", url, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := e.HTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(body) != "猫🌍" || res.StatusCode != 302 {
			t.Fatal("response changed")
		}
		if req.Header.Get("traceparent") != "" {
			t.Fatal("mutated caller headers")
		}
	}
	if calls != 2 {
		t.Fatalf("got %d calls", calls)
	}
}
