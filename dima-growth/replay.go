package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed replay.sql
var replaySchema string

const (
	replayBatchBytes      = 48 << 10
	replayPreferenceBytes = 256
	replayBatchFrames     = 12
	replaySessionFrames   = 600
	replayMaxMS           = 30 * 60 * 1000
	replayMaxBoxes        = 32
	replayBoxBytes        = 9
	replayMaxVersion      = 1<<53 - 1
	replayTTL             = 7 * 24 * time.Hour
	// A session accepts new frames for its 30 minutes plus delivery slack.
	replayOpenFor   = 35 * time.Minute
	replayListLimit = 100
	replayTimeout   = 5 * time.Second
	// Rate and storage bounds per creator, plus a global safety net.
	replayRatePerMinute = 40
	replayRateKeys      = 10000
	replayDailySessions = 200
	replayDailyFrames   = 20000
	replayStoredFrames  = 2000000
	// Two-key advisory lock class; 1 and 2 belong to runtime and commercial IDs.
	replayLockClass = 3
	// Repeated clicks, matching the owner player.
	replayRepeatClicks = 3
	replayRepeatMS     = 2000
	replayRepeatRadius = 60
)

var replayPages = set("dashboard", "commands", "modules", "widgets", "chat-sound", "roulette", "clips", "chat-events",
	"triggers", "dimafx", "pet", "analytics", "timeline", "follows", "referrals", "redemptions", "tts", "follow-defense",
	"moderation", "library")

var replayKinds = set("open", "click", "move", "scroll", "change", "submit", "invalid", "error")

// Stored as one byte per box: append new roles, never reorder.
var replayRoles = [...]string{"nav", "heading", "panel", "button", "link", "toggle", "tab", "field", "select", "dialog",
	"save", "add", "edit", "delete", "cancel", "back", "help", "search", "filter", "play", "menu", "next"}

var replayRoleSet = set(replayRoles[:]...)

var replayRoleIndex = func() map[string]byte {
	m := make(map[string]byte, len(replayRoles))
	for i, r := range replayRoles {
		m[r] = byte(i)
	}
	return m
}()

var (
	errReplayRequest  = errors.New("invalid replay request")
	errReplayDisabled = errors.New("replay is not enabled")
	errReplayQuota    = errors.New("replay storage limit reached")
	errReplayCorrupt  = errors.New("stored replay frame is invalid")
)

type replayPreference struct {
	Enabled bool  `json:"enabled"`
	Version int64 `json:"version"`
}

// Box coordinates are normalized to the viewport (0..1000) and clipped to it.
type replayBox struct {
	Role string `json:"role"`
	X    int    `json:"x"`
	Y    int    `json:"y"`
	W    int    `json:"w"`
	H    int    `json:"h"`
}

func (b replayBox) valid() bool {
	return replayRoleSet[b.Role] && b.X >= 0 && b.Y >= 0 && b.W > 0 && b.H > 0 && b.X+b.W <= 1000 && b.Y+b.H <= 1000
}

type replayFrame struct {
	Seq    int         `json:"seq"`
	MS     int         `json:"ms"`
	Page   string      `json:"page"`
	Kind   string      `json:"kind"`
	Width  int         `json:"width"`
	Height int         `json:"height"`
	X      int         `json:"x"`
	Y      int         `json:"y"`
	Scroll int         `json:"scroll"`
	Boxes  []replayBox `json:"boxes"`
}

func (f replayFrame) equal(o replayFrame) bool {
	return f.Seq == o.Seq && f.MS == o.MS && f.Page == o.Page && f.Kind == o.Kind && f.Width == o.Width &&
		f.Height == o.Height && f.X == o.X && f.Y == o.Y && f.Scroll == o.Scroll && slices.Equal(f.Boxes, o.Boxes)
}

type replayBatch struct {
	Session string
	Version int64
	Frames  []replayFrame
}

// replaySession is the private shape: the API swaps creator_ref for a safe
// identity before the owner sees it.
type replaySession struct {
	ID         string    `json:"id"`
	CreatorRef string    `json:"creator_ref"`
	StartedAt  time.Time `json:"started_at"`
	DurationMS int       `json:"duration_ms"`
	FrameCount int       `json:"frame_count"`
	Clicks     int       `json:"clicks"`
	Errors     int       `json:"errors"`
	Repeats    int       `json:"repeats"`
	Pages      []string  `json:"pages"`
}

type replayDetail struct {
	replaySession
	Frames []replayFrame `json:"frames"`
}

type replayList struct {
	Sessions  []replaySession `json:"sessions"`
	Truncated bool            `json:"truncated"`
}

// replayStore is implemented by pgStore. Handlers answer 503 for a backend
// without it.
type replayStore interface {
	replayPreference(ctx context.Context, creator string) (replayPreference, error)
	setReplayPreference(ctx context.Context, creator string, want replayPreference) (replayPreference, error)
	recordReplay(ctx context.Context, creator string, batch replayBatch, now time.Time) error
	replaySessions(ctx context.Context, creator string, now time.Time) ([]replaySession, bool, error)
	// replaySession returns nil without an error when the session is not readable.
	replaySession(ctx context.Context, id string, now time.Time) (*replayDetail, error)
}

// validReplayID accepts only a lowercase random (version 4) UUID.
func validReplayID(s string) bool {
	if len(s) != 36 || s[14] != '4' || !strings.ContainsRune("89ab", rune(s[19])) {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
	}
	return true
}

// replayDecoder reads exactly the expected JSON shape. Unknown, missing,
// duplicate and null members, non-integer numbers and trailing data fail.
type replayDecoder struct{ *json.Decoder }

func newReplayDecoder(body []byte) replayDecoder {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	return replayDecoder{d}
}

func (d replayDecoder) delim(want json.Delim) bool {
	tok, err := d.Token()
	return err == nil && tok == want
}

func (d replayDecoder) object(fields map[string]func() bool) bool {
	if !d.delim('{') {
		return false
	}
	seen := 0
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return false
		}
		read := fields[key]
		if read == nil {
			return false
		}
		fields[key] = nil // a repeated member now fails
		if !read() {
			return false
		}
		seen++
	}
	return d.delim('}') && seen == len(fields)
}

func (d replayDecoder) array(max int, each func() bool) bool {
	if !d.delim('[') {
		return false
	}
	for n := 0; d.More(); n++ {
		if n == max || !each() {
			return false
		}
	}
	return d.delim(']')
}

func (d replayDecoder) integer(dst *int, lo, hi int) func() bool {
	var v int64
	decode := d.integer64(&v, int64(lo), int64(hi))
	return func() bool {
		if !decode() {
			return false
		}
		*dst = int(v)
		return true
	}
}

func (d replayDecoder) integer64(dst *int64, lo, hi int64) func() bool {
	return func() bool {
		tok, err := d.Token()
		n, ok := tok.(json.Number)
		if err != nil || !ok {
			return false
		}
		v, err := strconv.ParseInt(string(n), 10, 64)
		if err != nil || v < lo || v > hi {
			return false
		}
		*dst = v
		return true
	}
}

func (d replayDecoder) choice(dst *string, allowed map[string]bool) func() bool {
	return func() bool {
		tok, err := d.Token()
		s, ok := tok.(string)
		if err != nil || !ok || !allowed[s] {
			return false
		}
		*dst = s
		return true
	}
}

func (d replayDecoder) end() bool {
	_, err := d.Token()
	return err == io.EOF
}

func parseReplayPreference(body []byte) (replayPreference, error) {
	var p replayPreference
	d := newReplayDecoder(body)
	if !d.object(map[string]func() bool{
		"enabled": func() bool {
			tok, err := d.Token()
			v, ok := tok.(bool)
			p.Enabled = v
			return err == nil && ok
		},
		"version": d.integer64(&p.Version, 0, replayMaxVersion),
	}) || !d.end() {
		return replayPreference{}, errReplayRequest
	}
	return p, nil
}

func (d replayDecoder) box(f *replayFrame) func() bool {
	return func() bool {
		var b replayBox
		ok := d.object(map[string]func() bool{
			"role": d.choice(&b.Role, replayRoleSet),
			"x":    d.integer(&b.X, 0, 1000),
			"y":    d.integer(&b.Y, 0, 1000),
			"w":    d.integer(&b.W, 1, 1000),
			"h":    d.integer(&b.H, 1, 1000),
		})
		f.Boxes = append(f.Boxes, b)
		return ok && b.valid()
	}
}

func (d replayDecoder) frame(b *replayBatch) func() bool {
	return func() bool {
		f := replayFrame{Boxes: []replayBox{}}
		ok := d.object(map[string]func() bool{
			"seq":    d.integer(&f.Seq, 0, replaySessionFrames-1),
			"ms":     d.integer(&f.MS, 0, replayMaxMS),
			"page":   d.choice(&f.Page, replayPages),
			"kind":   d.choice(&f.Kind, replayKinds),
			"width":  d.integer(&f.Width, 1, 10000),
			"height": d.integer(&f.Height, 1, 10000),
			"x":      d.integer(&f.X, 0, 1000),
			"y":      d.integer(&f.Y, 0, 1000),
			"scroll": d.integer(&f.Scroll, 0, 100),
			"boxes":  func() bool { return d.array(replayMaxBoxes, d.box(&f)) },
		})
		b.Frames = append(b.Frames, f)
		return ok
	}
}

// parseReplayBatch accepts {session, version, frames} with 1..12 frames in
// strictly increasing seq order and nondecreasing elapsed time.
func parseReplayBatch(body []byte) (replayBatch, error) {
	var b replayBatch
	d := newReplayDecoder(body)
	ok := d.object(map[string]func() bool{
		"session": func() bool {
			tok, err := d.Token()
			s, ok := tok.(string)
			b.Session = s
			return err == nil && ok && validReplayID(s)
		},
		"version": d.integer64(&b.Version, 1, replayMaxVersion),
		"frames":  func() bool { return d.array(replayBatchFrames, d.frame(&b)) },
	}) && d.end()
	if !ok || len(b.Frames) == 0 {
		return replayBatch{}, errReplayRequest
	}
	for i := 1; i < len(b.Frames); i++ {
		if b.Frames[i].Seq <= b.Frames[i-1].Seq || b.Frames[i].MS < b.Frames[i-1].MS {
			return replayBatch{}, errReplayRequest
		}
	}
	return b, nil
}

func encodeReplayBoxes(boxes []replayBox) []byte {
	out := make([]byte, 0, len(boxes)*replayBoxBytes) // never nil: NOT NULL column
	for _, b := range boxes {
		out = append(out, replayRoleIndex[b.Role])
		for _, v := range [4]int{b.X, b.Y, b.W, b.H} {
			out = binary.BigEndian.AppendUint16(out, uint16(v))
		}
	}
	return out
}

func decodeReplayBoxes(raw []byte) ([]replayBox, error) {
	if len(raw)%replayBoxBytes != 0 || len(raw) > replayMaxBoxes*replayBoxBytes {
		return nil, errReplayCorrupt
	}
	out := make([]replayBox, 0, len(raw)/replayBoxBytes)
	for i := 0; i < len(raw); i += replayBoxBytes {
		if int(raw[i]) >= len(replayRoles) {
			return nil, errReplayCorrupt
		}
		u := func(at int) int { return int(binary.BigEndian.Uint16(raw[i+at:])) }
		b := replayBox{Role: replayRoles[raw[i]], X: u(1), Y: u(3), W: u(5), H: u(7)}
		if !b.valid() {
			return nil, errReplayCorrupt
		}
		out = append(out, b)
	}
	return out, nil
}

// summarizeReplay derives the list figures from frames in seq order. Errors
// include invalid input; pages keep first-visit order.
func summarizeReplay(s *replaySession, frames []replayFrame) {
	s.FrameCount, s.DurationMS, s.Clicks, s.Errors = len(frames), 0, 0, 0
	s.Pages = []string{}
	for _, f := range frames {
		s.DurationMS = max(s.DurationMS, f.MS)
		switch f.Kind {
		case "click":
			s.Clicks++
		case "error", "invalid":
			s.Errors++
		}
		if !slices.Contains(s.Pages, f.Page) {
			s.Pages = append(s.Pages, f.Page)
		}
	}
	s.Repeats = replayRepeats(frames)
}

// replayRepeats matches the owner player (admin replay-model.ts repeats):
// pointer presses are clicks not at (0,0). From a first press, consecutive
// presses extend the run while each stays on its page, within 2000 ms and
// 60 normalized units of that first press. A run of at least three counts
// once and the next run starts after it. A repeat is a sign, not proof of
// confusion.
func replayRepeats(frames []replayFrame) int {
	var presses []replayFrame
	for _, f := range frames {
		if f.Kind == "click" && (f.X > 0 || f.Y > 0) {
			presses = append(presses, f)
		}
	}
	n := 0
	for i := 0; i < len(presses); {
		a, j := presses[i], i+1
		for j < len(presses) {
			p := presses[j]
			dx, dy := p.X-a.X, p.Y-a.Y
			if p.Page != a.Page || p.MS-a.MS > replayRepeatMS || dx*dx+dy*dy > replayRepeatRadius*replayRepeatRadius {
				break
			}
			j++
		}
		if j-i < replayRepeatClicks {
			i++
			continue
		}
		n++
		i = j
	}
	return n
}

// replayLimiter allows 40 requests per creator in any minute (GCRA with a
// 1.5 s emission interval). It tracks a bounded number of creators and
// refuses new ones while full of recent callers.
type replayLimiter struct {
	mu   sync.Mutex
	next map[string]time.Time
}

func newReplayLimiter() *replayLimiter { return &replayLimiter{next: make(map[string]time.Time)} }

func (l *replayLimiter) allow(key string, now time.Time) bool {
	const interval = time.Minute / replayRatePerMinute
	l.mu.Lock()
	defer l.mu.Unlock()
	tat, known := l.next[key]
	if !known || tat.Before(now) {
		tat = now
	}
	if tat.Sub(now) > time.Minute-interval {
		return false
	}
	if !known && len(l.next) >= replayRateKeys {
		for k, t := range l.next {
			if !t.After(now) {
				delete(l.next, k)
			}
		}
		if len(l.next) >= replayRateKeys {
			return false
		}
	}
	l.next[key] = tat.Add(interval)
	return true
}

func (s *server) replayRoutes(mux *http.ServeMux) {
	limiter := newReplayLimiter()
	mux.HandleFunc("GET /v1/replay/preference", s.handleReplayPreference)
	mux.HandleFunc("PUT /v1/replay/preference", s.handleReplayPreference)
	mux.HandleFunc("POST /v1/replay", func(w http.ResponseWriter, r *http.Request) { s.handleReplayFrames(w, r, limiter) })
	mux.HandleFunc("GET /v1/replays", s.handleReplayList)
	mux.HandleFunc("GET /v1/replays/{id}", s.handleReplayDetail)
}

// replayCreator returns the single creator header, or "" when there is none.
func replayCreator(r *http.Request) (string, bool) {
	refs := r.Header.Values("X-Creator-Ref")
	if len(refs) == 0 {
		return "", true
	}
	if len(refs) != 1 || !isLowerHex(refs[0], 64) {
		return "", false
	}
	return refs[0], true
}

// replayWriter authorizes the API's preferences role for one creator.
func (s *server) replayWriter(w http.ResponseWriter, r *http.Request) (replayStore, string, bool) {
	hash, enabled := s.policyKeys["preferences"]
	if !enabled {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "role unavailable")
		return nil, "", false
	}
	if !authorized(r, hash) {
		unauthorized(w)
		return nil, "", false
	}
	creator, ok := replayCreator(r)
	if !ok || creator == "" || r.URL.RawQuery != "" || len(r.Header.Values("X-Event-ID")) != 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "one creator header and no query required")
		return nil, "", false
	}
	store, ok := s.store.(replayStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "replay unavailable")
		return nil, "", false
	}
	return store, creator, true
}

// replayReader authorizes the private read role. Only the list may name a creator.
func (s *server) replayReader(w http.ResponseWriter, r *http.Request, creatorAllowed bool) (replayStore, string, bool) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return nil, "", false
	}
	creator, ok := replayCreator(r)
	if !ok || (!creatorAllowed && creator != "") || r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.Header.Values("X-Event-ID")) != 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "no query or body, and a creator header only on the list")
		return nil, "", false
	}
	store, ok := s.store.(replayStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "replay unavailable")
		return nil, "", false
	}
	return store, creator, true
}

func readReplayJSON(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, bool) {
	if mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "body exceeds "+strconv.FormatInt(limit, 10)+" bytes")
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "could not read body")
		return nil, false
	}
	return body, true
}

func writeReplayError(w http.ResponseWriter, err error, what string) {
	var conflict *conflictError
	switch {
	case errors.As(err, &conflict):
		writeError(w, http.StatusConflict, "conflict", conflict.Reason)
	case errors.Is(err, errReplayDisabled):
		writeError(w, http.StatusForbidden, "forbidden", errReplayDisabled.Error())
	case errors.Is(err, errReplayQuota):
		writeError(w, http.StatusTooManyRequests, "rate_limited", errReplayQuota.Error())
	default:
		slog.Error(what+" failed", "reason", safeErr(err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "replay unavailable")
	}
}

func (s *server) handleReplayPreference(w http.ResponseWriter, r *http.Request) {
	store, creator, ok := s.replayWriter(w, r)
	if !ok {
		return
	}
	var want replayPreference
	if r.Method == http.MethodPut {
		body, ok := readReplayJSON(w, r, replayPreferenceBytes)
		if !ok {
			return
		}
		var err error
		if want, err = parseReplayPreference(body); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
	} else if r.ContentLength != 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "no body expected")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	var out replayPreference
	var err error
	if r.Method == http.MethodPut {
		out, err = store.setReplayPreference(ctx, creator, want)
	} else {
		out, err = store.replayPreference(ctx, creator)
	}
	if err != nil {
		writeReplayError(w, err, "replay preference")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleReplayFrames(w http.ResponseWriter, r *http.Request, limiter *replayLimiter) {
	store, creator, ok := s.replayWriter(w, r)
	if !ok {
		return
	}
	if !limiter.allow(creator, s.now()) {
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "replay rate limit exceeded")
		return
	}
	body, ok := readReplayJSON(w, r, replayBatchBytes)
	if !ok {
		return
	}
	batch, err := parseReplayBatch(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), replayTimeout)
	defer cancel()
	if err := store.recordReplay(ctx, creator, batch, s.now()); err != nil {
		writeReplayError(w, err, "replay ingest")
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) handleReplayList(w http.ResponseWriter, r *http.Request) {
	store, creator, ok := s.replayReader(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	sessions, truncated, err := store.replaySessions(ctx, creator, s.now())
	if err != nil {
		writeReplayError(w, err, "replay list")
		return
	}
	if sessions == nil {
		sessions = []replaySession{}
	}
	writeJSON(w, http.StatusOK, replayList{Sessions: sessions, Truncated: truncated})
}

func (s *server) handleReplayDetail(w http.ResponseWriter, r *http.Request) {
	store, _, ok := s.replayReader(w, r, false)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validReplayID(id) {
		writeError(w, http.StatusBadRequest, "invalid_request", "invalid replay id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := store.replaySession(ctx, id, s.now())
	if err != nil {
		writeReplayError(w, err, "replay detail")
		return
	}
	if out == nil {
		writeError(w, http.StatusNotFound, "not_found", "replay unavailable")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
