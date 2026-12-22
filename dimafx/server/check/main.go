// Command check proves a dimafx-server candidate from the outside. It runs inside the candidate's container (see
// ops/checks/dimafx-server.sh), drives the server already running there and starts more copies of the shipped
// binary with made-up settings. The dimabot API, Twitch and the client file host are fakes on loopback: the
// server reaches them through the standard proxy and CA variables, so it needs no test hook of its own.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"time"
)

type fields = map[string]any

const (
	candidate = "http://127.0.0.1:8080"
	apiAddr   = "127.0.0.1:4099" // DIMABOT_*_API_URL in ops/checks/dimafx-server.test-env.json
	caFile    = "/tmp/dimafx-check-ca.pem"
	channel   = "555777"
	origin    = "https://dimafx.domdimabot.com"
	items     = "/v1/channels/" + channel + "/items"
	internal  = "/extensions/dimafx/internal/channels/" + channel
)

var (
	command = strings.Fields(or(os.Getenv("DIMAFX_SERVER_COMMAND"), "/app/dimafx-server"))
	client  = &http.Client{Timeout: 20 * time.Second}
	secret  []byte
)

func or(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func must(ok bool, format string, args ...any) {
	if !ok {
		panic(fmt.Sprintf(format, args...))
	}
}

func try(err error) { must(err == nil, "%v", err) }

func main() {
	defer func() {
		if problem := recover(); problem != nil {
			fmt.Println("FAIL:", problem)
			os.Exit(1)
		}
	}()
	var err error
	secret, err = base64.StdEncoding.DecodeString(os.Getenv("TWITCH_EXTENSION_SECRET"))
	must(err == nil && len(secret) > 0, "TWITCH_EXTENSION_SECRET of the test environment is required")
	api := startAPI()
	twitch := startTwitch()
	for _, step := range []struct {
		name string
		run  func(*fakeAPI, *fakeTwitch)
	}{
		{"system CA certificates", systemRoots}, {"running candidate: auth, gates and proxying", runningCandidate},
		{"checkout confirmed by Twitch", checkout}, {"a viewer leaving does not cancel a purchase", viewerLeaves},
		{"internal API down", internalDown}, {"Local Test files and diagnostic", localTest},
		{"review invitation: valid, wrong, expired, restarts", invitation}, {"missing production settings", misconfigured},
		{"a stop lets a purchase finish", gracefulStop},
	} {
		step.run(api, twitch)
		fmt.Println("PASS", step.name)
	}
}

// ---------- Tokens ----------

func sign(key []byte, payload fields) string {
	claims, _ := json.Marshal(payload)
	unsigned := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// with overrides fields; a nil value removes one.
func with(base, changes fields) fields {
	for name, value := range changes {
		if value == nil {
			delete(base, name)
		} else {
			base[name] = value
		}
	}
	return base
}

func viewer(changes fields) string {
	return sign(secret, with(fields{"channel_id": channel, "user_id": "u-1", "opaque_user_id": "Uop-1", "role": "viewer", "exp": time.Now().Unix() + 3600}, changes))
}

func receipt(key []byte, id string, changes fields) string {
	return sign(key, fields{"topic": "bits_transaction_receipt", "exp": 1, "data": with(fields{"transactionId": id, "userId": "u-1",
		"time": time.Now().UTC().Format(time.RFC3339), "product": fields{"sku": "bits5", "cost": fields{"amount": 5, "type": "bits"}}}, changes)})
}

// ---------- Fakes ----------

type apiCall struct {
	method, path, token string
	body                fields
}

type fakeAPI struct {
	mu    sync.Mutex
	calls []apiCall
	delay time.Duration
}

func (a *fakeAPI) count() int { a.mu.Lock(); defer a.mu.Unlock(); return len(a.calls) }
func (a *fakeAPI) last() apiCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	must(len(a.calls) > 0, "nothing reached the API")
	return a.calls[len(a.calls)-1]
}
func (a *fakeAPI) slow(delay time.Duration) { a.mu.Lock(); defer a.mu.Unlock(); a.delay = delay }

func startAPI() *fakeAPI {
	a := &fakeAPI{}
	serve(apiAddr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := apiCall{method: r.Method, path: r.URL.EscapedPath(), token: r.Header.Get("X-Dimafx-Service-Token")}
		_ = json.NewDecoder(r.Body).Decode(&call.body)
		a.mu.Lock()
		a.calls = append(a.calls, call)
		delay := a.delay
		a.mu.Unlock()
		time.Sleep(delay)
		status, answer := 200, `{"error":false,"status":200,"meta":{"cooldowns":[{"scope":"viewer","remainingMs":5200}]},"data":{"ok":true,"inventory":{"balance":5}}}`
		switch {
		case strings.HasSuffix(call.path, "/items"):
			answer = `{"error":false,"status":200,"data":[],"meta":{"itemsRev":"sample-rev"}}`
		case strings.HasSuffix(call.path, "/overlay-status"):
			answer = `{"error":false,"status":200,"data":{"connected":false,"itemsRev":"sample-rev"}}`
		case strings.HasSuffix(call.path, "/long/tts-check"):
			status, answer = 400, `{"error":true,"status":400,"maxChars":500,"code":"TTS_TOO_LONG"}`
		case strings.HasSuffix(call.path, "/limited/tts-check"):
			status, answer = 429, `{"error":true,"status":429,"code":"COOLDOWN_ACTIVE","meta":{"cooldowns":[{"scope":"tts","remainingMs":13400}]}}`
		case strings.HasSuffix(call.path, "/limited/use-credit"):
			status, answer = 409, `{"error":true,"status":409,"code":"PRICE_CHANGED"}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	return a
}

func serve(addr string, handler http.Handler) string {
	listener, err := net.Listen("tcp", addr)
	try(err)
	go func() { _ = http.Serve(listener, handler) }()
	return listener.Addr().String()
}

// fakeTwitch is a proxy that answers for id.twitch.tv, api.twitch.tv and the plain-HTTP client file host.
type fakeTwitch struct {
	proxy   string
	config  *tls.Config
	mu      sync.Mutex
	changes fields // to the Helix record
	status  int
	delay   time.Duration
}

func (f *fakeTwitch) set(status int, delay time.Duration, changes fields) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.delay, f.changes = status, delay, changes
}

func startTwitch() *fakeTwitch {
	f := &fakeTwitch{status: 200}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	try(err)
	template := func(serial int64, name string) *x509.Certificate {
		return &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), BasicConstraintsValid: true}
	}
	root := template(1, "DimaFX check")
	root.IsCA, root.KeyUsage = true, x509.KeyUsageCertSign
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, &caKey.PublicKey, caKey)
	try(err)
	leaf := template(2, "twitch")
	leaf.DNSNames, leaf.ExtKeyUsage = []string{"id.twitch.tv", "api.twitch.tv"}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	try(err)
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, caKey)
	try(err)
	try(os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER}), 0o600))
	f.config = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	f.proxy = "http://" + serve("127.0.0.1:0", f)
	return f
}

func (f *fakeTwitch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		_ = http.Serve(&oneConn{conn: tls.Server(conn, f.config)}, http.HandlerFunc(f.twitch))
		return
	}
	if r.URL.Host != "dimafx" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" {
		http.Error(w, "unexpected "+r.URL.String(), http.StatusTeapot)
		return
	}
	w.Header().Set("Content-Security-Policy", "frame-ancestors https://*.twitch.tv")
	_, _ = io.WriteString(w, "client "+r.URL.Path)
}

// oneConn serves HTTP on a single tunnelled connection.
type oneConn struct {
	conn net.Conn
	once sync.Once
}

func (l *oneConn) Accept() (conn net.Conn, err error) {
	err = io.EOF
	l.once.Do(func() { conn, err = l.conn, nil })
	return
}
func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }

func (f *fakeTwitch) twitch(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	status, delay, changes := f.status, f.delay, f.changes
	f.mu.Unlock()
	if r.Host == "id.twitch.tv" {
		if r.URL.Path != "/oauth2/token" || r.FormValue("client_id") != "fixture" || r.FormValue("client_secret") != "fixture" || r.FormValue("grant_type") != "client_credentials" {
			http.Error(w, "bad token request", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"app-token","expires_in":3600}`)
		return
	}
	query := r.URL.Query()
	if r.URL.Path != "/helix/extensions/transactions" || query.Get("extension_id") != "fixture" || r.Header.Get("Client-Id") != "fixture" || r.Header.Get("Authorization") != "Bearer app-token" {
		http.Error(w, "bad Helix request", http.StatusBadRequest)
		return
	}
	time.Sleep(delay)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(fields{"data": []fields{with(fields{"id": query.Get("id"), "user_id": "u-1", "broadcaster_id": channel, "product_type": "BITS_IN_EXTENSION",
		"timestamp": time.Now().UTC().Format(time.RFC3339), "product_data": fields{"sku": "bits5", "inDevelopment": false, "cost": fields{"amount": 5, "type": "bits"}}}, changes)}})
}

// ---------- More copies of the shipped server ----------

type instance struct {
	base   string
	cmd    *exec.Cmd
	mu     sync.Mutex
	output bytes.Buffer
	done   chan error
}

func (s *instance) logs() string { s.mu.Lock(); defer s.mu.Unlock(); return s.output.String() }

// start runs the server with the test environment plus changes and waits until it is healthy.
func start(changes map[string]string) *instance {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	try(err)
	_, port, _ := net.SplitHostPort(free.Addr().String())
	try(free.Close())
	s := &instance{base: "http://127.0.0.1:" + port, cmd: exec.Command(command[0], command[1:]...), done: make(chan error, 1)}
	s.cmd.Env = append(os.Environ(), "PORT="+port)
	for name, value := range changes {
		s.cmd.Env = append(s.cmd.Env, name+"="+value)
	}
	reader, writer, err := os.Pipe()
	try(err)
	s.cmd.Stdout, s.cmd.Stderr = writer, writer
	try(s.cmd.Start())
	try(writer.Close())
	go func() {
		for lines := bufio.NewScanner(reader); lines.Scan(); {
			s.mu.Lock()
			s.output.WriteString(lines.Text() + "\n")
			s.mu.Unlock()
		}
		s.done <- s.cmd.Wait()
	}()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if res, err := client.Get(s.base + "/health"); err == nil {
			_ = res.Body.Close()
			return s
		}
		must(time.Now().Before(deadline), "a second server did not start: %s", s.logs())
	}
}

// stop sends SIGTERM and returns how the process ended.
func (s *instance) stop() error {
	try(s.cmd.Process.Signal(syscall.SIGTERM))
	select {
	case err := <-s.done:
		return err
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		return fmt.Errorf("still running 10 seconds after SIGTERM")
	}
}

func (f *fakeTwitch) settings(changes map[string]string) map[string]string {
	all := map[string]string{"HTTP_PROXY": f.proxy, "HTTPS_PROXY": f.proxy, "SSL_CERT_FILE": caFile}
	for name, value := range changes {
		all[name] = value
	}
	return all
}

// ---------- Requests ----------

type answer struct {
	status int
	header http.Header
	text   string
	json   fields
}

func ask(ctx context.Context, method, url string, headers map[string]string, body any) (answer, error) {
	var reader io.Reader
	switch content := body.(type) {
	case nil:
	case string:
		reader = strings.NewReader(content)
	default:
		data, _ := json.Marshal(content)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	try(err)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	res, err := client.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	a := answer{status: res.StatusCode, header: res.Header, text: string(data)}
	_ = json.Unmarshal(data, &a.json)
	return a, err
}

func call(method, url, token string, body any) answer {
	a, err := ask(context.Background(), method, url, map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json"}, body)
	try(err)
	return a
}

func want(what string, a answer, status int) answer {
	must(a.status == status, "%s: status %d, want %d: %.300s", what, a.status, status, a.text)
	return a
}

func dig(value any, path ...string) any {
	for _, name := range path {
		object, _ := value.(fields)
		value = object[name]
	}
	return value
}

func same(what string, got, expected any) {
	must(reflect.DeepEqual(got, expected), "%s: got %v, want %v", what, got, expected)
}

// ---------- Steps ----------

func systemRoots(*fakeAPI, *fakeTwitch) {
	content, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt")
	try(err)
	must(bytes.Count(content, []byte("BEGIN CERTIFICATE")) > 100, "the image has no usable CA bundle")
}

func runningCandidate(api *fakeAPI, _ *fakeTwitch) {
	token := viewer(nil)
	same("health", dig(want("health", call("GET", candidate+"/health", "", nil), 200).json, "data", "ok"), true)
	want("no invitation configured", call("GET", candidate+"/review/", "", nil), 404)
	want("diagnostic off", call("POST", candidate+"/v1/diagnostic", token, fields{}), 404)
	want("diagnostic files off", call("GET", candidate+"/diagnostic/probe.js", "", nil), 404)
	preflight, err := ask(context.Background(), "OPTIONS", candidate+items, map[string]string{"Origin": "https://x.ext-twitch.tv", "Access-Control-Request-Method": "GET", "Access-Control-Request-Headers": "authorization"}, nil)
	try(err)
	want("preflight", preflight, 204)
	must(preflight.header.Get("Access-Control-Allow-Origin") == "*" && preflight.header.Get("Access-Control-Allow-Headers") == "authorization", "preflight headers %v", preflight.header)

	overlay := want("status", call("GET", candidate+"/v1/channels/"+channel+"/overlay-status", token, nil), 200)
	must(overlay.header.Get("Cache-Control") == "no-store", "status must not be cached")
	same("status", dig(overlay.json, "data"), fields{"connected": false, "itemsRev": "sample-rev"})
	poll := api.last()
	same("status call", poll, apiCall{"POST", internal + "/overlay-status", "fixture-service-token", fields{"userID": "u-1", "opaqueUserID": "Uop-1"}})
	catalog := want("items", call("GET", candidate+items, token, nil), 200)
	same("items revision", dig(catalog.json, "meta", "itemsRev"), "sample-rev")
	same("speech limit", want("long speech", call("POST", candidate+items+"/long/tts-check", token, fields{"ttsText": "x"}), 400).json["maxChars"], 500.0)
	limited := want("cooldown", call("POST", candidate+items+"/limited/tts-check", token, fields{"ttsText": "x"}), 429)
	must(limited.json["code"] == "COOLDOWN_ACTIVE" && strings.Contains(limited.text, "13400"), "cooldown %s", limited.text)
	same("price change", want("price change", call("POST", candidate+items+"/limited/use-credit", token, fields{"expectedPrice": 1}), 409).json["code"], "PRICE_CHANGED")
	credit := want("credit", call("POST", candidate+items+"/item-1/use-credit", token, fields{"action": "use_now", "ttsText": "credit", "expectedPrice": 25, "userID": "spoofed"}), 200)
	must(strings.Contains(credit.text, "5200"), "cooldowns lost: %s", credit.text)
	same("credit call", api.last().body, fields{"userID": "u-1", "opaqueUserID": "Uop-1", "action": "use_now", "ttsText": "credit", "expectedPrice": 25.0})
	same("me", dig(want("me", call("GET", candidate+"/v1/me", token, nil), 200).json, "data", "identityShared"), true)

	before := api.count()
	badSignature := token[:len(token)-2] + "xx"
	for name, test := range map[string]struct {
		path, token string
		status      int
	}{
		"other channel": {"/item-1/purchase", viewer(fields{"channel_id": "999000"}), 403}, "bad signature": {"/item-1/purchase", badSignature, 401},
		"expired": {"/item-1/purchase", viewer(fields{"exp": time.Now().Unix() - 60}), 401}, "no expiry": {"/item-1/purchase", viewer(fields{"exp": nil}), 401},
		"text expiry": {"/item-1/purchase", viewer(fields{"exp": "9999999999"}), 401}, "unshared credit": {"/item-1/use-credit", viewer(fields{"user_id": nil}), 403},
		"logged out purchase": {"/item-1/purchase", viewer(fields{"user_id": nil, "opaque_user_id": "Anobody"}), 403}, "logged out credit": {"/item-1/use-credit", viewer(fields{"user_id": nil, "opaque_user_id": "Anobody"}), 403},
		"logged out redeem": {"/item-1/redeem", viewer(fields{"user_id": nil, "opaque_user_id": "Anobody"}), 403}, "logged out speech": {"/item-1/tts-check", viewer(fields{"user_id": nil, "opaque_user_id": "Anobody"}), 403},
	} {
		want(name, call("POST", candidate+items+test.path, test.token, fields{"sku": "free"}), test.status)
	}
	for name, signed := range map[string]any{"forged": receipt([]byte("forged"), "tx", nil), "another buyer": receipt(secret, "tx", fields{"userId": "u-2"}), "null": nil} {
		same(name, want(name, call("POST", candidate+items+"/item-1/purchase", token, fields{"transactionReceipt": signed}), 400).json["code"], "INVALID_BITS_RECEIPT")
	}
	// This container has no way to reach Twitch: the panel must be told to keep the receipt.
	want("Twitch unreachable", call("POST", candidate+items+"/item-1/purchase", token, fields{"transactionReceipt": receipt(secret, "tx", nil)}), 503)
	same("calls after refusals", api.count(), before)
}

func checkout(api *fakeAPI, twitch *fakeTwitch) {
	s := start(twitch.settings(nil))
	defer s.stop()
	buy := func(token, signed string) answer {
		return call("POST", s.base+items+"/item-1/purchase", token, fields{"transactionReceipt": signed, "sku": "client", "transactionID": "client", "userID": "spoofed",
			"identityShared": true, "displayName": "spoofed", "action": "use_now", "ttsText": "hello"})
	}
	twitch.set(200, 0, nil)
	want("live checkout", buy(viewer(nil), receipt(secret, "tx-live", nil)), 200)
	sent := api.last()
	paid, _ := sent.body["bitsTransaction"].(fields)
	must(paid != nil && sent.token == "fixture-service-token" && sent.path == internal+"/items/item-1/purchase", "purchase call %+v", sent)
	at, _ := paid["time"].(string)
	_, err := time.Parse("2006-01-02T15:04:05.000Z", at)
	try(err)
	same("live transaction", paid, fields{"transactionID": "tx-live", "userID": "u-1", "sku": "bits5", "amount": 5.0, "time": at, "inDevelopment": false, "verifiedChannelID": channel})
	same("rest of the purchase", with(sent.body, fields{"bitsTransaction": nil}), fields{"userID": "u-1", "opaqueUserID": "Uop-1", "identityShared": true, "sku": "client", "action": "use_now", "ttsText": "hello"})

	anonymous := want("logged-out checkout", buy(viewer(fields{"user_id": nil, "opaque_user_id": "Anobody"}), receipt(secret, "tx-anonymous", nil)), 200)
	same("no wallet for an unshared identity", dig(anonymous.json, "data"), fields{"ok": true})
	same("unshared purchase", with(api.last().body, fields{"bitsTransaction": nil}), fields{"opaqueUserID": "Anobody", "identityShared": false, "sku": "client", "action": "use_now", "ttsText": "hello"})

	before := api.count()
	for name, changes := range map[string]fields{"other channel": {"broadcaster_id": "1"}, "other buyer": {"user_id": "u-2"}, "old": {"timestamp": "2020-01-01T00:00:00Z"}} {
		twitch.set(200, 0, changes)
		same(name, want(name, buy(viewer(nil), receipt(secret, "tx", nil)), 403).json["code"], "INVALID_BITS_RECEIPT")
	}
	for name, status := range map[string]int{"Twitch token refused": 401, "Twitch busy": 429, "Twitch down": 503} {
		twitch.set(status, 0, nil)
		want(name, buy(viewer(nil), receipt(secret, "tx", nil)), 503)
	}
	twitch.set(200, 0, fields{"id": "another"})
	want("not indexed yet", buy(viewer(nil), receipt(secret, "tx", nil)), 503)
	same("unconfirmed purchases", api.count(), before)

	development := fields{"product_data": fields{"sku": "bits5", "inDevelopment": true, "cost": fields{"amount": 5, "type": "bits"}}}
	twitch.set(200, 0, development)
	want("test product while allowed", buy(viewer(nil), receipt(secret, "tx-test", nil)), 200)
	same("test products never fund a wallet", dig(api.last().body, "bitsTransaction", "amount"), 0.0)
	live := start(twitch.settings(map[string]string{"DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS": "false"}))
	defer live.stop()
	want("test product in production", call("POST", live.base+items+"/item-1/purchase", viewer(nil), fields{"transactionReceipt": receipt(secret, "tx-test", nil)}), 403)
	twitch.set(200, 0, nil)
	must(!strings.Contains(s.logs(), "tx-") && !strings.Contains(s.logs(), "u-1"), "logs hold viewer details: %s", s.logs())
}

func viewerLeaves(api *fakeAPI, twitch *fakeTwitch) {
	s := start(twitch.settings(nil))
	defer s.stop()
	twitch.set(200, 700*time.Millisecond, nil)
	defer twitch.set(200, 0, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	_, err := ask(ctx, "POST", s.base+items+"/item-1/purchase", map[string]string{"Authorization": "Bearer " + viewer(nil), "Content-Type": "application/json"},
		fields{"transactionReceipt": receipt(secret, "tx-left", nil)})
	must(err != nil, "the viewer was meant to leave before the answer")
	for deadline := time.Now().Add(5 * time.Second); dig(api.last().body, "bitsTransaction", "transactionID") != "tx-left"; time.Sleep(50 * time.Millisecond) {
		must(time.Now().Before(deadline), "the purchase was dropped when the viewer left")
	}
}

func internalDown(api *fakeAPI, twitch *fakeTwitch) {
	s := start(twitch.settings(map[string]string{"DIMABOT_INTERNAL_API_URL": "http://127.0.0.1:9"}))
	defer s.stop()
	want("items from the public API", call("GET", s.base+items, viewer(nil), nil), 200)
	want("receipt through the public API", call("POST", s.base+items+"/item-1/purchase", viewer(nil), fields{"transactionReceipt": receipt(secret, "tx-fallback", nil)}), 200)
	before := api.count()
	for _, action := range []string{"purchase", "use-credit", "redeem"} {
		failed := want(action, call("POST", s.base+items+"/item-1/"+action, viewer(nil), fields{}), 503)
		same("reason shown to viewers", failed.json["message"], "fetch failed")
	}
	same("ambiguous requests sent again", api.count(), before)
	for _, name := range []string{"cut off", "page", "redirect"} {
		broken := start(twitch.settings(map[string]string{"DIMABOT_INTERNAL_API_URL": "http://" + serve("127.0.0.1:0", brokenAPI(name))}))
		bought := want(name+": receipt through the public API", call("POST", broken.base+items+"/item-1/purchase", viewer(nil), fields{"transactionReceipt": receipt(secret, "tx-"+strings.ReplaceAll(name, " ", "-"), nil)}), 200)
		same(name+": the purchase went through", dig(bought.json, "data", "ok"), true)
		same(name+": method at the public API", api.last().method, "POST")
		before := api.count()
		answer := call("POST", broken.base+items+"/item-1/use-credit", viewer(nil), fields{})
		must(answer.status >= 500, "%s: use-credit answered %d, which reads as a refusal", name, answer.status)
		same(name+": use-credit sent again", api.count(), before)
		try(broken.stop())
	}
}

// brokenAPI answers "success" in a way that says nothing about what happened, or points elsewhere.
func brokenAPI(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch kind {
		case "cut off":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"error":false`)
		case "page":
			_, _ = io.WriteString(w, "<html>Maintenance</html>")
		case "redirect":
			http.Redirect(w, r, "http://"+apiAddr+r.URL.Path, http.StatusFound)
		}
	}
}

func localTest(_ *fakeAPI, twitch *fakeTwitch) {
	s := start(twitch.settings(map[string]string{"DIMAFX_DIAGNOSTIC_CHANNEL_ID": channel}))
	defer s.stop()
	file := want("client file", call("GET", s.base+"/panel.html?language=es", "secret", nil), 200)
	must(file.text == "client /panel.html" && file.header.Get("Content-Security-Policy") != "" && file.header.Get("Cache-Control") == "no-store", "client file %v %s", file.header, file.text)
	want("anything else", call("GET", s.base+"/docker-compose.yml", "", nil), 404)
	for _, view := range []string{"/panel.html", "/mobile.html"} {
		page := want("diagnostic", call("GET", s.base+view+"?state=testing&mode=viewer", "", nil), 200)
		must(strings.Contains(page.text, `data-version="D1"`) && strings.Contains(page.header.Get("Content-Security-Policy"), "frame-ancestors"), "diagnostic page")
		same("hosted test", call("GET", s.base+view+"?state=hosted_test", "", nil).text, "client "+view)
	}
	for _, name := range []string{"view.js", "style.css", "probe.js"} {
		want(name, call("GET", s.base+"/diagnostic/"+name+"?v=1", "", nil), 200)
	}
	want("other diagnostic file", call("GET", s.base+"/diagnostic/secret.txt", "", nil), 404)
	sample := func(changes fields) fields {
		return with(fields{"run": "d1a2a3a4a5a6", "batch": []any{fields{"event": "host.bits", "ms": 14, "seq": 1, "info": fields{"didConfirm": false, "delay": 7}}}}, changes)
	}
	trace := s.base + "/v1/diagnostic"
	want("trace", call("POST", trace, viewer(nil), sample(fields{"unknown": "private"})), 204)
	want("private event", call("POST", trace, viewer(nil), sample(fields{"batch": []any{fields{"event": "private", "ms": 1, "seq": 1, "info": fields{}}}})), 400)
	want("large trace", call("POST", trace, viewer(nil), sample(fields{"x": strings.Repeat("x", 9000)})), 400)
	want("trace without a token", call("POST", trace, "bad", sample(nil)), 401)
	want("trace from another channel", call("POST", trace, viewer(fields{"channel_id": "other"}), sample(nil)), 403)
	for range 90 {
		want("trace", call("POST", trace, viewer(fields{"opaque_user_id": "U-limit"}), sample(nil)), 204)
	}
	want("too many traces", call("POST", trace, viewer(fields{"opaque_user_id": "U-limit"}), sample(nil)), 429)
	logs := s.logs()
	must(strings.Contains(logs, "DimaFX diagnostic D1 {") && strings.Contains(logs, `"event":"host.bits"`), "trace not logged: %s", logs)
	for _, private := range []string{"private", "Uop-1", "u-1", channel} {
		must(!strings.Contains(logs, private), "trace holds %s", private)
	}
}

func invitation(_ *fakeAPI, twitch *fakeTwitch) {
	random := make([]byte, 32)
	_, _ = rand.Read(random)
	key := hex.EncodeToString(random) // the format of a real invitation, made up here
	sum := sha256.Sum256([]byte(key))
	settings := func(until time.Time) map[string]string {
		return twitch.settings(map[string]string{"DIMAFX_REVIEW_SHA256": hex.EncodeToString(sum[:]), "DIMAFX_REVIEW_UNTIL_MS": fmt.Sprint(until.UnixMilli())})
	}
	exchange := func(s *instance, key, from string) answer {
		a, err := ask(context.Background(), "POST", s.base+"/review/exchange", map[string]string{"Content-Type": "text/plain;charset=UTF-8", "Origin": from}, key)
		try(err)
		return a
	}
	visit := func(s *instance, path, cookie string) answer {
		a, err := ask(context.Background(), "GET", s.base+"/review/"+path, map[string]string{"Cookie": cookie}, nil)
		try(err)
		return a
	}
	valid := settings(time.Now().Add(25 * 24 * time.Hour))
	cookie := ""
	for restart := range 3 {
		s := start(valid)
		landing := want("landing", visit(s, "", ""), 200)
		must(strings.Contains(landing.text, "/review/entry-script") && !strings.Contains(landing.text, valid["DIMAFX_REVIEW_SHA256"]) && landing.header.Get("Access-Control-Allow-Origin") == "", "landing %v", landing.header)
		want("entry script", visit(s, "entry-script", ""), 200)
		want("portal without a session", visit(s, "portal", cookie), 401) // also the previous process's session
		want("wrong key", exchange(s, strings.Repeat("0", 64), origin), 403)
		want("foreign page", exchange(s, key, "https://other.invalid"), 403)
		opened := want(fmt.Sprintf("invitation after %d restarts", restart), exchange(s, key, origin), 204)
		cookie, _, _ = strings.Cut(opened.header.Get("Set-Cookie"), ";")
		for path, kind := range map[string]string{"portal": "text/html", "script": "javascript", "style": "text/css"} {
			page := want(path, visit(s, path, cookie), 200)
			must(strings.Contains(page.header.Get("Content-Type"), kind) && strings.Contains(page.header.Get("Content-Security-Policy"), "frame-ancestors 'none'"), "%s headers %v", path, page.header)
		}
		want("session", visit(s, "session", cookie), 204)
		must(!strings.Contains(s.logs(), key), "the invitation was logged")
		_ = s.stop()
	}
	soon := start(settings(time.Now().Add(1500 * time.Millisecond)))
	opened := want("last moment", exchange(soon, key, origin), 204)
	cookie, _, _ = strings.Cut(opened.header.Get("Set-Cookie"), ";")
	time.Sleep(1600 * time.Millisecond)
	want("portal after the expiry", visit(soon, "portal", cookie), 404)
	want("invitation after the expiry", exchange(soon, key, origin), 404)
	_ = soon.stop()
	broken := valid
	broken["DIMAFX_REVIEW_SHA256"] = "invalid"
	s := start(broken)
	want("invalid settings", visit(s, "", ""), 404)
	_ = s.stop()
}

func misconfigured(*fakeAPI, *fakeTwitch) {
	s := start(map[string]string{"TWITCH_EXTENSION_CLIENT_SECRET": ""})
	defer s.stop()
	want("viewer", call("GET", s.base+"/v1/me", viewer(nil), nil), 503)
	must(strings.Contains(s.logs(), "TWITCH_EXTENSION_CLIENT_SECRET"), "the missing setting is not named: %s", s.logs())
}

func gracefulStop(api *fakeAPI, twitch *fakeTwitch) {
	s := start(twitch.settings(nil))
	api.slow(1500 * time.Millisecond)
	defer api.slow(0)
	before := api.count()
	result := make(chan answer, 1)
	go func() {
		a, _ := ask(context.Background(), "POST", s.base+items+"/item-1/purchase", map[string]string{"Authorization": "Bearer " + viewer(nil), "Content-Type": "application/json"},
			fields{"transactionReceipt": receipt(secret, "tx-stop", nil)})
		result <- a
	}()
	for deadline := time.Now().Add(5 * time.Second); api.count() == before; time.Sleep(20 * time.Millisecond) {
		must(time.Now().Before(deadline), "the purchase never reached the API")
	}
	err := s.stop()
	must((<-result).status == 200, "a purchase in flight lost its answer")
	must(err == nil, "unclean stop: %v", err)
}
