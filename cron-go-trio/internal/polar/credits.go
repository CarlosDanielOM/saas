package polar

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// LegacyUsageMeterID is the pre-credits usage meter still read for exhaustion.
const LegacyUsageMeterID = "01d90c16-87d0-4e31-880a-4045a8da90cd"

func subscriptionMaps(v any) []map[string]any {
	arr, ok := v.(bson.A)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(arr))
	for _, s := range arr {
		out = append(out, toMap(s))
	}
	return out
}

// creditsJSON is JSON.stringify of buildAiCreditsDataFromMeter's object plus
// the plan fence, in the TypeScript property order.
func creditsJSON(c billing.Credits, planVersion string) string {
	o := Object{{"version", c.Version}, {"used", c.Used}}
	if c.HasCreditPack {
		o = append(o, Field{"hasCreditPack", true})
	}
	o = append(o, Field{"limit", c.Limit}, Field{"balance", c.Balance}, Field{"meterId", c.MeterID},
		Field{"updatedAt", c.UpdatedAt}, Field{"available", c.Available}, Field{"status", c.Status})
	if planVersion != "" {
		o = append(o, Field{billing.PlanVersionField, planVersion})
	}
	b, _ := Stringify(o)
	return string(b)
}

func snapshotVersion(s *CreditSnapshot) string {
	return fmt.Sprintf("%013d:%s", s.OccurredAt.UnixMilli(), s.EventKey)
}

// Credits ports applyPolarCreditsDomainEvent.
func (d *Deps) Credits(ctx context.Context, e domain.Event) error {
	if e.Source != Source || e.Type != stateChanged {
		return nil
	}
	rawMeters, ok := e.Payload["meters"].(bson.A)
	if !ok {
		return errors.New("Polar credit snapshot is missing meters")
	}
	owner, err := d.Owner(ctx, e)
	if err != nil {
		return err
	}
	// Keep the subscription context with its meter: an out-of-order delivery may
	// project a newer snapshot with different entitlements.
	var includes *bool
	meters := make(bson.A, 0, len(rawMeters))
	for _, raw := range rawMeters {
		m := toMap(raw)
		credited, _ := bsonNumber(m["credited_units"])
		if m["meter_id"] == billing.MeterID && credited > 0 {
			if includes == nil {
				v := billing.IncludesPlanCredits(subscriptionMaps(e.Payload["activeSubscriptions"]))
				includes = &v
			}
			copied := make(bson.M, len(m)+1)
			for k, v := range m {
				copied[k] = v
			}
			copied["includesPlanCredits"] = *includes
			meters = append(meters, copied)
			continue
		}
		meters = append(meters, raw)
	}
	snapshot := CreditSnapshot{OccurredAt: Millis(e.OccurredAt), EventKey: e.EventKey, Meters: meters}
	updated, err := d.Users.SaveCreditSnapshot(ctx, owner.ID, snapshot)
	if err != nil {
		return err
	}
	if updated == nil {
		return domain.Missing("owner:Polar owner credit snapshot could not be persisted")
	}
	if updated.CreditSnapshot == nil {
		return errors.New("Polar owner credit snapshot could not be persisted")
	}
	current := updated.CreditSnapshot
	var creditsMeter, legacyMeter map[string]any
	for _, raw := range current.Meters {
		m := toMap(raw)
		if creditsMeter == nil && m["meter_id"] == billing.MeterID {
			creditsMeter = m
		}
		if legacyMeter == nil && m["meter_id"] == LegacyUsageMeterID {
			legacyMeter = m
		}
	}
	// A stale delivery can meet a pre-upgrade snapshot with no plan evidence;
	// leave the live read intact instead of reintroducing a shortfall.
	if creditsMeter != nil && updated.PlanTier == billing.Free {
		credited, _ := bsonNumber(creditsMeter["credited_units"])
		if _, known := creditsMeter["includesPlanCredits"]; credited > 0 && !known {
			return nil
		}
	}
	var credits *billing.Credits
	if creditsMeter != nil {
		c := billing.BuildCredits(creditsMeter, updated.PlanTier, current.OccurredAt)
		credits = &c
	}
	exhaustion := ""
	var balance float64
	hasBalance := false
	if credits != nil {
		balance, hasBalance = credits.Balance, true
	} else if legacyMeter != nil {
		balance, hasBalance = bsonNumber(legacyMeter["balance"])
	}
	if hasBalance {
		exhaustion = "0"
		if balance <= 0 {
			exhaustion = "1"
		}
	}
	planVersion := ""
	if updated.PlanEventAt != nil {
		planVersion = billing.PlanCacheVersion(*updated.PlanEventAt, updated.PlanEventKey)
	}
	channels := updated.TwitchAccountIDs()
	if len(channels) == 0 {
		return nil
	}
	value := ""
	if credits != nil {
		value = creditsJSON(*credits, planVersion)
	}
	for _, id := range channels {
		keys := []string{CreditsKey(id), ExhaustKey(id), LegacyExhaustKey(id), PolarVersionKey(id), billing.PlanCacheFenceKey(id)}
		if _, err := d.CreditsCache.Eval(ctx, SyncCreditsScript, keys, snapshotVersion(current), value, exhaustion,
			strconv.Itoa(billing.CacheTTLSeconds), planVersion); err != nil {
			return err
		}
	}
	return nil
}
