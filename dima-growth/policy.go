package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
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
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed policy.sql
var policySchema string

const purchase = "credit_pack_purchased"

var dashboardActions = set("command_saved", "overlay_saved", "voice_selected", "editor_limit_reached")
var purposes = set("personalization", "same_product_offers", "cross_product_offers")
var errWrapDisabled = errors.New("recap disabled")

const insertProductSQL = `INSERT INTO growth_product_events(event_id,creator_ref,product,origin,product_action,occurred_at,fingerprint)
 VALUES($1,$2,'domdimabot',$3,$4,$5,$6) ON CONFLICT(event_id) DO NOTHING`
const deleteOldProductsSQL = `DELETE FROM growth_product_events WHERE event_id IN
 (SELECT event_id FROM growth_product_events WHERE occurred_at < $1 ORDER BY occurred_at LIMIT $2) AND occurred_at < $1`

func productOrigin(action string) string {
	if action == purchase {
		return "cdom_business"
	}
	return "cdom_product"
}

func eventRole(e Event) string {
	if e.Type != "product_action" {
		return "runtime"
	}
	return productOrigin(e.ProductAction)
}

func guardAnalytics(ctx context.Context, tx pgx.Tx, events []Event) error {
	var creators, visitors []string
	for _, e := range events {
		if e.CreatorRef != "" {
			creators = append(creators, e.CreatorRef)
		}
		if e.AnonRef != "" {
			visitors = append(visitors, e.AnonRef)
		}
	}
	if len(creators)+len(visitors) == 0 {
		return nil
	}
	var blocked bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM growth_preferences WHERE NOT product_analytics AND
 (creator_ref=ANY($1) OR creator_ref IN (SELECT creator_ref FROM growth_identity_links WHERE anon_ref=ANY($2))))`, creators, visitors).Scan(&blocked)
	if err != nil {
		return err
	}
	if blocked {
		return &conflictError{Index: -1, Reason: "identity unavailable"}
	}
	return nil
}

type preferences struct {
	Version         int64 `json:"version"`
	Analytics       bool  `json:"product_analytics"`
	Wrapped         bool  `json:"wrapped"`
	Personalization bool  `json:"personalization"`
	Same            bool  `json:"same_product_offers"`
	Cross           bool  `json:"cross_product_offers"`
}

// Require a complete snapshot for compare-and-set. Unknown, omitted, duplicate,
// null and non-boolean choices must never silently change a preference.
func parsePreferences(r io.Reader) (preferences, error) {
	var p preferences
	invalid := errors.New("invalid preference snapshot")
	dec := json.NewDecoder(r)
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return p, invalid
	}
	fields := map[string]*bool{"product_analytics": &p.Analytics, "wrapped": &p.Wrapped, "personalization": &p.Personalization, "same_product_offers": &p.Same, "cross_product_offers": &p.Cross}
	version := false
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return p, invalid
		}
		key, ok := k.(string)
		if !ok {
			return p, invalid
		}
		v, err := dec.Token()
		if err != nil {
			return p, invalid
		}
		if key == "version" && !version {
			n, ok := v.(json.Number)
			if !ok {
				return p, invalid
			}
			p.Version, err = strconv.ParseInt(string(n), 10, 53)
			if err != nil || p.Version < 0 {
				return p, invalid
			}
			version = true
			continue
		}
		field := fields[key]
		b, ok := v.(bool)
		if field == nil || !ok {
			return p, invalid
		}
		*field = b
		delete(fields, key)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || len(fields) > 0 || !version {
		return p, invalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return p, invalid
	}
	if !p.Analytics && (p.Personalization || p.Same || p.Cross || p.Wrapped) {
		return p, invalid
	}
	return p, nil
}

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readPreferences(ctx context.Context, q rowQuerier, ref string) (preferences, error) {
	var p preferences
	err := q.QueryRow(ctx, `SELECT version,product_analytics,wrapped,personalization_since IS NOT NULL,
 same_product_since IS NOT NULL,cross_product_since IS NOT NULL FROM growth_preferences WHERE creator_ref=$1`, ref).Scan(
		&p.Version, &p.Analytics, &p.Wrapped, &p.Personalization, &p.Same, &p.Cross)
	if errors.Is(err, pgx.ErrNoRows) {
		return preferences{Analytics: true, Wrapped: true}, nil
	}
	return p, err
}

func setPreferences(ctx context.Context, pool *pgxpool.Pool, ref string, p preferences) (preferences, error) {
	var result preferences
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// Serialize rare changes against account erasure and all linked ingestion.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", eraseLock); err != nil {
			return err
		}
		if err := guardErasure(ctx, tx, []Event{{CreatorRef: ref}}); err != nil {
			return err
		}
		current, err := readPreferences(ctx, tx, ref)
		if err != nil {
			return err
		}
		prior := current
		prior.Version = p.Version
		if prior == p && (p.Version == current.Version || p.Version+1 == current.Version) {
			result = current
			return nil
		}
		if p.Version != current.Version {
			return &conflictError{Index: -1, Reason: "stale preferences"}
		}
		// Existing grants keep their original start time across unrelated edits.
		_, err = tx.Exec(ctx, `INSERT INTO growth_preferences AS p
 (creator_ref,version,product_analytics,wrapped,personalization_since,same_product_since,cross_product_since) VALUES($1,$2,$3,$4,
 CASE WHEN $5 THEN statement_timestamp() END,CASE WHEN $6 THEN statement_timestamp() END,CASE WHEN $7 THEN statement_timestamp() END)
 ON CONFLICT(creator_ref) DO UPDATE SET version=excluded.version,product_analytics=excluded.product_analytics,wrapped=excluded.wrapped,
 personalization_since=CASE WHEN $5 THEN coalesce(p.personalization_since,excluded.personalization_since) END,
 same_product_since=CASE WHEN $6 THEN coalesce(p.same_product_since,excluded.same_product_since) END,
 cross_product_since=CASE WHEN $7 THEN coalesce(p.cross_product_since,excluded.cross_product_since) END`,
			ref, p.Version+1, p.Analytics, p.Wrapped, p.Personalization, p.Same, p.Cross)
		result = p
		result.Version++
		return err
	})
	return result, err
}

func roleKeys(c config) map[string][32]byte {
	keys := make(map[string][32]byte)
	for role, key := range map[string]string{"cdom_product": c.ProductKey, "cdom_business": c.BusinessKey, "preferences": c.PreferencesKey, "signals": c.SignalsKey, "provenance": c.ReadKey} {
		if key != "" {
			keys[role] = sha256.Sum256([]byte(key))
		}
	}
	return keys
}

func (s *server) policyRoutes(m *http.ServeMux) {
	for route, role := range map[string]string{
		"POST /v1/product-events":  "cdom_product",
		"POST /v1/business-events": "cdom_business",
		"GET /v1/preferences":      "preferences",
		"PUT /v1/preferences":      "preferences",
		"GET /v1/signals":          "signals",
		"GET /v1/provenance":       "provenance",
	} {
		m.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			hash, enabled := s.policyKeys[role]
			if !enabled {
				writeError(w, 503, "unavailable", "role unavailable")
				return
			}
			if !authorized(r, hash) {
				unauthorized(w)
				return
			}
			if role == "cdom_product" || role == "cdom_business" {
				if r.URL.RawQuery != "" {
					badPolicy(w)
					return
				}
				s.acceptEvents(w, r, role)
				return
			}
			store, ok := s.store.(*pgStore)
			if !ok || store.pool.Load() == nil {
				writeError(w, 503, "unavailable", "database not ready")
				return
			}
			pool := store.pool.Load()
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			var out any
			var err error
			if r.Method != "PUT" && r.ContentLength != 0 {
				badPolicy(w)
				return
			}
			if role == "provenance" {
				id := r.Header.Get("X-Event-ID")
				if len(r.Header.Values("X-Event-ID")) != 1 || !isLowerHex(id, 32) || (r.URL.RawQuery != "" && r.URL.RawQuery != "family=product") {
					badPolicy(w)
					return
				}
				out, err = provenance(ctx, pool, id, r.URL.RawQuery != "", s.now())
			} else {
				ref := r.Header.Get("X-Creator-Ref")
				if len(r.Header.Values("X-Creator-Ref")) != 1 || !isLowerHex(ref, 64) {
					badPolicy(w)
					return
				}
				if role == "signals" {
					purpose := strings.TrimPrefix(r.URL.RawQuery, "purpose=")
					if !purposes[purpose] || r.URL.RawQuery != "purpose="+purpose {
						badPolicy(w)
						return
					}
					out, err = signals(ctx, pool, ref, purpose, s.now())
				} else if r.URL.RawQuery != "" {
					badPolicy(w)
					return
				} else if r.Method == "PUT" {
					mt, params, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
					if e != nil || mt != "application/json" || (params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
						writeError(w, 415, "unsupported_media_type", "expected JSON")
						return
					}
					p, e := parsePreferences(http.MaxBytesReader(w, r.Body, 1024))
					if e != nil {
						badPolicy(w)
						return
					}
					out, err = setPreferences(ctx, pool, ref, p)
				} else {
					out, err = readPreferences(ctx, pool, ref)
				}
			}
			var conflict *conflictError
			switch {
			case errors.As(err, &conflict):
				writeError(w, 409, "conflict", conflict.Reason)
			case errors.Is(err, pgx.ErrNoRows):
				writeError(w, 404, "not_found", "event unavailable")
			case err != nil:
				slog.Error("policy query failed", "reason", safeErr(err))
				writeError(w, 503, "unavailable", "policy unavailable")
			default:
				writeJSON(w, 200, out)
			}
		})
	}
}

func badPolicy(w http.ResponseWriter) {
	writeError(w, 400, "invalid_request", "invalid policy request")
}

func signals(ctx context.Context, pool *pgxpool.Pool, ref, purpose string, now time.Time) (any, error) {
	rows, err := pool.Query(ctx, `SELECT product_action,count(*) FROM growth_signals
 WHERE creator_ref=$1 AND purpose=$2 AND occurred_at >= $3 GROUP BY product_action`, ref, purpose, historyStart(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var action string
		var n int64
		if err := rows.Scan(&action, &n); err != nil {
			return nil, err
		}
		counts[action] = n
	}
	return map[string]any{"product": "domdimabot", "purpose": purpose, "signals": counts}, rows.Err()
}
