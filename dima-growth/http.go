package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	ingestTimeout  = 10 * time.Second
	summaryTimeout = 20 * time.Second
	healthTimeout  = 2 * time.Second
	defaultDays    = 30
	maxDays        = 1827 // maximum days in five years, clipped to retained UTC dates
)

// backend is what the handlers need from storage; tests use a fake.
type backend interface {
	erase(context.Context, string) error
	ready(ctx context.Context) error
	ingest(ctx context.Context, events []Event) (ingestResult, error)
	ingestCommercial(ctx context.Context, events []commercialEvent) (ingestResult, error)
	commercial(ctx context.Context, days int, now time.Time) (*commercialReport, error)
	insights(ctx context.Context, days int, now time.Time) (*insightsReport, error)
	engagement(ctx context.Context, days int, now time.Time, creator string) (*engagementReport, error)
	summary(ctx context.Context, days int, now time.Time) (*summary, error)
	ecosystem(ctx context.Context, now time.Time) (*ecosystemReport, error)
}

type server struct {
	experiments  experimentConfig
	policyKeys   map[string][32]byte
	eraseEnabled bool
	eraseHash    [32]byte
	store        backend
	ingestHash   [32]byte
	readHash     [32]byte
	now          func() time.Time
	wrap         atomic.Pointer[http.HandlerFunc] // set once the database is ready
}

func newServer(cfg config, store backend) *server {
	return &server{
		experiments:  cfg.Experiments,
		policyKeys:   roleKeys(cfg),
		eraseEnabled: cfg.EraseKey != "", eraseHash: sha256.Sum256([]byte(cfg.EraseKey)),
		store:      store,
		ingestHash: sha256.Sum256([]byte(cfg.IngestKey)),
		readHash:   sha256.Sum256([]byte(cfg.ReadKey)),
		now:        time.Now,
	}
}

func (s *server) setWrap(h http.HandlerFunc) { s.wrap.Store(&h) }

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /v1/creator", s.handleErase)
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("POST /v1/events", s.handleEvents)
	mux.HandleFunc("GET /v1/summary", s.handleSummary)
	mux.HandleFunc("GET /v1/ecosystem", s.handleEcosystem)
	mux.HandleFunc("GET /v1/commercial", s.handleCommercial)
	mux.HandleFunc("GET /v1/insights", s.handleInsights)
	mux.HandleFunc("GET /v1/engagement", s.handleEngagement)
	mux.HandleFunc("POST /v1/commercial/events", s.handleCommercialEvents)
	mux.HandleFunc("GET /v1/wrap", s.handleWrap)
	s.policyRoutes(mux)
	s.experimentRoutes(mux)
	s.creatorRoutes(mux)
	s.creatorHealthRoutes(mux)
	mux.HandleFunc("GET /v1/creator-timeline", s.handleCreatorTimeline)
	s.replayRoutes(mux)
	return mux
}

// authorized compares SHA-256 digests in constant time, so neither the key
// nor its length leaks through timing.
func authorized(r *http.Request, want [32]byte) bool {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return false
	}
	const prefix = "bearer "
	v := values[0]
	if len(v) <= len(prefix) || !strings.EqualFold(v[:len(prefix)], prefix) {
		return false
	}
	got := sha256.Sum256([]byte(v[len(prefix):]))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), healthTimeout)
	defer cancel()
	if err := s.store.ready(ctx); err != nil || s.wrap.Load() == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.ingestHash) {
		unauthorized(w)
		return
	}
	s.acceptEvents(w, r, "runtime")
}

func readEventBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "body exceeds 65536 bytes")
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "could not read body")
		return nil, false
	}
	return body, true
}

func (s *server) acceptEvents(w http.ResponseWriter, r *http.Request, role string) {
	body, ok := readEventBody(w, r)
	if !ok {
		return
	}
	events, err := parseEvents(body, s.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	for _, e := range events {
		if role != eventRole(e) {
			writeError(w, 400, "invalid_request", "event is not permitted on this route")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), ingestTimeout)
	defer cancel()
	res, err := s.store.ingest(ctx, events)
	writeIngestResult(w, len(events), res, err)
}

func writeIngestResult(w http.ResponseWriter, count int, res ingestResult, err error) {
	if err != nil {
		var conflict *conflictError
		switch {
		case errors.As(err, &conflict):
			writeError(w, http.StatusConflict, "conflict", conflict.Error())
		case errors.Is(err, errNotReady):
			writeError(w, http.StatusServiceUnavailable, "unavailable", "database not ready")
		default:
			slog.Error("ingest failed", "events", count, "reason", safeErr(err))
			writeError(w, http.StatusInternalServerError, "internal", "events were not stored")
		}
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) handleSummary(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	days, msg := parseDays(r)
	if msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_request", msg)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := s.store.summary(ctx, days, s.now())
	if err != nil {
		if errors.Is(err, errNotReady) {
			writeError(w, http.StatusServiceUnavailable, "unavailable", "database not ready")
			return
		}
		slog.Error("summary failed", "days", days, "reason", safeErr(err))
		writeError(w, http.StatusInternalServerError, "internal", "summary unavailable")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleEcosystem(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	if r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.Header.Values("X-Creator-Ref")) != 0 || len(r.Header.Values("X-Event-ID")) != 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "ecosystem takes no parameters")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := s.store.ecosystem(ctx, s.now())
	if err != nil {
		slog.Error("ecosystem query failed", "reason", safeErr(err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "ecosystem unavailable")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleWrap(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	h := s.wrap.Load()
	if h == nil {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "database not ready")
		return
	}
	(*h)(w, r)
}

// parseDays accepts only ?days=N with N in 1..1827 (default 30).
func parseDays(r *http.Request) (int, string) {
	q := r.URL.Query()
	for k := range q {
		if k != "days" {
			return 0, "unknown query parameter"
		}
	}
	vals, ok := q["days"]
	if !ok {
		return defaultDays, ""
	}
	if len(vals) != 1 || len(vals[0]) == 0 || len(vals[0]) > 4 || vals[0][0] == '0' {
		return 0, "days must be an integer from 1 to 1827"
	}
	for _, c := range []byte(vals[0]) {
		if c < '0' || c > '9' {
			return 0, "days must be an integer from 1 to 1827"
		}
	}
	n, err := strconv.Atoi(vals[0])
	if err != nil || n < 1 || n > maxDays {
		return 0, "days must be an integer from 1 to 1827"
	}
	return n, ""
}

func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="dima-growth"`)
	writeError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Owner reports accept only the four canonical window choices.
func reportDays(w http.ResponseWriter, r *http.Request) (int, bool) {
	return windowDays(w, r, false)
}

func windowDays(w http.ResponseWriter, r *http.Request, creatorAllowed bool) (int, bool) {
	days, msg := parseDays(r)
	if r.ContentLength != 0 || (!creatorAllowed && len(r.Header.Values("X-Creator-Ref")) != 0) || len(r.Header.Values("X-Event-ID")) != 0 ||
		msg != "" || (days != 7 && days != 30 && days != 90 && days != 365) ||
		(r.URL.RawQuery != "" && r.URL.RawQuery != "days="+strconv.Itoa(days)) {
		writeError(w, 400, "invalid_request", "expected only days=7, 30, 90 or 365")
		return 0, false
	}
	return days, true
}

func (s *server) handleInsights(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	days, valid := reportDays(w, r)
	if !valid {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := s.store.insights(ctx, days, s.now())
	if err != nil {
		slog.Error("insights query failed", "reason", safeErr(err))
		writeError(w, 503, "unavailable", "insights unavailable")
		return
	}
	writeJSON(w, 200, out)
}

func (s *server) handleEngagement(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	days, ok := windowDays(w, r, true)
	if !ok {
		return
	}
	var creator string
	if refs := r.Header.Values("X-Creator-Ref"); len(refs) > 0 {
		if len(refs) != 1 || !isLowerHex(refs[0], 64) {
			writeError(w, 400, "invalid_request", "invalid creator header")
			return
		}
		creator = refs[0]
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	report, err := s.store.engagement(ctx, days, s.now(), creator)
	if err != nil {
		slog.Error("stream engagement query failed", "reason", safeErr(err))
		writeError(w, 503, "unavailable", "stream engagement unavailable")
		return
	}
	writeJSON(w, 200, report)
}
