package main

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestTokensNeedASignatureAndAFutureNumericExpiry(t *testing.T) {
	l := newLab(t, nil)
	good := l.viewer(nil)
	for name, token := range map[string]string{
		"no exp": l.viewer(fields{"exp": absent}), "exp as text": l.viewer(fields{"exp": "9999999999"}), "old": l.viewer(fields{"exp": 1}), "null exp": l.viewer(fields{"exp": nil}),
		"no channel": l.viewer(fields{"channel_id": absent}), "empty channel": l.viewer(fields{"channel_id": ""}), "numeric channel": l.viewer(fields{"channel_id": 42}),
		"channel in another case": l.viewer(fields{"channel_id": absent, "Channel_ID": "42"}),
		"null user":               l.viewer(fields{"user_id": nil}), "numeric opaque": l.viewer(fields{"opaque_user_id": 7}),
		"other key": signWith([]byte("x"), `{"alg":"HS256"}`, fields{"channel_id": "42", "exp": 9e12}), "alg none": signWith(testKey, `{"alg":"none"}`, fields{"channel_id": "42", "exp": 9e12}),
		"no signature": good[:strings.LastIndex(good, ".")+1], "four parts": good + ".x", "garbage": "x",
	} {
		if body := expect(t, name, l.request("GET", "/v1/channels/42/items", token, nil), 401); body["message"] != "Invalid Twitch Extension token" {
			t.Errorf("%s: %v", name, body)
		}
	}
	if body := expect(t, "none", l.request("GET", "/v1/anything", "", nil), 401); body["message"] != "Missing Twitch Extension token" {
		t.Error(body)
	}
	expect(t, "padded", l.request("GET", "/v1/me", good+"=", nil), 200)
	expect(t, "alternative header", l.request("GET", "/v1/me", "", nil, "X-Extension-Jwt", good), 200)
	expect(t, "other channel", l.request("GET", "/v1/channels/43/items", good, nil), 403)
}

func TestProductionConfigurationFailsClosed(t *testing.T) {
	for name, settings := range map[string]map[string]string{
		"TWITCH_EXTENSION_SECRET": {"TWITCH_EXTENSION_SECRET": ""}, "DIMAFX_SERVICE_TOKEN": {"DIMAFX_SERVICE_TOKEN": " "},
		"TWITCH_EXTENSION_CLIENT_ID": {"TWITCH_EXTENSION_CLIENT_ID": ""}, "must be disabled": {"DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT": "true"},
		// A missing mode is production, so the development bypass cannot be reached by accident.
		"TWITCH_EXTENSION_CLIENT_SECRET": {"TWITCH_EXTENSION_CLIENT_SECRET": "", "NODE_ENV": ""},
	} {
		l := newLab(t, settings)
		if !strings.Contains(l.cfg.problem(), name) {
			t.Errorf("%s: %q", name, l.cfg.problem())
		}
		expect(t, name, l.request("GET", "/v1/me", l.viewer(nil), nil), 503)
		expect(t, "health", l.request("GET", "/health", "", nil), 200)
	}
}

func TestSecretDecodesLikeNode(t *testing.T) {
	key := []byte{0xfb, 0xff, 0xfe, 1, 2, 3, 0x3f, 0x3e}
	standard := base64.StdEncoding.EncodeToString(key)
	for _, secret := range []string{standard, strings.TrimRight(standard, "="), base64.URLEncoding.EncodeToString(key), " " + standard + "\n", standard[:4] + "\n" + standard[4:]} {
		if got := decodeBase64(secret); !reflect.DeepEqual(got, key) {
			t.Errorf("%q: %v", secret, got)
		}
	}
	if len(decodeBase64("")) != 0 || len(decodeBase64("!")) != 0 {
		t.Error("an empty secret must not become a key")
	}
}

func TestRequestBodies(t *testing.T) {
	l := newLab(t, nil)
	post := func(body string, headers ...string) int {
		return l.request("POST", "/v1/channels/42/items/item/use-credit", l.viewer(nil), body, headers...).Code
	}
	for body, want := range map[string]int{"": 200, "{}": 200, " \n{}": 200, "[]": 200, "{": 400, "5": 400, `"x"`: 400, "null": 400, "{} x": 400, " ": 400,
		`{"a":"` + strings.Repeat("x", 100<<10) + `"}`: 413} {
		if got := post(body); got != want {
			t.Errorf("%.20q: %d, want %d", body, got, want)
		}
	}
	if post("{}", "Content-Encoding", "gzip") != 415 || post("{}", "Content-Type", "application/json; charset=latin1") != 415 {
		t.Error("only plain UTF-8 JSON is read")
	}
	if post("{", "Content-Type", "text/plain") != 200 {
		t.Error("any other content type is an empty body")
	}
	// null is a value the client sent; a missing field is not forwarded at all.
	expect(t, "null", l.request("POST", "/v1/channels/42/items/item/use-credit", l.viewer(nil), `{"action":null,"expectedPrice":25,"other":1}`), 200)
	if got, want := l.lastBody(), (fields{"userID": "77", "opaqueUserID": "U77", "action": nil, "expectedPrice": 25.0}); !reflect.DeepEqual(got, want) {
		t.Errorf("sent %v", got)
	}
}

func TestPathsAreMatchedRawAndEncodedOnce(t *testing.T) {
	l := newLab(t, nil)
	for path, want := range map[string]string{
		"/v1/channels/42/items/a%2Fb/redeem": "/items/a%2Fb/redeem", "/v1/channels/42/items/%2e%2e/redeem": "/items/../redeem",
		"/v1/channels/42/items/a%20b%3Fc/redeem/": "/items/a%20b%3Fc/redeem", "/V1/Channels/42/Items/it'em/REDEEM": "/items/it'em/redeem",
		"/v1/channels/42/items/%C3%B1/redeem": "/items/%C3%B1/redeem",
	} {
		expect(t, path, l.request("POST", path, l.viewer(nil), nil), 200)
		if got := l.calls[len(l.calls)-1].path; got != "/extensions/dimafx/internal/channels/42"+want {
			t.Errorf("%s: called %s", path, got)
		}
	}
	for path, want := range map[string]int{"/v1/channels/42/items/%FF/redeem": 400, "/v1/channels/42/items//redeem": 404, "/v1/channels/42/items/a/b/redeem": 404,
		"/v1/channels/42/nothing": 404, "/v1/": 404, "/v1/channels/%34%32/items/x/redeem": 200} {
		if got := l.request("POST", path, l.viewer(nil), nil).Code; got != want {
			t.Errorf("%s: %d, want %d", path, got, want)
		}
	}
	expect(t, "wrong method", l.request("GET", "/v1/channels/42/items/item/redeem", l.viewer(nil), nil), 404)
	for _, path := range []string{"/", "/server/package.json", "/docker-compose.yml", "/v1x", "/reviewer", "/health/x", "//health"} {
		expect(t, path, l.request("GET", path, l.viewer(nil), nil), 404)
	}
}

func TestRepliesArePassedThroughUntouched(t *testing.T) {
	l := newLab(t, nil)
	l.api = func(call apiCall) (int, string) {
		switch {
		case strings.HasSuffix(call.path, "/init"):
			return 200, `{"error":false,"data":{"balance":12,"items":[{"id":9007199254740993}]},"meta":{"x":1}}`
		case strings.HasSuffix(call.path, "/items"):
			return 200, `{"error":false,"data":[{"id":9007199254740993,"name":"<ñ>&"}],"meta":{"itemsRev":"r"}}`
		case strings.HasSuffix(call.path, "/redeem"):
			return 429, `{"code":"COOLDOWN_ACTIVE","meta":{"cooldowns":[{"remainingMs":13400}]}}`
		}
		return 200, "<html>"
	}
	w := l.request("GET", "/v1/channels/42/items", l.viewer(nil), nil)
	if got, want := strings.TrimSpace(w.Body.String()), `{"data":[{"id":9007199254740993,"name":"<ñ>&"}],"error":false,"meta":{"itemsRev":"r"},"status":200}`; got != want {
		t.Errorf("got %s", got)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("headers %v", w.Header())
	}
	limited := expect(t, "limited", l.request("POST", "/v1/channels/42/items/item/redeem", l.viewer(nil), nil), 429)
	if limited["error"] != true || limited["code"] != "COOLDOWN_ACTIVE" || limited["meta"] == nil {
		t.Errorf("%v", limited)
	}
	me := l.request("GET", "/v1/me", l.viewer(nil), nil).Body.String()
	for _, part := range []string{`"balance":12`, `"identityShared":true`, `"id":9007199254740993`, `"userID":"77"`, `"meta":{"x":1}`} {
		if !strings.Contains(me, part) {
			t.Errorf("/me lacks %s: %s", part, me)
		}
	}
	unshared := expect(t, "unshared", l.request("GET", "/v1/me", l.viewer(fields{"user_id": absent}), nil), 200)["data"]
	if want := (fields{"identityShared": false, "platform": "twitch", "opaqueUserID": "U77", "channelID": "42", "balance": 0.0, "inventory": nil}); !reflect.DeepEqual(unshared, want) {
		t.Errorf("unshared %v", unshared)
	}
	if body := expect(t, "not JSON", l.request("PATCH", "/v1/channels/42/me/config", l.viewer(nil), "{}"), 502); body["message"] != "Invalid API response" || body["error"] != true {
		t.Errorf("%v", body)
	}
}

func TestOverlayStatusSendsViewerIDsOnlyInTheBody(t *testing.T) {
	l := newLab(t, nil)
	get := func(token string) {
		expect(t, "status", l.request("GET", "/v1/channels/42/overlay-status", token, nil), 200)
	}
	get(l.viewer(nil))
	if call := l.calls[0]; call.method != "POST" || !reflect.DeepEqual(call.body, fields{"userID": "77", "opaqueUserID": "U77"}) {
		t.Errorf("%+v", call)
	}
	get(l.viewer(fields{"opaque_user_id": "A77", "user_id": absent}))
	if call := l.calls[1]; call.method != "GET" || call.body != nil {
		t.Errorf("%+v", call)
	}
	l.api = func(call apiCall) (int, string) {
		if call.method == "POST" {
			return 404, "{}"
		}
		return 200, "{}"
	}
	get(l.viewer(nil))
	if len(l.calls) != 4 {
		t.Errorf("an older API gets a second, plain request: %d calls", len(l.calls))
	}
}

func TestSpeechCheckFailsClosed(t *testing.T) {
	l := newLab(t, nil)
	check := func(token string) *httptest.ResponseRecorder {
		return l.request("POST", "/v1/channels/42/items/item/tts-check", token, fields{"userID": "spoofed", "ttsText": "hello"})
	}
	expect(t, "unshared", check(l.viewer(fields{"user_id": absent})), 403)
	expect(t, "shared", check(l.viewer(nil)), 200)
	if want := (fields{"userID": "77", "ttsText": "hello"}); !reflect.DeepEqual(l.lastBody(), want) {
		t.Errorf("sent %v", l.lastBody())
	}
	for _, test := range []struct {
		status int
		body   string
		want   int
	}{{400, `{"code":"TTS_TOO_LONG","maxChars":5}`, 400}, {403, "{}", 403}, {429, "{}", 429}, {400, "{}", 200}, {404, "{}", 200}, {500, "{}", 200}, {0, "", 200}, {200, "nope", 200}} {
		l.api = func(apiCall) (int, string) { return test.status, test.body }
		body := expect(t, test.body, check(l.viewer(nil)), test.want)
		if data, _ := body["data"].(map[string]any); test.want == 200 && (data["allowed"] != false || data["reason"] != "unavailable") {
			t.Errorf("%d %s: %v", test.status, test.body, body)
		}
	}
}

func TestLocalTestServesOnlyPackagedFiles(t *testing.T) {
	l := newLab(t, nil)
	status := 200
	l.files = func(r *http.Request) *http.Response {
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("viewer details forwarded: %s %v", r.URL, r.Header)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Security-Policy": {"frame-ancestors x"}, "Location": {"http://elsewhere/"}}, Body: io.NopCloser(strings.NewReader(r.URL.Path)), Request: r}
	}
	for path := range localTestFiles {
		w := l.request("GET", path+"?language=es", "fixture", nil, "Cookie", "a=b")
		if w.Code != 200 || w.Body.String() != path || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") != "frame-ancestors x" || w.Header().Get("Content-Type") == "" {
			t.Errorf("%s: %d %v", path, w.Code, w.Header())
		}
	}
	for from, want := range map[int]int{404: 404, 500: 502, 302: 502} {
		status = from
		expect(t, "failure", l.request("GET", "/panel.html", "", nil), want)
	}
}

func TestCORS(t *testing.T) {
	l := newLab(t, nil)
	w := l.request("OPTIONS", "/v1/channels/42/items", "", nil, "Access-Control-Request-Headers", "authorization,content-type", "Origin", "https://x.ext-twitch.tv")
	h := w.Header()
	if w.Code != 204 || h.Get("Access-Control-Allow-Origin") != "*" || h.Get("Access-Control-Allow-Headers") != "authorization,content-type" || !strings.Contains(h.Get("Access-Control-Allow-Methods"), "PATCH") {
		t.Errorf("%d %v", w.Code, h)
	}
	if l.request("GET", "/v1/me", "", nil).Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Error("errors need CORS too, or the panel cannot read them")
	}
}

func TestServiceNamesAreRooted(t *testing.T) {
	for addr, want := range map[string]string{"dima-server:3000": "dima-server.:3000", "dimafx:80": "dimafx.:80", "localhost:1": "localhost:1", "127.0.0.1:1": "127.0.0.1:1",
		"[::1]:80": "[::1]:80", "api.twitch.tv:443": "api.twitch.tv:443"} {
		if got := rootedAddress(addr); got != want {
			t.Errorf("%s: %s", addr, got)
		}
	}
}
