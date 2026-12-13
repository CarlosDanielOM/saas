package main

import (
	"context"
	_ "embed"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed wrap.sql
var wrapSchema string

// Claim each event once in the parent transaction. Group the new IDs in SQL
// to take one round trip per batch, even when many events share the same day.
func recordWrap(ctx context.Context, tx pgx.Tx, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
WITH activity AS MATERIALIZED (
    SELECT creator_ref, (occurred_at AT TIME ZONE 'UTC')::date AS day,
           platform, channel_ref, module, stream_ref, activity_count
    FROM growth_events
    WHERE event_id=ANY($1) AND type IN ('module_used','stream_ended') AND creator_ref IS NOT NULL
), daily AS (
    INSERT INTO growth_wrap_daily (creator_ref,day,platform,channel_ref,module,uses)
    SELECT creator_ref,day,platform,channel_ref,module,sum(activity_count)
    FROM activity WHERE module IS NOT NULL GROUP BY 1,2,3,4,5 ORDER BY 1,2,3,4,5
    ON CONFLICT (creator_ref,day,platform,channel_ref,module)
    DO UPDATE SET uses=growth_wrap_daily.uses + EXCLUDED.uses
)
INSERT INTO growth_wrap_streams (creator_ref,year,platform,channel_ref,stream_ref,last_day)
SELECT creator_ref,extract(year from day)::int,platform,channel_ref,stream_ref,max(day)
FROM activity WHERE stream_ref IS NOT NULL
GROUP BY 1,2,3,4,5 ORDER BY 1,2,3,4,5
ON CONFLICT (creator_ref,year,platform,channel_ref,stream_ref)
DO UPDATE SET last_day=EXCLUDED.last_day
WHERE growth_wrap_streams.last_day < EXCLUDED.last_day`, ids)
	return err
}

type yearWrap struct {
	Metrics         metricTotals     `json:"metrics"`
	StreamSummary   streamTotals     `json:"streams"`
	DistinctModules int              `json:"distinct_modules"`
	PeakMonth       string           `json:"busiest_month,omitempty"`
	PeakMonthUses   int64            `json:"busiest_month_uses"`
	Measurements    measurements     `json:"measurements"`
	WindowStart     string           `json:"window_start"`
	WindowEnd       string           `json:"window_end_inclusive"`
	Year            int              `json:"year"`
	TimeZone        string           `json:"time_zone"`
	Total           int64            `json:"uses"`
	ActiveDays      int              `json:"active_days"`
	Streak          int              `json:"longest_streak_days"`
	Channels        int              `json:"active_channels"`
	Streams         int              `json:"identified_streams"`
	First           string           `json:"first_active_day,omitempty"`
	Last            string           `json:"last_active_day,omitempty"`
	Peak            string           `json:"busiest_day,omitempty"`
	PeakUses        int64            `json:"busiest_day_uses"`
	Favorite        string           `json:"top_module,omitempty"`
	Monthly         [12]int64        `json:"monthly_uses"`
	Modules         map[string]int64 `json:"modules"`
	Platforms       map[string]int64 `json:"platforms"`
}

// One snapshot and bounded result cardinality even for very busy channels.
const wrapQuery = `
WITH activity AS MATERIALIZED (
    SELECT day, platform, channel_ref, module, uses
    FROM growth_wrap_daily
    WHERE creator_ref=$1 AND day BETWEEN $3 AND $4
)
SELECT 'day', to_char(day, 'YYYY-MM-DD'), sum(uses)::bigint FROM activity GROUP BY day
UNION ALL SELECT 'module', module, sum(uses)::bigint FROM activity GROUP BY module
UNION ALL SELECT 'platform', platform, sum(uses)::bigint FROM activity GROUP BY platform
UNION ALL SELECT 'channels', '', count(DISTINCT (platform,channel_ref)) FROM activity
UNION ALL SELECT 'streams', '', count(*) FROM growth_wrap_streams WHERE creator_ref=$1 AND year=$2 AND last_day BETWEEN $3 AND $4
ORDER BY 1,2`

func readWrap(ctx context.Context, pool *pgxpool.Pool, ref string, year int, start, end time.Time) (yearWrap, error) {
	result := yearWrap{WindowStart: start.Format(time.DateOnly), WindowEnd: end.Format(time.DateOnly), Year: year, TimeZone: "UTC", Modules: map[string]int64{}, Platforms: map[string]int64{}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(context.Background())
	var disabled bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM growth_preferences WHERE creator_ref=$1 AND NOT (wrapped AND product_analytics))", ref).Scan(&disabled); err != nil {
		return result, err
	}
	if disabled {
		return result, errWrapDisabled
	}
	rows, err := tx.Query(ctx, wrapQuery, ref, year, start, end)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	var previous time.Time
	streak := 0
	for rows.Next() {
		var kind, key string
		var n int64
		if err := rows.Scan(&kind, &key, &n); err != nil {
			return result, err
		}
		switch kind {
		case "day":
			day, err := time.Parse(time.DateOnly, key)
			if err != nil {
				return result, err
			}
			if !previous.AddDate(0, 0, 1).Equal(day) {
				streak = 0
			}
			streak++
			result.Streak = max(result.Streak, streak)
			previous = day
			result.ActiveDays++
			result.Total += n
			result.Monthly[day.Month()-1] += n
			if result.First == "" {
				result.First = key
			}
			result.Last = key
			if n > result.PeakUses {
				result.Peak = key
				result.PeakUses = n
			}
		case "module":
			result.Modules[key] = n
			if n > result.Modules[result.Favorite] || (n == result.Modules[result.Favorite] && key < result.Favorite) {
				result.Favorite = key
			}
		case "platform":
			result.Platforms[key] = n
		case "channels":
			result.Channels = int(n)
		case "streams":
			result.Streams = int(n)
		}
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	result.DistinctModules = len(result.Modules)
	for i, uses := range result.Monthly {
		if uses > result.PeakMonthUses {
			result.PeakMonth = time.Date(year, time.Month(i+1), 1, 0, 0, 0, 0, time.UTC).Format("2006-01")
			result.PeakMonthUses = uses
		}
	}
	through := end.AddDate(0, 0, 1).Add(-time.Microsecond)
	result.Metrics, err = readMetrics(ctx, tx, start, through, ref)
	if err != nil {
		return result, err
	}
	result.StreamSummary, err = readStreams(ctx, tx, start, through, ref)
	if err != nil {
		return result, err
	}
	result.Measurements, err = measure(ctx, tx, start, through, ref)
	if err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}

func wrapWindow(now time.Time, year int) (time.Time, time.Time, bool) {
	start := historyStart(now)
	end := now.UTC().Truncate(24 * time.Hour)
	if year < start.Year() || year > end.Year() {
		return start, end, false
	}
	if start.Year() < year {
		start = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if end.Year() > year {
		end = time.Date(year, 12, 31, 0, 0, 0, 0, time.UTC)
	}
	return start, end, true
}

func wrapHandler(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ref := r.Header.Get("X-Creator-Ref")

		q := r.URL.Query()
		year, yearErr := strconv.Atoi(q.Get("year"))
		start, end, ok := wrapWindow(time.Now(), year)
		if !isLowerHex(ref, 64) || len(r.Header.Values("X-Creator-Ref")) != 1 || len(q) != 1 || len(q["year"]) != 1 || len(q.Get("year")) != 4 || yearErr != nil || !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "invalid creator reference or year")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		result, err := readWrap(ctx, pool, ref, year, start, end)
		if err == errWrapDisabled {
			writeError(w, 403, "disabled", "recap disabled")
			return
		}
		if err != nil {
			slog.Error("recap query failed", "reason", safeErr(err))
			writeError(w, http.StatusServiceUnavailable, "unavailable", "summary unavailable")
			return
		}
		writeJSON(w, http.StatusOK, result)
	}
}
