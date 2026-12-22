package main

import (
	"embed"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Temporary Local Test only. The trace holds no raw messages, IDs, secrets, URLs or free-form strings, even if a
// client tries to supply them, and there is no public route to read it.

var (
	diagnosticEvents = words(`
	boot environment helper authorized identity features context visibility focus blur hidden visible pagehide
	pageshow online offline resize share.tap share.called share.granted share.unchanged share.silent share.throw
	catalog.tap catalog.called catalog.result catalog.error catalog.silent bits.tap bits.called bits.cancel
	bits.complete bits.silent bits.throw sdk.error script.error rejection csp blocked ready items overlay
	host.bootstrap host.auth host.identity host.bits host.products host.error host.transaction host.reload
	host.visibility host.other host.timeout receipt.pending receipt.result receipt.error receipt.ignored
	receipt.storage`)
	diagnosticFlags = words(`
	mobile supervisor twitchParent hostMobile android ios webview embedded secure visible focused online cookies
	madeGood blocked queued parent self native encoded panel viewer storage helper share bits catalog cancel
	complete enabled linked signedIn sameViewer sameChannel identityChanged tokenChanged serverLinked viewerId
	opaque trusted active everActive pointer connected available development devReported currency matched
	didConfirm didUseBits receipt own shared repeated persisted success pending test dark script auth error
	timeout network denied unsupported`)
	diagnosticLimits = map[string]int64{
		"width":   10000,
		"height":  10000,
		"chrome":  999,
		"os":      999,
		"touch":   50,
		"status":  599,
		"count":   1000,
		"amount":  10000,
		"delay":   3600000,
		"attempt": 1000,
		"version": 10000,
		"role":    4,
		"phase":   10,
	}
	diagnosticRun = regexp.MustCompile(`^[a-f0-9]{12}$`)
)

const diagnosticPolicy = "default-src 'none'; script-src 'self' https://extension-files.twitch.tv; style-src 'self'; " +
	"connect-src 'self' https://api.twitch.tv wss://pubsub-edge.twitch.tv; " +
	"frame-ancestors https://twitch.tv https://*.twitch.tv https://*.ext-twitch.tv https://*.twitch.tech; " +
	"base-uri 'none'; form-action 'none'"

//go:embed diagnostic
var diagnosticFiles embed.FS

func words(text string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(text) {
		set[word] = true
	}
	return set
}

// diagnostic is off unless DIMAFX_DIAGNOSTIC_CHANNEL_ID names the one channel being tested.
type diagnostic struct {
	channel string

	mu      sync.Mutex
	resetAt time.Time
	total   int
	counts  map[string]int
}

func newDiagnostic(channel string) *diagnostic {
	if !digits.MatchString(channel) {
		channel = ""
	}
	return &diagnostic{channel: channel, counts: map[string]int{}}
}

// allow limits a viewer to 90 batches a minute, and everybody together to 300.
func (d *diagnostic) allow(viewer string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !now.Before(d.resetAt) {
		clear(d.counts)
		d.total, d.resetAt = 0, now.Add(time.Minute)
	}
	if d.counts[viewer] >= 90 || d.total >= 300 {
		return false
	}
	d.counts[viewer]++
	d.total++
	return true
}

// serveDiagnostic answers the diagnostic's own routes and reports whether it did. path is lower case.
func (s *server) serveDiagnostic(w http.ResponseWriter, r *http.Request, path string) bool {
	if r.Method == http.MethodPost && path == "/v1/diagnostic" {
		if s.diagnostic.channel == "" {
			sendStatus(w, http.StatusNotFound)
		} else {
			s.recordDiagnostic(w, r)
		}
		return true
	}
	if s.diagnostic.channel == "" || !isGet(r) {
		return false
	}
	name, asset := strings.CutPrefix(path, "/diagnostic/")
	switch {
	case path == "/mobile.html" || path == "/panel.html":
		if state := r.URL.Query()["state"]; len(state) != 1 || !strings.EqualFold(state[0], "testing") {
			return false
		}
		name = "index.html"
	case !asset || name != "style.css" && name != "view.js" && name != "probe.js":
		return false
	}
	content, err := diagnosticFiles.ReadFile("diagnostic/" + name)
	if err != nil {
		return false
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", diagnosticPolicy)
	sendFile(w, name, content)
	return true
}

type diagnosticEvent struct {
	Seq   int64          `json:"seq"`
	Ms    int64          `json:"ms"`
	Event string         `json:"event"`
	Info  map[string]any `json:"info"`
}

func (s *server) recordDiagnostic(w http.ResponseWriter, r *http.Request) {
	viewer := s.authenticate(w, r)
	if viewer == nil {
		return
	}
	if viewer.channelID != s.diagnostic.channel || !viewer.loggedIn() {
		sendStatus(w, http.StatusForbidden)
		return
	}
	if !s.diagnostic.allow(*viewer.opaqueUserID, s.now()) {
		sendStatus(w, http.StatusTooManyRequests)
		return
	}
	run, trace := readTrace(w, r)
	if trace == nil {
		sendStatus(w, http.StatusBadRequest)
		return
	}
	line, _ := json.Marshal(struct {
		At          string            `json:"at"`
		Run         string            `json:"run"`
		Linked      bool              `json:"linked"`
		Broadcaster bool              `json:"broadcaster"`
		Trace       []diagnosticEvent `json:"trace"`
	}{s.now().UTC().Format("2006-01-02T15:04:05.000Z"), run, viewer.shared(), viewer.broadcaster, trace})
	log.Printf("DimaFX diagnostic D1 %s", line)
	sendStatus(w, http.StatusNoContent)
}

// readTrace returns the batch only when every event in it is made of known names and bounded numbers.
func readTrace(w http.ResponseWriter, r *http.Request) (string, []diagnosticEvent) {
	body, status := readJSON(w, r, 8<<10)
	var run string
	var batch []any
	if status != 0 || json.Unmarshal(body["run"], &run) != nil || !diagnosticRun.MatchString(run) ||
		json.Unmarshal(body["batch"], &batch) != nil || len(batch) < 1 || len(batch) > 12 {
		return "", nil
	}
	trace := make([]diagnosticEvent, 0, len(batch))
	for _, row := range batch {
		event, ok := cleanEvent(row)
		if !ok {
			return "", nil
		}
		trace = append(trace, event)
	}
	return run, trace
}

func cleanEvent(row any) (diagnosticEvent, bool) {
	fields, _ := row.(map[string]any)
	name, _ := fields["event"].(string)
	ms, msOK := wholeNumber(fields["ms"], 86_400_000)
	seq, seqOK := wholeNumber(fields["seq"], 10_000)
	info, infoOK := fields["info"].(map[string]any)
	if !diagnosticEvents[name] || !msOK || !seqOK || seq < 1 || !infoOK {
		return diagnosticEvent{}, false
	}
	for key, value := range info {
		if _, flag := value.(bool); flag && diagnosticFlags[key] {
			continue
		}
		limit, known := diagnosticLimits[key]
		if _, whole := wholeNumber(value, limit); !known || !whole {
			return diagnosticEvent{}, false
		}
	}
	return diagnosticEvent{seq, ms, name, info}, true
}
