package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	reviewCookie     = "__Secure-dimafx-review"
	reviewSessionTTL = 2 * time.Hour
	reviewOrigin     = "https://dimafx.domdimabot.com"
	reviewPolicy     = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
		"media-src 'self' blob:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
)

//go:embed review
var reviewFiles embed.FS

var (
	hexKey          = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reviewCookieKey = regexp.MustCompile(`(?:^|;\s*)` + reviewCookie + `=([a-f0-9]{64})(?:;|$)`)
	// Open to anyone with the link; the rest needs a session.
	reviewEntry  = map[string]string{"/": "entry.html", "/entry-style": "entry.css", "/entry-script": "entry.js"}
	reviewPortal = map[string]string{"/portal": "portal.html", "/script": "portal.js", "/style": "portal.css"}
)

// review serves the private review sandbox. It has no Twitch or dashboard credentials and never proxies an API
// request. A review team can reuse the invitation. Sessions are independent, short-lived and only in memory, so
// a restart (which is also how an invitation is rotated) revokes them all.
type review struct {
	now        func() time.Time
	configured bool
	digest     []byte
	expires    time.Time

	mu       sync.Mutex
	sessions map[string]time.Time
	resetAt  time.Time
	refused  int
}

func newReview(cfg config, now func() time.Time) *review {
	v := &review{now: now, sessions: map[string]time.Time{}}
	until, err := strconv.ParseInt(strings.TrimSpace(cfg.reviewUntil), 10, 64)
	if err != nil || !hexKey.MatchString(cfg.reviewDigest) {
		return v
	}
	v.digest, _ = hex.DecodeString(cfg.reviewDigest)
	v.expires = time.UnixMilli(until)
	v.configured = !v.expires.After(now().Add(31 * 24 * time.Hour))
	return v
}

func (v *review) serve(w http.ResponseWriter, r *http.Request, path string) {
	h := w.Header()
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", reviewPolicy)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	if !v.configured || !v.now().Before(v.expires) {
		sendStatus(w, http.StatusNotFound)
		return
	}
	post := r.Method == http.MethodPost
	if post && r.Header.Get("Origin") != reviewOrigin {
		sendStatus(w, http.StatusForbidden)
		return
	}
	path = strings.ToLower(path)
	session := ""
	if match := reviewCookieKey.FindStringSubmatch(r.Header.Get("Cookie")); match != nil {
		session = match[1]
	}
	switch {
	case isGet(r) && reviewEntry[path] != "":
		sendReviewFile(w, reviewEntry[path])
	case post && path == "/exchange":
		v.exchange(w, r, session)
	case post && path == "/logout":
		v.mu.Lock()
		delete(v.sessions, session)
		v.mu.Unlock()
		http.SetCookie(w, sessionCookie("", -1, time.Unix(0, 0)))
		sendStatus(w, http.StatusNoContent)
	case !v.active(session):
		sendStatus(w, http.StatusUnauthorized)
	case isGet(r) && path == "/session":
		sendStatus(w, http.StatusNoContent)
	case isGet(r) && reviewPortal[path] != "":
		sendReviewFile(w, reviewPortal[path])
	default:
		sendStatus(w, http.StatusNotFound)
	}
}

// exchange turns the invitation key into a session. Refusals are limited; a valid key always gets through.
func (v *review) exchange(w http.ResponseWriter, r *http.Request, previous string) {
	var key []byte
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	encoding := r.Header.Get("Content-Encoding")
	if mediaType == "text/plain" && (encoding == "" || strings.EqualFold(encoding, "identity")) {
		key, _ = readBody(w, r, 64)
	}
	sum := sha256.Sum256(key)
	valid := hexKey.Match(key) && subtle.ConstantTimeCompare(sum[:], v.digest) == 1

	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if !now.Before(v.resetAt) {
		v.resetAt, v.refused = now.Add(time.Minute), 0
	}
	if !valid {
		v.refused++
		if v.refused > 120 {
			sendStatus(w, http.StatusTooManyRequests)
		} else {
			sendStatus(w, http.StatusForbidden)
		}
		return
	}
	if !now.Before(v.expires) {
		sendStatus(w, http.StatusForbidden)
		return
	}
	for id, until := range v.sessions {
		if !until.After(now) {
			delete(v.sessions, id)
		}
	}
	delete(v.sessions, previous)
	if len(v.sessions) >= 128 {
		sendStatus(w, http.StatusTooManyRequests)
		return
	}
	random := make([]byte, 32)
	_, _ = rand.Read(random) // never fails: Go aborts the program instead
	id := hex.EncodeToString(random)
	life := min(reviewSessionTTL, v.expires.Sub(now))
	v.sessions[id] = now.Add(life)
	http.SetCookie(w, sessionCookie(id, int(life/time.Second), now.Add(life)))
	sendStatus(w, http.StatusNoContent)
}

func (v *review) active(session string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.sessions[session].After(v.now()) {
		return true
	}
	delete(v.sessions, session)
	return false
}

func sessionCookie(id string, maxAge int, expires time.Time) *http.Cookie {
	return &http.Cookie{Name: reviewCookie, Value: id, Path: "/review/", MaxAge: maxAge, Expires: expires,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode}
}

func sendReviewFile(w http.ResponseWriter, name string) {
	content, err := reviewFiles.ReadFile("review/" + name)
	if err != nil {
		sendStatus(w, http.StatusNotFound)
		return
	}
	sendFile(w, name, content)
}
