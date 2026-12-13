package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed experiment.sql
var experimentSchema string

//go:embed experiment_report.sql
var experimentReportSQL string

const (
	experimentOnboarding    = "onboarding_checklist_v1"
	envExperimentsEnabled   = "GROWTH_EXPERIMENTS_ENABLED"
	envOnboardingRollout    = "GROWTH_EXPERIMENT_ONBOARDING_CHECKLIST_V1_ROLLOUT"
	experimentMinimumPerArm = 100
	experimentBodyBytes     = 256
	experimentTimeout       = 5 * time.Second
	variantControl          = "control"
	variantTreatment        = "treatment"
	// Domain prefix for assignment hashes. Changing it reassigns everyone.
	experimentHashDomain = "dima-growth/experiment/v1/"
)

type experimentDef struct{ name, env string }

// Built-in experiments only. Their rollout comes from the environment at
// startup; producers can never name a variant or create an experiment.
var builtInExperiments = [...]experimentDef{{experimentOnboarding, envOnboardingRollout}}

// experimentConfig is comparable: Enabled is the global kill switch and
// Rollouts holds a percent per built-in experiment, in builtInExperiments order.
type experimentConfig struct {
	Enabled  bool
	Rollouts [len(builtInExperiments)]int
}

// loadExperimentConfig parses the kill switch and rollouts. Everything
// defaults to off. Errors name variables, never values.
func loadExperimentConfig(getenv func(string) string) (experimentConfig, error) {
	var c experimentConfig
	switch getenv(envExperimentsEnabled) {
	case "", "false":
	case "true":
		c.Enabled = true
	default:
		return c, errors.New(envExperimentsEnabled + ` must be "true" or "false"`)
	}
	for i, def := range builtInExperiments {
		v := getenv(def.env)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 || strconv.Itoa(n) != v {
			return c, errors.New(def.env + " must be an integer percent from 0 to 100")
		}
		c.Rollouts[i] = n
	}
	return c, nil
}

func experimentIndex(name string) (int, bool) {
	for i, def := range builtInExperiments {
		if def.name == name {
			return i, true
		}
	}
	return 0, false
}

// active reports whether the experiment may assign and expose at all.
func (c experimentConfig) active(i int) bool { return c.Enabled && c.Rollouts[i] > 0 }

// experimentHash is a domain-separated digest of the experiment and the
// producer's keyed (HMAC) creator pseudonym. It needs no stored state.
func experimentHash(domain, name, creatorRef string) uint64 {
	h := sha256.New()
	for _, part := range []string{experimentHashDomain + domain, name, creatorRef} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return binary.BigEndian.Uint64(h.Sum(nil)[:8])
}

// assignVariant is deterministic. Rollout and variant use independent hash
// domains: raising the rollout only adds creators and never changes the arm
// of a creator who was already included.
func assignVariant(name, creatorRef string, rollout int) (string, bool) {
	if rollout <= 0 || experimentHash("rollout", name, creatorRef)%100 >= uint64(rollout) {
		return "", false
	}
	if experimentHash("variant", name, creatorRef)&1 == 0 {
		return variantControl, true
	}
	return variantTreatment, true
}

// experimentStore is implemented by pgStore. Handlers answer 503 for a
// backend without it.
type experimentStore interface {
	// experimentState is read-only: whether the creator is erased or opted
	// out, and the variant of an existing exposure ("" if none).
	experimentState(ctx context.Context, name, ref string) (blocked bool, exposed string, err error)
	// exposeExperiment records the first exposure once and returns the stored
	// variant; blocked creators get ok=false and nothing is written.
	exposeExperiment(ctx context.Context, name, ref, variant string, now time.Time) (stored string, ok bool, err error)
	experimentReport(ctx context.Context, cfg experimentConfig, now time.Time) (*experimentsReport, error)
}

type experimentDecision struct {
	Variant *string `json:"variant"`
	Exposed bool    `json:"exposed"`
}

type experimentsReport struct {
	Window      experimentWindow    `json:"window"`
	Enabled     bool                `json:"enabled"`
	Experiments []experimentSummary `json:"experiments"`
}

type experimentWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type experimentSummary struct {
	Name           string          `json:"name"`
	Enabled        bool            `json:"enabled"`
	RolloutPercent int             `json:"rollout_percent"`
	MinimumPerArm  int             `json:"minimum_per_arm"`
	Ready          bool            `json:"ready"`
	Arms           []experimentArm `json:"arms"`
}

type experimentArm struct {
	Variant       string         `json:"variant"`
	Exposed       int64          `json:"exposed"`
	Activation24h experimentRate `json:"activation_24h"`
	RetentionD7   experimentRate `json:"retention_d7"`
	ConversionD30 experimentRate `json:"conversion_d30"`
}

type experimentRate struct {
	Eligible  int64    `json:"eligible"`
	Converted int64    `json:"converted"`
	Rate      *float64 `json:"rate"`
}

func (r *experimentRate) finish() {
	r.Rate = nil
	if r.Eligible > 0 {
		v := float64(r.Converted) / float64(r.Eligible)
		r.Rate = &v
	}
}

// newExperimentsReport lists every built-in experiment with both arms, so
// empty and disabled experiments still have every field.
func newExperimentsReport(cfg experimentConfig, now time.Time) *experimentsReport {
	to := now.UTC().Truncate(time.Microsecond)
	out := &experimentsReport{Window: experimentWindow{From: historyStart(to), To: to}, Enabled: cfg.Enabled,
		Experiments: make([]experimentSummary, 0, len(builtInExperiments))}
	for i, def := range builtInExperiments {
		out.Experiments = append(out.Experiments, experimentSummary{
			Name: def.name, Enabled: cfg.active(i), RolloutPercent: cfg.Rollouts[i], MinimumPerArm: experimentMinimumPerArm,
			Arms: []experimentArm{{Variant: variantControl}, {Variant: variantTreatment}},
		})
	}
	return out
}

// finish computes rates and readiness. Ready only says every outcome of
// every arm has reached the minimum sample; it never declares a winner.
func (e *experimentSummary) finish() {
	e.Ready = true
	for i := range e.Arms {
		a := &e.Arms[i]
		for _, r := range []*experimentRate{&a.Activation24h, &a.RetentionD7, &a.ConversionD30} {
			r.finish()
			if r.Eligible < int64(e.MinimumPerArm) {
				e.Ready = false
			}
		}
	}
}

const experimentStateSQL = `
SELECT EXISTS (SELECT FROM growth_erased WHERE digest=sha256(convert_to('creator:'||$2::text,'UTF8')))
    OR EXISTS (SELECT FROM growth_preferences WHERE creator_ref=$2 AND NOT product_analytics),
       coalesce((SELECT variant FROM growth_experiment_exposures WHERE experiment=$1 AND creator_ref=$2),'')`

const insertExposureSQL = `
INSERT INTO growth_experiment_exposures (experiment,creator_ref,creator_digest,variant,exposed_at)
VALUES ($1,$2,sha256(convert_to('creator:'||$2::text,'UTF8')),$3,$4)
ON CONFLICT (experiment,creator_ref) DO NOTHING`

// Hooks for store.go cleanup and erase.go.
const (
	deleteOldExposuresSQL = `
DELETE FROM growth_experiment_exposures WHERE (experiment,creator_ref) IN (
    SELECT experiment,creator_ref FROM growth_experiment_exposures WHERE exposed_at < $1 ORDER BY exposed_at LIMIT $2) AND exposed_at < $1`
	eraseExperimentsSQL = `DELETE FROM growth_experiment_exposures WHERE creator_digest=sha256(convert_to('creator:'||$1,'UTF8'))`
)

func (s *pgStore) experimentState(ctx context.Context, name, ref string) (bool, string, error) {
	pool := s.pool.Load()
	if pool == nil {
		return false, "", errNotReady
	}
	var blocked bool
	var variant string
	err := pool.QueryRow(ctx, experimentStateSQL, name, ref).Scan(&blocked, &variant)
	if blocked {
		variant = ""
	}
	return blocked, variant, err
}

func (s *pgStore) exposeExperiment(ctx context.Context, name, ref, variant string, now time.Time) (string, bool, error) {
	pool := s.pool.Load()
	if pool == nil {
		return "", false, errNotReady
	}
	at := now.UTC().Truncate(time.Microsecond)
	var stored string
	var ok bool
	var err error
	for attempt := 0; attempt < ingestAttempts; attempt++ {
		stored, ok = "", false
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// Shared with ingestion: erasure and preference changes hold the
			// exclusive lock, so the checks below see their committed result.
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock_shared($1)", eraseLock); err != nil {
				return err
			}
			var blocked bool
			var existing string
			if err := tx.QueryRow(ctx, experimentStateSQL, name, ref).Scan(&blocked, &existing); err != nil {
				return err
			}
			if blocked {
				return nil
			}
			if existing == "" {
				if _, err := tx.Exec(ctx, insertExposureSQL, name, ref, variant, at); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, `SELECT variant FROM growth_experiment_exposures WHERE experiment=$1 AND creator_ref=$2`,
					name, ref).Scan(&existing); err != nil {
					return err
				}
			}
			stored, ok = existing, true
			return nil
		})
		if err == nil || !retryable(err) || ctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return "", false, err
	}
	return stored, ok, nil
}

func (s *pgStore) experimentReport(ctx context.Context, cfg experimentConfig, now time.Time) (*experimentsReport, error) {
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	out := newExperimentsReport(cfg, now)
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	for i := range out.Experiments {
		e := &out.Experiments[i]
		rows, err := tx.Query(ctx, experimentReportSQL, e.Name, out.Window.To, out.Window.From)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var variant string
			var a experimentArm
			if err := rows.Scan(&variant, &a.Exposed, &a.Activation24h.Eligible, &a.Activation24h.Converted,
				&a.RetentionD7.Eligible, &a.RetentionD7.Converted, &a.ConversionD30.Eligible, &a.ConversionD30.Converted); err != nil {
				rows.Close()
				return nil, err
			}
			for j := range e.Arms {
				if e.Arms[j].Variant == variant {
					a.Variant = variant
					e.Arms[j] = a
				}
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		e.finish()
	}
	return out, tx.Commit(ctx)
}

func (s *server) experimentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/experiments/assign", func(w http.ResponseWriter, r *http.Request) { s.handleExperiment(w, r, false) })
	mux.HandleFunc("POST /v1/experiments/expose", func(w http.ResponseWriter, r *http.Request) { s.handleExperiment(w, r, true) })
	mux.HandleFunc("GET /v1/experiments", s.handleExperimentReport)
}

var errExperimentRequest = errors.New("invalid experiment request")

// parseExperimentRequest accepts exactly {"name":"<built-in>"}: no other,
// duplicate, null or non-string members and nothing after the object.
func parseExperimentRequest(body []byte) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return 0, errExperimentRequest
	}
	name, seen := "", false
	for dec.More() {
		k, err := dec.Token()
		if err != nil || k != "name" || seen {
			return 0, errExperimentRequest
		}
		v, err := dec.Token()
		s, ok := v.(string)
		if err != nil || !ok {
			return 0, errExperimentRequest
		}
		name, seen = s, true
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || !seen {
		return 0, errExperimentRequest
	}
	if _, err := dec.Token(); err != io.EOF {
		return 0, errExperimentRequest
	}
	i, ok := experimentIndex(name)
	if !ok {
		return 0, errExperimentRequest
	}
	return i, nil
}

func (s *server) handleExperiment(w http.ResponseWriter, r *http.Request, expose bool) {
	hash, enabled := s.policyKeys["cdom_product"]
	if !enabled {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "role unavailable")
		return
	}
	if !authorized(r, hash) {
		unauthorized(w)
		return
	}
	ref := r.Header.Get("X-Creator-Ref")
	if r.URL.RawQuery != "" || len(r.Header.Values("X-Creator-Ref")) != 1 || !isLowerHex(ref, 64) {
		writeError(w, http.StatusBadRequest, "invalid_request", "one creator header and no query required")
		return
	}
	if mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, experimentBodyBytes))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "body exceeds 256 bytes")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "could not read body")
		return
	}
	i, err := parseExperimentRequest(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	none := experimentDecision{}
	// Disabled or outside the rollout: answer without touching storage.
	if !s.experiments.active(i) {
		writeJSON(w, http.StatusOK, none)
		return
	}
	name := builtInExperiments[i].name
	variant, included := assignVariant(name, ref, s.experiments.Rollouts[i])
	if !included {
		writeJSON(w, http.StatusOK, none)
		return
	}
	store, ok := s.store.(experimentStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "experiments unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), experimentTimeout)
	defer cancel()
	var out experimentDecision
	if expose {
		stored, allowed, err := store.exposeExperiment(ctx, name, ref, variant, s.now())
		if err != nil {
			slog.Error("experiment exposure failed", "reason", safeErr(err))
			writeError(w, http.StatusServiceUnavailable, "unavailable", "experiments unavailable")
			return
		}
		if allowed {
			out = experimentDecision{Variant: &stored, Exposed: true}
		}
	} else {
		blocked, exposed, err := store.experimentState(ctx, name, ref)
		if err != nil {
			slog.Error("experiment assignment failed", "reason", safeErr(err))
			writeError(w, http.StatusServiceUnavailable, "unavailable", "experiments unavailable")
			return
		}
		if !blocked {
			// An earlier exposure keeps its recorded arm.
			if exposed != "" {
				variant = exposed
			}
			out = experimentDecision{Variant: &variant, Exposed: exposed != ""}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleExperimentReport(w http.ResponseWriter, r *http.Request) {
	if !authorized(r, s.readHash) {
		unauthorized(w)
		return
	}
	if r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.Header.Values("X-Creator-Ref")) != 0 || len(r.Header.Values("X-Event-ID")) != 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "experiments take no parameters")
		return
	}
	store, ok := s.store.(experimentStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "experiments unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), summaryTimeout)
	defer cancel()
	out, err := store.experimentReport(ctx, s.experiments, s.now())
	if err != nil {
		slog.Error("experiment report failed", "reason", safeErr(err))
		writeError(w, http.StatusServiceUnavailable, "unavailable", "experiments unavailable")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
