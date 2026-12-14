package main

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// This describes what a field measures, never the underlying value, preference
// state or an audience. The signals projection makes the per-creator decision.
type lineage struct {
	Source string   `json:"source"`
	Inputs []string `json:"depends_on,omitempty"`
	Uses   []string `json:"possible_uses"`
}
type provenanceReport struct {
	Product   string             `json:"product"`
	Origin    string             `json:"origin"`
	Trigger   string             `json:"trigger"`
	Input     string             `json:"input_origin,omitempty"`
	Fields    map[string]lineage `json:"fields"`
	OfferRule string             `json:"offer_rule"`
}

func provenance(ctx context.Context, pool *pgxpool.Pool, id string, product bool, now time.Time) (provenanceReport, error) {
	report := provenanceReport{Product: "domdimabot", Fields: make(map[string]lineage)}
	if product {
		var action string
		err := pool.QueryRow(ctx, `SELECT origin,product_action FROM growth_product_events e
 WHERE event_id=$1 AND occurred_at >= $2 AND NOT EXISTS
 (SELECT FROM growth_preferences p WHERE p.creator_ref=e.creator_ref AND NOT p.product_analytics)`, id, historyStart(now)).Scan(&report.Origin, &action)
		if err != nil {
			return report, err
		}
		report.Trigger = report.Origin
		uses := []string{"product_analytics"}
		if dashboardActions[action] && report.Origin == "cdom_product" {
			uses = append(uses, "personalization", "same_product_offers", "cross_product_offers")
		} else if action == purchase && report.Origin == "cdom_business" {
			uses = append(uses, "same_product_offers")
		}
		report.Fields["product_action"] = lineage{Source: report.Origin, Uses: uses}
		report.OfferRule = "requires_post_grant_signal"
		return report, nil
	}
	// Select field names only. Never return hashes, raw values or creator IDs.
	var fields []string
	var module, measuredBy string
	err := pool.QueryRow(ctx, `SELECT coalesce(platform,'unknown'),coalesce(module,''),coalesce(input_origin,'unknown'),
 coalesce(measured_by,'unknown'),ARRAY(SELECT jsonb_object_keys(jsonb_strip_nulls(to_jsonb(e))))
 FROM growth_analytics_events e WHERE event_id=$1 AND occurred_at >= $2
 UNION ALL
 SELECT 'cdom_product','','','',ARRAY(SELECT jsonb_object_keys(jsonb_strip_nulls(to_jsonb(e))))
 FROM growth_analytics_enrollment e WHERE event_id=$1 AND occurred_at >= $2
 UNION ALL
 SELECT platform,module,'','',ARRAY['platform','scope','module','metric','value']
 FROM growth_analytics_metrics WHERE event_id=$1 AND occurred_at >= $2
 UNION ALL
 SELECT platform,'','','',array_remove(ARRAY['platform','bot_state',CASE WHEN plan_at_use IS NOT NULL THEN 'plan_at_use' END],NULL)
 FROM growth_analytics_observations WHERE event_id=$1 AND occurred_at >= $2`, id, historyStart(now)).Scan(&report.Trigger, &module, &report.Input, &measuredBy, &fields)
	if err != nil {
		return report, err
	}
	report.OfferRule = "runtime_excluded"
	if report.Trigger == "cdom_product" {
		report.Origin = report.Trigger
		for _, key := range fields {
			switch key {
			case "type", "platform", "account_role", "module":
				report.Fields[key] = lineage{Source: report.Origin, Uses: []string{"product_analytics"}}
			}
		}
		return report, nil
	}
	report.Origin = "unknown"
	if report.Trigger != "unknown" {
		report.Origin = "mixed"
	}
	if module != "tts" {
		report.Input = ""
	}
	for _, key := range fields {
		field := lineage{Source: "cdom_product", Inputs: []string{"trigger"}, Uses: []string{"product_analytics", "wrapped"}}
		switch key {
		case "metric":
			field.Inputs = []string{"module"}
		case "value":
			// The metric contract carries no pricing or measurement origin.
			field.Source = "unknown"
			field.Inputs = []string{"trigger", "module", "metric"}
		case "bot_state":
			field.Uses = []string{"product_analytics"}
			field.Inputs = []string{"trigger", "broadcaster_settings"}
		case "plan_at_use":
			field.Source = "cdom_business"
			field.Inputs = []string{"account_plan"}
			field.Uses = []string{"product_analytics"}
		case "activity_count":
			key = "count"
		case "moderation_action":
			key = "action"
		case "moderation_reason":
			key = "reason"
		case "voice_tier", "command_kind", "module", "initiator", "overlay_seconds", "scope":
		case "platform", "stream_seconds":
			field.Source = report.Trigger
		case "tts_characters":
			field.Source = measuredBy
			field.Inputs = append(field.Inputs, "input_origin")
			field.Uses = append(field.Uses, "usage_reporting")
		case "credits_spent":
			field.Source = "cdom_business"
			field.Inputs = append(field.Inputs, "input_origin", "billed_units", "credit_price")
			field.Uses = append(field.Uses, "usage_reporting")
		case "source", "campaign":
			field = lineage{Source: "unknown", Uses: []string{"product_analytics"}}
		default:
			continue
		}
		report.Fields[key] = field
	}
	return report, nil
}
