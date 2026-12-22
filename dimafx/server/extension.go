package main

import (
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// viewerCall is one authenticated request to a /v1/channels/… route.
type viewerCall struct {
	id              *identity
	body            object
	channel, itemID string // decoded from the path
}

// serveExtension handles everything below /v1. Unknown routes answer 401 before 404: only Twitch viewers get in.
func (s *server) serveExtension(w http.ResponseWriter, r *http.Request, path string, body object) {
	id := s.authenticate(w, r)
	if id == nil {
		return
	}
	// Logged-out viewers (A-prefixed) can browse, and check out with Bits. Nothing else.
	mutation := r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodDelete
	if mutation && id.loggedOut() && !strings.HasSuffix(path, "/purchase") {
		sendError(w, http.StatusForbidden, "Log in to Twitch to use DimaFX")
		return
	}

	parts := strings.Split(strings.TrimPrefix(strings.TrimSuffix(path, "/"), "/"), "/")
	if len(parts) == 1 && strings.EqualFold(parts[0], "me") && isGet(r) {
		s.me(w, id)
		return
	}
	route := func(method, pattern string) bool {
		return (r.Method == method || method == http.MethodGet && r.Method == http.MethodHead) && matches(parts, pattern)
	}
	var handle func(http.ResponseWriter, *viewerCall)
	switch {
	case route(http.MethodGet, "channels/:/overlay-status"):
		handle = s.overlayStatus
	case route(http.MethodGet, "channels/:/items"):
		handle = s.items
	case route(http.MethodPatch, "channels/:/me/config"):
		handle = s.saveConfig
	case route(http.MethodPost, "channels/:/items/:/tts-check"):
		handle = s.checkSpeech
	case route(http.MethodPost, "channels/:/items/:/purchase"):
		handle = s.purchase
	case route(http.MethodPost, "channels/:/items/:/use-credit"):
		handle = s.useCredit
	case route(http.MethodPost, "channels/:/items/:/redeem"):
		handle = s.redeem
	default:
		sendStatus(w, http.StatusNotFound)
		return
	}
	call := &viewerCall{id: id, body: body}
	var ok bool
	if call.channel, ok = decodeSegmentText(parts[1]); ok && len(parts) == 5 {
		call.itemID, ok = decodeSegmentText(parts[3])
	}
	if !ok {
		sendStatus(w, http.StatusBadRequest)
		return
	}
	if call.channel != id.channelID {
		sendError(w, http.StatusForbidden, "Extension channel mismatch")
		return
	}
	handle(w, call)
}

// matches compares path segments with a pattern in which ":" stands for any non-empty segment.
func matches(parts []string, pattern string) bool {
	wanted := strings.Split(pattern, "/")
	if len(parts) != len(wanted) {
		return false
	}
	for i, want := range wanted {
		if want == ":" && parts[i] == "" || want != ":" && !strings.EqualFold(parts[i], want) {
			return false
		}
	}
	return true
}

func decodeSegmentText(segment string) (string, bool) {
	text, err := url.PathUnescape(segment)
	return text, err == nil && utf8.ValidString(text)
}

func (c *viewerCall) channelPath(rest string) string {
	return "/extensions/dimafx/internal/channels/" + encodeURIComponent(c.channel) + rest
}

func (c *viewerCall) itemPath(action string) string {
	return c.channelPath("/items/" + encodeURIComponent(c.itemID) + "/" + action)
}

// identityBody carries the verified IDs only. Whatever the caller claims about itself is ignored.
func (c *viewerCall) identityBody() map[string]any {
	body := map[string]any{}
	if c.id.userID != nil {
		body["userID"] = *c.id.userID
	}
	if c.id.opaqueUserID != nil {
		body["opaqueUserID"] = *c.id.opaqueUserID
	}
	return body
}

// forward copies the named request fields the caller sent, as they are.
func (c *viewerCall) forward(to map[string]any, names ...string) map[string]any {
	for _, name := range names {
		if value, present := c.body[name]; present {
			to[name] = value
		}
	}
	return to
}

func sendReply(w http.ResponseWriter, answer reply) {
	answer.fields["status"] = jsonNumber(answer.status)
	sendJSON(w, answer.status, answer.fields)
}

func (s *server) overlayStatus(w http.ResponseWriter, c *viewerCall) {
	w.Header().Set("Cache-Control", "no-store")
	path := c.channelPath("/overlay-status")
	// A logged-in viewer also gets their running cooldowns (meta.cooldowns). The verified IDs travel in the
	// body, never in a URL. Only older APIs without this route fall back to the plain status.
	if c.id.loggedIn() {
		answer := s.api.call(http.MethodPost, path, c.identityBody(), retryable)
		if answer.status != http.StatusNotFound && answer.status != http.StatusMethodNotAllowed {
			sendReply(w, answer)
			return
		}
	}
	sendReply(w, s.api.call(http.MethodGet, path, nil, retryable))
}

func (s *server) items(w http.ResponseWriter, c *viewerCall) {
	w.Header().Set("Cache-Control", "no-store")
	sendReply(w, s.api.call(http.MethodGet, c.channelPath("/items"), nil, retryable))
}

func (s *server) me(w http.ResponseWriter, id *identity) {
	if !id.shared() {
		data := map[string]any{"identityShared": false, "platform": "twitch", "channelID": id.channelID, "balance": 0, "inventory": nil}
		if id.opaqueUserID != nil {
			data["opaqueUserID"] = *id.opaqueUserID
		}
		sendJSON(w, http.StatusOK, map[string]any{"error": false, "status": 200, "data": data})
		return
	}
	answer := s.api.call(http.MethodPost, "/extensions/dimafx/internal/channels/"+encodeURIComponent(id.channelID)+
		"/viewers/"+encodeURIComponent(*id.userID)+"/init", map[string]any{}, once)
	data := map[string]any{"identityShared": true, "platform": "twitch", "channelID": id.channelID, "userID": *id.userID,
		"balance": balanceOf(answer.fields["data"])}
	if inventory, present := answer.fields["data"]; present {
		data["inventory"] = inventory
	}
	payload := map[string]any{}
	for name, value := range answer.fields {
		payload[name] = value
	}
	payload["status"], payload["data"] = answer.status, data
	sendJSON(w, answer.status, payload)
}

func (s *server) saveConfig(w http.ResponseWriter, c *viewerCall) {
	if !c.id.shared() {
		sendError(w, http.StatusForbidden, "Share your Twitch identity to save DimaFX preferences")
		return
	}
	sendReply(w, s.api.call(http.MethodPatch, c.channelPath("/viewers/"+encodeURIComponent(*c.id.userID)+"/config"),
		c.forward(map[string]any{}, "quickPurchasePriority", "quickPurchaseAction"), once))
}

func (s *server) checkSpeech(w http.ResponseWriter, c *viewerCall) {
	if !c.id.shared() || !c.id.loggedIn() {
		sendError(w, http.StatusForbidden, "Share your Twitch identity to submit viewer speech")
		return
	}
	answer := s.api.call(http.MethodPost, c.itemPath("tts-check"), c.forward(map[string]any{"userID": *c.id.userID}, "ttsText"), once)
	tooLong := answer.status == http.StatusBadRequest && answer.code() == "TTS_TOO_LONG"
	if answer.failed() && !tooLong && answer.status != http.StatusForbidden && answer.status != http.StatusTooManyRequests {
		sendJSON(w, http.StatusOK, map[string]any{"error": false, "status": 200, "data": map[string]any{"allowed": false, "reason": "unavailable"}})
		return
	}
	sendReply(w, answer)
}

func (s *server) purchase(w http.ResponseWriter, c *viewerCall) {
	body := c.forward(c.identityBody(), "sku", "action", "ttsText")
	body["identityShared"] = c.id.shared()
	again := once
	if raw, present := c.body["transactionReceipt"]; present {
		signed, reason := s.verifyReceipt(raw, c.id)
		if signed == nil {
			s.warnings.log(reason, s.now())
			sendJSON(w, http.StatusBadRequest, map[string]any{"error": true, "status": 400, "code": "INVALID_BITS_RECEIPT", "message": "Invalid Twitch Bits receipt"})
			return
		}
		result, paid, reason := s.twitch.confirm(signed, c.channel)
		if reason != "" {
			s.warnings.log(reason, s.now())
		}
		switch result {
		case pending:
			sendError(w, http.StatusServiceUnavailable, "Twitch confirmation pending. Retry this receipt.")
			return
		case mismatch:
			sendJSON(w, http.StatusForbidden, map[string]any{"error": true, "status": 403, "code": "INVALID_BITS_RECEIPT", "message": "Twitch transaction does not match this channel or product"})
			return
		}
		// The API recognizes a repeated Twitch transaction, so this purchase alone may be sent twice.
		body["bitsTransaction"], again = paid, retryable
	} else if !c.id.loggedIn() {
		sendError(w, http.StatusForbidden, "Log in to Twitch to use free DimaFX items")
		return
	}
	answer := s.api.call(http.MethodPost, c.itemPath("purchase"), body, again)
	if !c.id.shared() {
		answer.fields["data"] = withoutInventory(answer.fields["data"])
		if answer.fields["data"] == nil {
			delete(answer.fields, "data")
		}
	}
	sendReply(w, answer)
}

func (s *server) useCredit(w http.ResponseWriter, c *viewerCall) {
	if !c.id.shared() {
		sendError(w, http.StatusForbidden, "Share your Twitch identity to use DimaFX credits")
		return
	}
	sendReply(w, s.api.call(http.MethodPost, c.itemPath("use-credit"),
		c.forward(c.identityBody(), "action", "ttsText", "expectedPrice"), once))
}

func (s *server) redeem(w http.ResponseWriter, c *viewerCall) {
	if !c.id.shared() {
		sendError(w, http.StatusForbidden, "Share your Twitch identity to redeem saved items")
		return
	}
	sendReply(w, s.api.call(http.MethodPost, c.itemPath("redeem"), c.identityBody(), once))
}

// receiptWarnings logs at most one fixed reason per minute. Never a receipt, a token or a viewer detail.
type receiptWarnings struct {
	mu   sync.Mutex
	next time.Time
}

func (l *receiptWarnings) log(reason string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Before(l.next) {
		return
	}
	l.next = now.Add(time.Minute)
	log.Printf("DimaFX receipt check: %s", reason)
}
