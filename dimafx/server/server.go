package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

const maxJSONBody = 100 << 10 // bytes

// object is a JSON object whose values are passed on exactly as they arrived. Untrusted JSON is always read
// into maps, never into tagged structs: encoding/json matches struct fields case-insensitively.
type object = map[string]json.RawMessage

type server struct {
	cfg        config
	now        func() time.Time
	api        *dimabot
	twitch     *twitch
	diagnostic *diagnostic
	review     *review
	files      *http.Client
	warnings   receiptWarnings
}

func newServer(cfg config, transport http.RoundTripper, now func() time.Time) *server {
	// Nothing this server calls redirects. Following one would hand the service token to another address and
	// turn a purchase into a GET.
	strict := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("unexpected redirect")
	}}
	return &server{
		cfg: cfg, now: now, files: strict,
		api:        &dimabot{internal: cfg.internalAPI, public: cfg.publicAPI, token: cfg.serviceToken, http: strict},
		twitch:     &twitch{cfg: cfg, http: strict, now: now},
		diagnostic: newDiagnostic(cfg.diagnosticChannel),
		review:     newReview(cfg, now),
	}
}

// ServeHTTP routes by hand: http.ServeMux would answer 405 for a wrong method and redirect unclean paths,
// where this API has always answered 404. Paths match without case and with an optional trailing slash.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.EscapedPath()
	if rest, ok := mounted(raw, "/review"); ok {
		s.review.serve(w, r, rest) // before CORS: the sandbox is same-origin only
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodOptions {
		preflight(w, r)
		return
	}
	static := strings.ToLower(strings.TrimSuffix(raw, "/"))
	if s.serveDiagnostic(w, r, static) {
		return
	}
	body, status := readJSON(w, r, maxJSONBody)
	if status != 0 {
		sendStatus(w, status)
		return
	}
	if rest, ok := mounted(raw, "/v1"); ok {
		s.serveExtension(w, r, rest, body)
		return
	}
	if isGet(r) {
		if static == "/health" {
			sendJSON(w, http.StatusOK, map[string]any{"error": false, "status": 200, "data": map[string]any{"ok": true}})
			return
		}
		if localTestFiles[static] {
			s.serveLocalTestFile(w, static)
			return
		}
	}
	sendStatus(w, http.StatusNotFound)
}

// mounted returns the part of path below prefix, always starting with "/".
func mounted(path, prefix string) (string, bool) {
	if len(path) < len(prefix) || !strings.EqualFold(path[:len(prefix)], prefix) {
		return "", false
	}
	switch rest := path[len(prefix):]; {
	case rest == "":
		return "/", true
	case rest[0] == '/':
		return rest, true
	}
	return "", false
}

func isGet(r *http.Request) bool { return r.Method == http.MethodGet || r.Method == http.MethodHead }

func preflight(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", "GET,HEAD,PUT,PATCH,POST,DELETE")
	h.Add("Vary", "Access-Control-Request-Headers")
	if wanted := r.Header.Get("Access-Control-Request-Headers"); wanted != "" {
		h.Set("Access-Control-Allow-Headers", wanted)
	}
	w.WriteHeader(http.StatusNoContent)
}

// localTestFiles are the only client files this host forwards. Twitch Local Test loads the views from the same
// public host as the API.
var localTestFiles = map[string]bool{
	"/panel.html": true, "/mobile.html": true, "/config.html": true, "/panel.js": true, "/config.js": true,
	"/storefront.css": true, "/assets/logo-mark-white.png": true,
}

// serveLocalTestFile forwards one packaged file with no request credentials, query string, redirect or
// caller-chosen path.
func (s *server) serveLocalTestFile(w http.ResponseWriter, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://dimafx"+name, nil)
	if err != nil {
		sendStatus(w, http.StatusBadGateway)
		return
	}
	res, err := s.files.Do(req)
	if err != nil {
		sendStatus(w, http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	content, err := io.ReadAll(res.Body)
	switch {
	case res.StatusCode == http.StatusNotFound:
		sendStatus(w, http.StatusNotFound)
	case err != nil || res.StatusCode < 200 || res.StatusCode > 299:
		sendStatus(w, http.StatusBadGateway)
	default:
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		if policy := res.Header.Get("Content-Security-Policy"); policy != "" {
			h.Set("Content-Security-Policy", policy)
		}
		sendFile(w, name, content)
	}
}

// readJSON reads a JSON request body the way the API always has: any other content type counts as an empty
// object, and only objects and arrays are JSON bodies. A non-zero status refuses the request.
func readJSON(w http.ResponseWriter, r *http.Request, limit int64) (object, int) {
	mediaType, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" || r.Body == nil || r.Body == http.NoBody {
		return object{}, 0
	}
	if encoding := r.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return nil, http.StatusUnsupportedMediaType
	}
	if charset := params["charset"]; charset != "" && !strings.EqualFold(charset, "utf-8") {
		return nil, http.StatusUnsupportedMediaType
	}
	data, status := readBody(w, r, limit)
	if status != 0 || len(data) == 0 {
		return object{}, status
	}
	data = bytes.TrimLeft(data, " \t\r\n")
	if len(data) == 0 || !json.Valid(data) {
		return nil, http.StatusBadRequest
	}
	body := object{}
	switch data[0] {
	case '{':
		if json.Unmarshal(data, &body) != nil {
			return nil, http.StatusBadRequest
		}
	case '[': // accepted, and has no fields
	default:
		return nil, http.StatusBadRequest
	}
	return body, 0
}

func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, int) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		return nil, http.StatusRequestEntityTooLarge
	}
	if err != nil {
		return nil, http.StatusBadRequest
	}
	return data, 0
}

func sendJSON(w http.ResponseWriter, status int, payload any) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		status = http.StatusInternalServerError
		body.Reset()
		body.WriteString(`{"error":true,"message":"Internal server error","status":500}`)
	}
	send(w, status, "application/json; charset=utf-8", body.Bytes())
}

func sendError(w http.ResponseWriter, status int, message string) {
	sendJSON(w, status, map[string]any{"error": true, "status": status, "message": message})
}

// sendStatus answers with the plain name of the status ("Not Found").
func sendStatus(w http.ResponseWriter, status int) {
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	send(w, status, "text/plain; charset=utf-8", []byte(http.StatusText(status)))
}

var fileTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8",
	".js": "text/javascript; charset=utf-8", ".png": "image/png",
}

func sendFile(w http.ResponseWriter, name string, content []byte) {
	send(w, http.StatusOK, fileTypes[path.Ext(name)], content)
}

func send(w http.ResponseWriter, status int, contentType string, body []byte) {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body) // the viewer may be gone; there is nobody left to tell
}

func jsonNumber(number int) json.RawMessage { return json.RawMessage(strconv.Itoa(number)) }

// balanceOf reads data.balance, 0 when there is none.
func balanceOf(data json.RawMessage) any {
	var inventory object
	if json.Unmarshal(data, &inventory) != nil {
		return 0
	}
	var balance json.Number // a number, or a string holding one
	if json.Unmarshal(inventory["balance"], &balance) != nil || balance == "" {
		return 0
	}
	return balance
}

// withoutInventory removes the wallet from an answer: a receipt proves who paid, not who is looking.
func withoutInventory(data json.RawMessage) json.RawMessage {
	var fields object
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return data
	}
	delete(fields, "inventory")
	rest, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return rest
}
