package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"
)

func TestMain(m *testing.M) {
	log.SetFlags(0)
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

type fields = map[string]any

var testKey = []byte("fixture-extension-secret")

func with(base, changes fields) fields {
	merged := fields{}
	for _, part := range []fields{base, changes} {
		for name, value := range part {
			if value == absent {
				delete(merged, name)
			} else {
				merged[name] = value
			}
		}
	}
	return merged
}

type absentValue struct{}

var absent any = absentValue{}

func signWith(key []byte, header string, payload any) string {
	claims, _ := json.Marshal(payload)
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(header)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func sign(payload any) string { return signWith(testKey, `{"alg":"HS256"}`, payload) }

// cutOff is an answer whose connection dies halfway through the body.
const cutOff = "cut off"

// apiCall is one request the fake dimabot API received.
type apiCall struct {
	host, method, path, token string
	body                      fields
}

// lab is a server whose every outgoing request is answered here.
type lab struct {
	*server
	t     *testing.T
	mu    sync.Mutex
	clock time.Time
	calls []apiCall
	// What the fakes answer. nil means the default.
	api    func(apiCall) (int, string)
	helix  func() (int, string)
	tokens int
	files  func(*http.Request) *http.Response
}

func (l *lab) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Context().Err() != nil {
		return nil, r.Context().Err()
	}
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(r.Body)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	status, body := 200, ""
	switch r.URL.Host {
	case "id.twitch.tv":
		l.tokens++
		if r.Method != "POST" || !strings.Contains(string(raw), "grant_type=client_credentials") {
			l.t.Errorf("unexpected token request %s %s", r.Method, raw)
		}
		body = `{"access_token":"fixture","expires_in":3600}`
	case "api.twitch.tv":
		if r.URL.String() != twitchTransactionsURL+"?extension_id=fixture-id&id=verified-tx" || r.Header.Get("Authorization") != "Bearer fixture" || r.Header.Get("Client-Id") != "fixture-id" {
			l.t.Errorf("unexpected Helix request %s", r.URL)
		}
		status, body = l.helix()
	case "dimafx":
		return l.files(r), nil
	default:
		call := apiCall{host: r.URL.Host, method: r.Method, path: r.URL.EscapedPath(), token: r.Header.Get("X-Dimafx-Service-Token")}
		_ = json.Unmarshal(raw, &call.body)
		l.calls = append(l.calls, call)
		status, body = 200, `{"error":false,"status":200,"data":{"accepted":true,"inventory":{"balance":5}}}`
		if l.api != nil {
			status, body = l.api(call)
		}
		if status == 0 {
			return nil, io.ErrUnexpectedEOF
		}
	}
	header := http.Header{}
	if status > 300 && status < 400 {
		header.Set("Location", "https://elsewhere/")
	}
	var content io.Reader = strings.NewReader(body)
	if body == cutOff {
		content = io.MultiReader(strings.NewReader(`{"error":fal`), iotest.ErrReader(io.ErrUnexpectedEOF))
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(content), Request: r}, nil
}

func newLab(t *testing.T, settings map[string]string) *lab {
	env := map[string]string{
		"NODE_ENV": "production", "TWITCH_EXTENSION_SECRET": base64.StdEncoding.EncodeToString(testKey),
		"DIMAFX_SERVICE_TOKEN": "fixture-service-token", "TWITCH_EXTENSION_CLIENT_ID": "fixture-id",
		"TWITCH_EXTENSION_CLIENT_SECRET": "fixture-secret", "DIMABOT_INTERNAL_API_URL": "http://internal", "DIMABOT_PUBLIC_API_URL": "https://public",
	}
	for name, value := range settings {
		env[name] = value
	}
	l := &lab{t: t, clock: time.Now()}
	l.helix = func() (int, string) { return 200, helixAnswer(l.record(nil, nil)) }
	l.server = newServer(loadConfig(func(name string) string { return env[name] }), l, func() time.Time { return l.clock })
	return l
}

func (l *lab) viewer(changes fields) string {
	return sign(with(fields{"channel_id": "42", "user_id": "77", "opaque_user_id": "U77", "exp": float64(l.clock.UnixMilli())/1000 + 3600}, changes))
}

func (l *lab) record(changes, product fields) fields {
	return with(fields{"id": "verified-tx", "broadcaster_id": "42", "user_id": "77", "product_type": "BITS_IN_EXTENSION",
		"timestamp":    l.clock.UTC().Format(time.RFC3339Nano),
		"product_data": with(fields{"sku": "bits5", "inDevelopment": false, "cost": fields{"amount": 5, "type": "bits"}}, product)}, changes)
}

func helixAnswer(records ...fields) string {
	if records == nil {
		records = []fields{}
	}
	body, _ := json.Marshal(fields{"data": records})
	return string(body)
}

func (l *lab) receipt(data, product fields) string {
	return sign(fields{"topic": "bits_transaction_receipt", "exp": 1, "data": with(fields{"transactionId": "verified-tx", "userId": "77",
		"time":    l.clock.UTC().Format(time.RFC3339),
		"product": with(fields{"sku": "bits5", "cost": fields{"amount": 5, "type": "bits"}}, product)}, data)})
}

func (l *lab) request(method, path, token string, body any, headers ...string) *httptest.ResponseRecorder {
	var reader io.Reader
	switch content := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(content)
	default:
		data, _ := json.Marshal(content)
		reader = bytes.NewReader(data)
	}
	r := httptest.NewRequest(method, path, reader)
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	l.ServeHTTP(w, r)
	return w
}

func (l *lab) purchase(body any, token string) *httptest.ResponseRecorder {
	return l.request("POST", "/v1/channels/42/items/item/purchase", token, body)
}

func (l *lab) lastBody() fields {
	l.t.Helper()
	if len(l.calls) == 0 {
		l.t.Fatal("nothing reached the API")
	}
	return l.calls[len(l.calls)-1].body
}

func expect(t *testing.T, what string, w *httptest.ResponseRecorder, status int) fields {
	t.Helper()
	if w.Code != status {
		t.Fatalf("%s: got %d %s, want %d", what, w.Code, w.Body, status)
	}
	var body fields
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body
}

func captureLog(t *testing.T) *bytes.Buffer {
	var lines bytes.Buffer
	log.SetOutput(&lines)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	return &lines
}
