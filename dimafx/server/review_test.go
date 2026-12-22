package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var invitation = strings.Repeat("0123456789abcdef", 4)

func invited(t *testing.T, digest string, expires time.Time) *lab {
	return newLab(t, map[string]string{"DIMAFX_REVIEW_SHA256": digest, "DIMAFX_REVIEW_UNTIL_MS": strconv.FormatInt(expires.UnixMilli(), 10)})
}

func digestOf(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (l *lab) exchange(key string, headers ...string) *httptest.ResponseRecorder {
	return l.request("POST", "/review/exchange", "", key, append([]string{"Content-Type", "text/plain;charset=UTF-8", "Origin", reviewOrigin}, headers...)...)
}

func (l *lab) open(path, cookie string) *httptest.ResponseRecorder {
	return l.request("GET", "/review/"+path, "", nil, "Cookie", cookie)
}

func cookieOf(w *httptest.ResponseRecorder) string {
	cookie, _, _ := strings.Cut(w.Header().Get("Set-Cookie"), ";")
	return cookie
}

func TestAbsentInvalidAndExpiredInvitationsFailClosed(t *testing.T) {
	now := time.Now()
	for name, l := range map[string]*lab{
		"absent": invited(t, "", now.Add(time.Minute)), "invalid": invited(t, "invalid", now.Add(time.Minute)), "upper case": invited(t, strings.ToUpper(digestOf(invitation)), now.Add(time.Minute)),
		"expired": invited(t, digestOf(invitation), now.Add(-time.Millisecond)), "too long": invited(t, digestOf(invitation), now.Add(33*24*time.Hour)),
		"no expiry": newLab(t, map[string]string{"DIMAFX_REVIEW_SHA256": digestOf(invitation)}),
	} {
		expect(t, name, l.open("", ""), 404)
		expect(t, name, l.open("portal", ""), 404)
		expect(t, name, l.exchange(invitation), 404)
	}
}

func TestReviewerAccessIsIsolatedAndRevocable(t *testing.T) {
	l := invited(t, digestOf(invitation), time.Now().Add(24*time.Hour))
	landing := l.open("", "")
	if landing.Code != 200 || !strings.Contains(landing.Body.String(), "/review/entry-script") || strings.Contains(landing.Body.String(), digestOf(invitation)) {
		t.Fatalf("landing %d", landing.Code)
	}
	expect(t, "without the slash", l.request("GET", "/review", "", nil), 200)
	for _, path := range []string{"session", "portal", "style", "script", "other"} {
		expect(t, path, l.open(path, ""), 401)
	}
	expect(t, "foreign origin", l.exchange(invitation, "Origin", "https://other.invalid"), 403)
	expect(t, "no origin", l.exchange(invitation, "Origin", ""), 403)
	expect(t, "digest is not the key", l.exchange(digestOf(invitation)), 403)
	expect(t, "upper case", l.exchange(strings.ToUpper(invitation)), 403)
	expect(t, "too large", l.exchange(strings.Repeat("x", 4096)), 403)
	expect(t, "with a newline", l.exchange(invitation+"\n"), 403)
	expect(t, "JSON", l.exchange(invitation, "Content-Type", "application/json"), 403)
	expect(t, "compressed", l.exchange(invitation, "Content-Encoding", "gzip"), 403)

	accepted := l.exchange(invitation)
	expect(t, "invitation", accepted, 204)
	header := accepted.Header().Get("Set-Cookie")
	for _, attribute := range []string{"Secure", "SameSite=Strict", "HttpOnly", "Path=/review/", "Max-Age=7200", "Expires="} {
		if !strings.Contains(header, attribute) {
			t.Errorf("cookie lacks %s: %s", attribute, header)
		}
	}
	first, second := cookieOf(accepted), cookieOf(l.exchange(invitation))
	if first == second {
		t.Fatal("sessions must be independent")
	}
	expect(t, "altered cookie", l.open("session", first+"0"), 401)
	expect(t, "among others", l.open("session", "a=b; "+first+"; c=d"), 204)
	for path, kind := range map[string]string{"portal": "text/html", "style": "text/css", "script": "javascript"} {
		w := l.open(path, first)
		h := w.Header()
		if w.Code != 200 || w.Body.Len() < 100 || !strings.Contains(h.Get("Content-Type"), kind) || h.Get("Access-Control-Allow-Origin") != "" ||
			!strings.Contains(h.Get("Cache-Control"), "no-store") || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
			h.Get("Referrer-Policy") != "no-referrer" || h.Get("X-Frame-Options") != "DENY" || h.Get("X-Robots-Tag") == "" {
			t.Errorf("%s: %d %v", path, w.Code, h)
		}
	}
	expect(t, "unknown", l.open("other", first), 404)
	expect(t, "no production privileges", l.request("GET", "/v1/me", "", nil, "Cookie", first), 401)
	logout := func(origin string) *httptest.ResponseRecorder {
		return l.request("POST", "/review/logout", "", nil, "Cookie", first, "Origin", origin)
	}
	expect(t, "foreign logout", logout("https://other.invalid"), 403)
	out := logout(reviewOrigin)
	expect(t, "logout", out, 204)
	if header := out.Header().Get("Set-Cookie"); !strings.Contains(header, "Max-Age=0") || !strings.Contains(header, "Path=/review/") {
		t.Errorf("logout cookie %s", header)
	}
	expect(t, "after logout", l.open("session", first), 401)
	expect(t, "the other reviewer", l.open("session", second), 204)

	for range 120 {
		l.exchange("invalid")
	}
	expect(t, "limited", l.exchange("bad"), 429)
	expect(t, "a valid key still works", l.exchange(invitation), 204)
	l.clock = l.clock.Add(time.Minute)
	expect(t, "new minute", l.exchange("bad"), 403)
}

func TestSessionsAreReplacedCappedAndExpire(t *testing.T) {
	l := invited(t, digestOf(invitation), time.Now().Add(time.Minute))
	first := cookieOf(l.exchange(invitation))
	renewed := l.exchange(invitation, "Cookie", first)
	next := cookieOf(renewed)
	expect(t, "replaced", l.open("session", first), 401)
	expect(t, "current", l.open("session", next), 204)
	if age, _ := strconv.Atoi(regexp.MustCompile(`Max-Age=(\d+)`).FindStringSubmatch(renewed.Header().Get("Set-Cookie"))[1]); age > 60 {
		t.Errorf("a session outlives its invitation: %d s", age)
	}
	l.clock = l.clock.Add(61 * time.Second)
	expect(t, "expired portal", l.open("portal", next), 404)
	expect(t, "expired landing", l.open("", next), 404)

	long := invited(t, digestOf(invitation), time.Now().Add(24*time.Hour))
	cookie := cookieOf(long.exchange(invitation))
	for i := 1; i < 128; i++ {
		expect(t, fmt.Sprint(i), long.exchange(invitation), 204)
	}
	expect(t, "full", long.exchange(invitation), 429)
	expect(t, "own session can be replaced when full", long.exchange(invitation, "Cookie", cookie), 204)
	long.clock = long.clock.Add(2 * time.Hour)
	expect(t, "session over", long.open("portal", cookie), 401)
	expect(t, "old sessions make room", long.exchange(invitation), 204)
}

// The format of the live invitation: a 64-character key, its SHA-256 and an expiry in milliseconds.
func TestLiveInvitationExpiryIsAccepted(t *testing.T) {
	expires := time.Date(2027, 1, 16, 2, 45, 2, 0, time.UTC)
	l := invited(t, digestOf(invitation), expires)
	for _, at := range []time.Time{time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC), expires.Add(-time.Second)} {
		l.clock = at
		restarted := newServer(l.cfg, l, func() time.Time { return l.clock })
		l.server = restarted
		expect(t, at.String(), l.exchange(invitation), 204)
	}
	l.clock = expires
	expect(t, "at the expiry", l.exchange(invitation), 404)
}
