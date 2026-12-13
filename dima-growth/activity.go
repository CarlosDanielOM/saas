package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type metricTotals map[string]map[string]int64

type streamTotals struct {
	Identified     int64   `json:"identified"`
	Closed         int64   `json:"closed"`
	Seconds        int64   `json:"seconds"`
	ModulesTotal   int64   `json:"modules_total"`
	ModulesAverage float64 `json:"modules_average"`
	ModulesMax     int64   `json:"modules_max"`
}

// Only module_metric contributes to this map. The original measurements
// stay separate, including TTS quantities reported with a successful use.
func readMetrics(ctx context.Context, tx pgx.Tx, from, to time.Time, creator string) (metricTotals, error) {
	out := metricTotals{}
	query := `SELECT module,metric,sum(value) FROM growth_analytics_metrics
 WHERE occurred_at BETWEEN $1 AND $2`
	args := []any{from, to}
	if creator != "" {
		query += " AND creator_ref=$3"
		args = append(args, creator)
	}
	rows, err := tx.Query(ctx, query+" GROUP BY module,metric", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var module, metric string
		var total int64
		if err := rows.Scan(&module, &metric, &total); err != nil {
			return nil, err
		}
		if out[module] == nil {
			out[module] = map[string]int64{}
		}
		out[module][metric] = total
	}
	return out, rows.Err()
}

// An identified stream may lack an end, or end with no module use. Include
// both in the denominator. The unique end supplies its duration only once.
func readStreams(ctx context.Context, tx pgx.Tx, from, to time.Time, creator string) (streamTotals, error) {
	var out streamTotals
	query := `SELECT count(*),count(seconds),coalesce(sum(seconds),0),
 coalesce(sum(breadth),0)::bigint,coalesce(max(breadth),0)
 FROM (
    SELECT max(stream_seconds) AS seconds,count(DISTINCT module) AS breadth
    FROM growth_analytics_events
    WHERE type IN ('module_used','stream_ended') AND stream_ref IS NOT NULL
      AND occurred_at BETWEEN $1 AND $2`
	args := []any{from, to}
	if creator != "" {
		query += " AND creator_ref=$3"
		args = append(args, creator)
	}
	err := tx.QueryRow(ctx, query+`
    GROUP BY platform,channel_ref,stream_ref
 ) streams`, args...).Scan(&out.Identified, &out.Closed, &out.Seconds, &out.ModulesTotal, &out.ModulesMax)
	out.ModulesAverage = ratio(out.ModulesTotal, out.Identified)
	return out, err
}
