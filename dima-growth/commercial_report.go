package main

import (
	"context"
	_ "embed"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

type commercialReport struct {
	Window        commercialWindow    `json:"window"`
	FirstEventAt  *time.Time          `json:"first_event_at"`
	Events        int64               `json:"events"`
	Subscriptions subscriptionTotals  `json:"subscriptions"`
	Revenue       commercialRevenue   `json:"revenue"`
	Credits       commercialCredits   `json:"credits"`
	Costs         commercialCosts     `json:"costs"`
	Features      []commercialFeature `json:"features"`
	Segments      commercialSegments  `json:"segments"`
	Daily         []commercialDay     `json:"daily"`
}

type commercialWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Days int       `json:"days"`
}

type subscriptionTotals struct {
	Payments         int64    `json:"payments"`
	FirstPayments    int64    `json:"first_payments"`
	Renewals         int64    `json:"renewals"`
	Upgrades         int64    `json:"upgrades"`
	Downgrades       int64    `json:"downgrades"`
	TrialStarts      int64    `json:"trial_starts"`
	TrialConversions int64    `json:"trial_conversions"`
	Cancellations    int64    `json:"cancellations"`
	ActivePaid       int64    `json:"active_paid"`
	Premium          int64    `json:"premium"`
	Pro              int64    `json:"pro"`
	MRRUSD           *float64 `json:"mrr_usd"`
	Churned          int64    `json:"churned"`
	StartingPaid     int64    `json:"starting_paid"`
	ChurnRate        *float64 `json:"churn_rate"`
	Signups          int64    `json:"signups"`
	ConvertedSignups int64    `json:"converted_signups"`
	ConversionRate   *float64 `json:"conversion_rate"`
	AvgDaysToPay     *float64 `json:"avg_days_to_pay"`
}

type commercialRevenue struct {
	TotalUSD        float64  `json:"total_usd"`
	SubscriptionUSD float64  `json:"subscription_usd"`
	PackUSD         float64  `json:"pack_usd"`
	PayingCreators  int64    `json:"paying_creators"`
	UnknownAmounts  int64    `json:"unknown_amounts"`
	ObservedLTVUSD  *float64 `json:"observed_ltv_usd"`
	LifetimePayers  int64    `json:"lifetime_payers"`
}

type commercialCredits struct {
	Granted                 int64            `json:"granted"`
	Consumed                int64            `json:"consumed"`
	Debited                 int64            `json:"debited"`
	Purchased               int64            `json:"purchased"`
	PackOrders              int64            `json:"pack_orders"`
	PackBuyers              int64            `json:"pack_buyers"`
	RepeatBuyers            int64            `json:"repeat_buyers"`
	AvgDaysBetweenPurchases *float64         `json:"avg_days_between_purchases"`
	EligibleCreators        int64            `json:"eligible_creators"`
	ConvertedCreators       int64            `json:"converted_creators"`
	PackConversionRate      *float64         `json:"pack_conversion_rate"`
	ByPlan                  []commercialPlan `json:"by_plan"`
}

type commercialPlan struct {
	Plan       string  `json:"plan"`
	Creators   int64   `json:"creators"`
	Consumed   int64   `json:"consumed"`
	AvgCredits float64 `json:"avg_credits"`
}

type commercialCosts struct {
	KnownUSD        float64  `json:"known_usd"`
	Missing         int64    `json:"missing"`
	Measured        int64    `json:"measured"`
	ContributionUSD *float64 `json:"contribution_usd"`
	Margin          *float64 `json:"margin"`
}

type commercialFeature struct {
	Feature          string   `json:"feature"`
	Creators         int64    `json:"creators"`
	Uses             int64    `json:"uses"`
	Credits          int64    `json:"credits"`
	CreditValueUSD   float64  `json:"credit_value_usd"`
	CostUSD          *float64 `json:"cost_usd"`
	MissingCosts     int64    `json:"missing_costs"`
	ContributionUSD  *float64 `json:"contribution_usd"`
	Margin           *float64 `json:"margin"`
	PreviousCreators int64    `json:"previous_creators"`
	RetainedCreators int64    `json:"retained_creators"`
	RetentionRate    *float64 `json:"retention_rate"`
	PaidCreators     int64    `json:"paid_creators"`
}

type commercialSegments struct {
	NewExploring   int64 `json:"new_exploring"`
	ActiveFree     int64 `json:"active_free"`
	EngagedFree    int64 `json:"engaged_free"`
	Paying         int64 `json:"paying"`
	FrequentBuyers int64 `json:"frequent_buyers"`
	AtRisk         int64 `json:"at_risk"`
	Returning      int64 `json:"returning"`
}

type commercialDay struct {
	Date            string  `json:"date"`
	SubscriptionUSD float64 `json:"subscription_usd"`
	PackUSD         float64 `json:"pack_usd"`
	CostUSD         float64 `json:"cost_usd"`
	Credits         int64   `json:"credits"`
	Payments        int64   `json:"payments"`
}

//go:embed commercial_orders.sql
var commercialOrdersSQL string

//go:embed commercial_activity.sql
var commercialActivitySQL string

// Keep all sums in integer units until the final conversion. PostgreSQL's
// sum(bigint) is numeric, so accumulated nanodollars cannot overflow int64.
// Empty grouping set gives a total even if the date range has no events.
const commercialDaysSQL = `
SELECT coalesce(to_char(occurred_at AT TIME ZONE 'UTC','YYYY-MM-DD'),'') AS day,
       count(*),count(*) FILTER (WHERE type='subscription_paid'),count(*) FILTER (WHERE type='pack_paid'),
       count(*) FILTER (WHERE type IN ('subscription_paid','pack_paid') AND amount_cents IS NULL),
       coalesce(sum(amount_cents) FILTER (WHERE type='subscription_paid'),0),
       coalesce(sum(amount_cents) FILTER (WHERE type='pack_paid'),0),
       coalesce(sum(credits) FILTER (WHERE type='grant'),0),
       coalesce(sum(credits) FILTER (WHERE kind='pack'),0),
       coalesce(sum(credits) FILTER (WHERE type='debit'),0),
       coalesce(sum(credits) FILTER (WHERE type='usage'),0),
       (coalesce(sum(cost_nanos),0)/1000000000)::float8,
       count(cost_nanos),count(*) FILTER (WHERE type='usage' AND cost_nanos IS NULL)
FROM growth_analytics_commercial WHERE occurred_at BETWEEN $1 AND $2
GROUP BY GROUPING SETS ((to_char(occurred_at AT TIME ZONE 'UTC','YYYY-MM-DD')),())`

func (out *commercialReport) readDays(ctx context.Context, tx pgx.Tx) error {
	from, to := out.Window.From, out.Window.To
	if err := tx.QueryRow(ctx, `SELECT (SELECT occurred_at FROM growth_analytics_commercial
	    WHERE occurred_at BETWEEN $1 AND $2 ORDER BY occurred_at LIMIT 1)`, historyStart(to), to).Scan(&out.FirstEventAt); err != nil {
		return err
	}
	if out.FirstEventAt != nil {
		t := out.FirstEventAt.UTC()
		out.FirstEventAt = &t
	}
	rows, err := tx.Query(ctx, commercialDaysSQL, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	dates := make(map[string]commercialDay, out.Window.Days+1)
	for rows.Next() {
		var d commercialDay
		var n, subs, packs, unknown, subCents, packCents, granted, purchased, debited, measured, missing int64
		if err := rows.Scan(&d.Date, &n, &subs, &packs, &unknown, &subCents, &packCents,
			&granted, &purchased, &debited, &d.Credits, &d.CostUSD, &measured, &missing); err != nil {
			return err
		}
		d.SubscriptionUSD, d.PackUSD = float64(subCents)/100, float64(packCents)/100
		d.Payments = subs + packs
		if d.Date != "" {
			dates[d.Date] = d
			continue
		}
		out.Events = n
		out.Subscriptions.Payments = subs
		r, c := &out.Revenue, &out.Credits
		r.SubscriptionUSD, r.PackUSD, r.TotalUSD = d.SubscriptionUSD, d.PackUSD, float64(subCents+packCents)/100
		r.UnknownAmounts = unknown
		c.Granted, c.Consumed, c.Debited, c.Purchased, c.PackOrders = granted, d.Credits, debited, purchased, packs
		out.Costs = commercialCosts{KnownUSD: d.CostUSD, Measured: measured, Missing: missing}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Include both partial UTC dates at the edges of the rolling window.
	for day := from.Truncate(24 * time.Hour); !day.After(to); day = day.AddDate(0, 0, 1) {
		name := day.Format(time.DateOnly)
		d := dates[name]
		d.Date = name
		out.Daily = append(out.Daily, d)
	}
	return nil
}

// These aggregates are bounded by the plan and commercial feature enums.
// An individual can use multiple plans. Credit quantities belong only to
// the plan at the time of each observation.
const commercialUsageSQL = `
SELECT coalesce(plan,''),coalesce(feature,''),count(DISTINCT creator_ref COLLATE "C"),
       sum(credits), (sum(cost_nanos)/1000000000)::float8, count(*)-count(cost_nanos)
FROM growth_analytics_commercial
WHERE type='usage' AND occurred_at BETWEEN $1 AND $2
GROUP BY GROUPING SETS ((plan),(feature)) ORDER BY 1,2`

func (out *commercialReport) readUsage(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, commercialUsageSQL, out.Window.From, out.Window.To)
	if err != nil {
		return err
	}
	defer rows.Close()
	out.Credits.ByPlan = []commercialPlan{}
	for rows.Next() {
		var plan, feature string
		var creators, credits, missing int64
		var cost *float64
		if err := rows.Scan(&plan, &feature, &creators, &credits, &cost, &missing); err != nil {
			return err
		}
		if plan != "" {
			out.Credits.ByPlan = append(out.Credits.ByPlan, commercialPlan{
				Plan: plan, Creators: creators, Consumed: credits, AvgCredits: float64(credits) / float64(creators),
			})
			continue
		}
		i := 0
		for i < len(out.Features) && out.Features[i].Feature != feature {
			i++
		}
		if i == len(out.Features) {
			out.Features = append(out.Features, commercialFeature{Feature: feature})
		}
		f := &out.Features[i]
		f.Credits, f.CreditValueUSD, f.CostUSD, f.MissingCosts = credits, float64(credits)/100000, cost, missing
	}
	sort.Slice(out.Features, func(i, j int) bool { return out.Features[i].Feature < out.Features[j].Feature })
	return rows.Err()
}

func commercialRate(n, d int64) *float64 {
	if d == 0 {
		return nil
	}
	value := float64(n) / float64(d)
	return &value
}

func contribution(value, cost float64) (*float64, *float64) {
	// Round only the difference to the measurement precision. A loss is
	// negative. Margin has no meaning without a positive denominator.
	delta := math.Round((value-cost)*1e9) / 1e9
	if value == 0 {
		return &delta, nil
	}
	margin := delta / value
	return &delta, &margin
}

func (out *commercialReport) finish() {
	s, c, k := &out.Subscriptions, &out.Credits, &out.Costs
	s.ActivePaid = s.Premium + s.Pro
	s.Renewals = s.Payments - s.FirstPayments
	s.ChurnRate = commercialRate(s.Churned, s.StartingPaid)
	s.ConversionRate = commercialRate(s.ConvertedSignups, s.Signups)
	out.Segments.Paying = s.ActivePaid
	out.Segments.FrequentBuyers = c.RepeatBuyers
	c.PackConversionRate = commercialRate(c.ConvertedCreators, c.EligibleCreators)
	if k.Measured > 0 && k.Missing == 0 && out.Revenue.UnknownAmounts == 0 {
		k.ContributionUSD, k.Margin = contribution(out.Revenue.TotalUSD, k.KnownUSD)
	}
	for i := range out.Features {
		f := &out.Features[i]
		f.RetentionRate = commercialRate(f.RetainedCreators, f.PreviousCreators)
		if f.CostUSD != nil && f.MissingCosts == 0 {
			f.ContributionUSD, f.Margin = contribution(f.CreditValueUSD, *f.CostUSD)
		}
	}
}

func (s *pgStore) commercial(ctx context.Context, days int, now time.Time) (*commercialReport, error) {
	pool := s.pool.Load()
	if pool == nil {
		return nil, errNotReady
	}
	to := now.UTC().Truncate(time.Microsecond)
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	history := historyStart(to)
	out := &commercialReport{Window: commercialWindow{From: from, To: to, Days: days}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.Background())
	if err := out.readDays(ctx, tx); err != nil {
		return nil, err
	}
	r, c, sub, seg := &out.Revenue, &out.Credits, &out.Subscriptions, &out.Segments
	if err := tx.QueryRow(ctx, commercialOrdersSQL, from, to, history).Scan(
		&r.LifetimePayers, &r.PayingCreators, &r.ObservedLTVUSD, &c.PackBuyers, &c.RepeatBuyers, &c.AvgDaysBetweenPurchases,
		&sub.Signups, &sub.ConvertedSignups, &sub.AvgDaysToPay, &c.EligibleCreators, &c.ConvertedCreators); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, commercialActivitySQL, from, to, history, from.Add(-to.Sub(from))).Scan(
		&sub.FirstPayments, &sub.TrialStarts, &sub.TrialConversions, &sub.Upgrades, &sub.Downgrades, &sub.Cancellations,
		&sub.StartingPaid, &sub.Churned, &sub.Premium, &sub.Pro, &sub.MRRUSD,
		&seg.NewExploring, &seg.ActiveFree, &seg.EngagedFree, &seg.AtRisk, &seg.Returning, &out.Features); err != nil {
		return nil, err
	}
	if err := out.readUsage(ctx, tx); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	out.finish()
	return out, nil
}
