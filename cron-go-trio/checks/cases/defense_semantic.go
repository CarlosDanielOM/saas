package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("semantic-moderation", defenseCheckSemanticModeration) }

const (
	defenseSpamRuleID = "builtin-spam-protection"
	defenseLunaModel  = "openai/gpt-6-luna-decisions"
	defenseLiteModel  = "respan/span-01-lite"
	defenseMuseModel  = "meta/muse-spark-1.3-contributor"
	defenseVarVersion = "spelling-variants-v1"
	defensePricingVer = "span-lite-jev-equivalent-v1"
)

func defenseCreditsSnapshot(used, balance int, status string) string {
	return defenseMustJSON(map[string]any{
		"version":   3,
		"used":      used,
		"limit":     1000,
		"balance":   balance,
		"meterId":   "5103e79b-fd74-4ba8-a287-f95574f9addf",
		"updatedAt": time.Now().UTC().Format(time.RFC3339Nano),
		"available": true,
		"status":    status,
	})
}

func defenseCustomSemanticRule(ruleID string) bson.M {
	return bson.M{
		"id": ruleID, "type": "blacklist", "enabled": true,
		"terms": bson.A{"badword"}, "patterns": bson.A{},
		"semantic": bson.M{
			"enabled": true, "thresholdPercent": 85,
			"policy": "Prohibit hostile profanity. Allow praise.", "examples": bson.A{}, "onUncertain": "allow_and_log",
		},
	}
}

func defenseSpamRuleDoc(broadcasterLogin string, invitation bool) bson.M {
	return bson.M{
		"id": defenseSpamRuleID, "type": "blacklist", "enabled": true,
		"reason": "Selected unwanted chat behavior",
		"semantic": bson.M{
			"enabled":               true,
			"categories":            bson.A{"spam", "ads", "self_promotion"},
			"thresholdPercent":      85,
			"broadcasterInvitation": invitation,
			"broadcasterLogin":      broadcasterLogin,
			"policy":                "Block unsolicited spam, ads, and uninvited self-promotion.",
			"examples":              bson.A{},
			"onUncertain":           "allow_and_log",
		},
	}
}

func defenseCheckSemanticModeration(ctx context.Context, s *lab.Suite) error {
	d := defenseCase{ctx, s}
	now := time.Now().UTC().Truncate(time.Millisecond)

	const (
		chFree  = "sm-free-501"
		chPaid  = "sm-paid-502"
		chExh   = "sm-exh-503"
		chStale = "sm-stale-504"
	)

	// 1. Offline paths via real binary --once (zero external HTTP calls):
	// expired decision timeout, expired variation job timeout, policy_changed, plan_required,
	// quota_exhausted, pending Polar billing (included zero-credit vs paid executed vs paid waiting).
	if _, err := s.DB.Collection("users").InsertMany(ctx, []bson.M{
		{"accounts": bson.A{bson.M{"type": "twitch", "id": chFree, "name": "free_owner"}}, "plan_tier": "free", "polar_sh_customer_id": "cust-" + chFree},
		{"accounts": bson.A{bson.M{"type": "twitch", "id": chPaid, "name": "paid_owner"}}, "plan_tier": "premium", "polar_sh_customer_id": "cust-" + chPaid},
		{"accounts": bson.A{bson.M{"type": "twitch", "id": chExh, "name": "exh_owner"}}, "plan_tier": "pro", "polar_sh_customer_id": "cust-" + chExh},
		{"accounts": bson.A{bson.M{"type": "twitch", "id": chStale, "name": "stale_owner"}}, "plan_tier": "premium", "polar_sh_customer_id": "cust-" + chStale},
	}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("channel_moderation_settings").InsertMany(ctx, []bson.M{
		{"channelID": chFree, "channel": "free_owner", "enabled": true, "spamProtection": bson.M{"enabled": true, "reviewAllMessages": false}, "rules": bson.A{defenseCustomSemanticRule("r-free")}, "settingsVersion": 1},
		{"channelID": chPaid, "channel": "paid_owner", "enabled": true, "spamProtection": bson.M{"enabled": true, "reviewAllMessages": true}, "rules": bson.A{defenseCustomSemanticRule("r-paid")}, "settingsVersion": 1},
		{"channelID": chExh, "channel": "exh_owner", "enabled": true, "spamProtection": bson.M{"enabled": true, "reviewAllMessages": true}, "rules": bson.A{defenseCustomSemanticRule("r-exh")}, "settingsVersion": 1},
		{"channelID": chStale, "channel": "stale_owner", "enabled": true, "spamProtection": bson.M{"enabled": false, "reviewAllMessages": false}, "rules": bson.A{defenseCustomSemanticRule("r-stale")}, "settingsVersion": 2},
	}); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chFree+":ai:credits", defenseCreditsSnapshot(0, 1000, "available"), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chPaid+":ai:credits", defenseCreditsSnapshot(0, 1000, "available"), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chExh+":ai:credits", defenseCreditsSnapshot(1000, 0, "exhausted"), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chExh+":ai:exhaust", "true", time.Hour).Err(); err != nil {
		return err
	}

	expDecID := defenseModerationDecisionID(chPaid, "m-exp", "r-paid")
	staleDecID := defenseModerationDecisionID(chStale, "m-stale", "r-stale")
	planDecID := defenseModerationDecisionID(chFree, "m-plan", "r-free")
	quotaDecID := defenseModerationDecisionID(chExh, "m-quota", "r-exh")
	incBillID := defenseModerationDecisionID(chFree, "m-inc-bill", defenseSpamRuleID)
	paidWaitID := defenseModerationDecisionID(chPaid, "m-paid-wait", defenseSpamRuleID)
	paidExecID := defenseModerationDecisionID(chPaid, "m-paid-exec", defenseSpamRuleID)

	if _, err := s.DB.Collection("moderation_decisions").InsertMany(ctx, []bson.M{
		{
			"_id": expDecID, "channelID": chPaid, "userID": "v1", "username": "viewer1", "messageID": "m-exp",
			"messageText": "badword", "ruleID": "r-paid", "rule": defenseCustomSemanticRule("r-paid"),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "rule",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(-5 * time.Second),
			"createdAt": now.Add(-10 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": staleDecID, "channelID": chStale, "userID": "v2", "username": "viewer2", "messageID": "m-stale",
			"messageText": "badword", "ruleID": "r-stale", "rule": defenseCustomSemanticRule("r-stale"),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "rule",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(30 * time.Second),
			"createdAt": now.Add(-3 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": planDecID, "channelID": chFree, "userID": "v3", "username": "viewer3", "messageID": "m-plan",
			"messageText": "badword", "ruleID": "r-free", "rule": defenseCustomSemanticRule("r-free"),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "rule",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(30 * time.Second),
			"createdAt": now.Add(-2 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": quotaDecID, "channelID": chExh, "userID": "v4", "username": "viewer4", "messageID": "m-quota",
			"messageText": "badword", "ruleID": "r-exh", "rule": defenseCustomSemanticRule("r-exh"),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "rule",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(30 * time.Second),
			"createdAt": now.Add(-1 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		// Completed included review (credits=0, consequence=none) -> must report cost to Polar with 0 credits and ZERO debit.
		{
			"_id": incBillID, "channelID": chFree, "userID": "1001", "userLogin": "chatter_free", "username": "ChatterFree",
			"messageID": "m-inc-bill", "messageText": "buy viewers", "ruleID": defenseSpamRuleID, "rule": defenseSpamRuleDoc("", false),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "first_message",
			"state": "completed", "verdict": "violation", "status": "completed", "model": defenseLunaModel, "provider": "openrouter",
			"inputTokens": 400, "cost": 0.000155,
			"charge":      bson.M{"status": "pending", "credits": 0, "billableCostUSD": 0.0, "externalID": "moderation:" + incBillID, "customerID": "cust-" + chFree},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(30 * time.Second),
			"createdAt": now.Add(-6 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		// Completed paid review still awaiting consequence -> must NOT be billed yet.
		{
			"_id": paidWaitID, "channelID": chPaid, "userID": "1002", "userLogin": "chatter_wait", "username": "ChatterWait",
			"messageID": "m-paid-wait", "messageText": "hi", "ruleID": defenseSpamRuleID, "rule": defenseSpamRuleDoc("", false),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "spam_continuous",
			"state": "completed", "verdict": "allow", "status": "completed", "model": defenseLunaModel, "provider": "openrouter",
			"inputTokens": 1000, "cost": 0.00002,
			"charge":      bson.M{"status": "pending", "credits": 5, "billableCostUSD": 0.000042, "externalID": "moderation:" + paidWaitID, "customerID": "cust-" + chPaid},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(30 * time.Second),
			"createdAt": now.Add(-5 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		// Completed paid review with executed consequence -> must bill 5 credits, queue Polar event & debit local balance.
		{
			"_id": paidExecID, "channelID": chPaid, "userID": "1003", "userLogin": "chatter_exec", "username": "ChatterExec",
			"messageID": "m-paid-exec", "messageText": "spam", "ruleID": defenseSpamRuleID, "rule": defenseSpamRuleDoc("", false),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "spam_continuous",
			"state": "completed", "verdict": "violation", "status": "completed", "model": defenseLunaModel, "provider": "openrouter",
			"inputTokens": 1000, "cost": 0.00002,
			"charge":      bson.M{"status": "pending", "credits": 5, "billableCostUSD": 0.000042, "externalID": "moderation:" + paidExecID, "customerID": "cust-" + chPaid},
			"consequence": bson.M{"status": "executed"}, "deadline": now.Add(30 * time.Second),
			"createdAt": now.Add(-4 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
	}); err != nil {
		return err
	}
	// Seed expired variation job + free-plan variation job (requires no HTTP).
	if _, err := s.DB.Collection("moderation_variation_jobs").InsertMany(ctx, []bson.M{
		{
			"_id": "var-exp-1", "channelID": chPaid, "terms": bson.A{"badword"}, "state": "pending", "entries": bson.A{},
			"error": "", "attempts": 1, "createdAt": now.Add(-10 * time.Minute), "deadline": now.Add(-5 * time.Second),
			"expiresAt": now.Add(180 * defenseDay), "model": defenseMuseModel, "version": defenseVarVersion, "providerUsage": bson.A{},
		},
		{
			"_id": "var-free-1", "channelID": chFree, "terms": bson.A{"badword"}, "state": "pending", "entries": bson.A{},
			"error": "", "attempts": 1, "createdAt": now.Add(-5 * time.Second), "deadline": now.Add(60 * time.Second),
			"expiresAt": now.Add(180 * defenseDay), "model": defenseMuseModel, "version": defenseVarVersion, "providerUsage": bson.A{},
		},
	}); err != nil {
		return err
	}

	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once offline paths: %w", err)
	}
	// Replay --once: must be idempotent (no duplicate Polar events, no double credit debit).
	if err := s.Once(ctx); err != nil {
		return fmt.Errorf("once replay: %w", err)
	}

	if err := errors.Join(
		d.count("moderation_decisions", bson.M{"_id": expDecID, "state": "completed", "verdict": "uncertain", "status": "timeout", "consequence.status": "allowed_fallback"}, 1),
		d.count("moderation_decisions", bson.M{"_id": staleDecID, "state": "completed", "verdict": "uncertain", "status": "policy_changed", "charge.status": "none", "charge.credits": 0}, 1),
		d.count("moderation_decisions", bson.M{"_id": planDecID, "state": "completed", "verdict": "uncertain", "status": "plan_required", "charge.status": "none", "charge.credits": 0}, 1),
		d.count("moderation_decisions", bson.M{"_id": quotaDecID, "state": "completed", "verdict": "uncertain", "status": "quota_exhausted", "charge.status": "none", "charge.credits": 0}, 1),
		d.count("moderation_decisions", bson.M{"_id": incBillID, "charge.status": "recorded", "charge.credits": 0}, 1),
		d.count("moderation_decisions", bson.M{"_id": paidWaitID, "charge.status": "pending", "charge.credits": 5}, 1),
		d.count("moderation_decisions", bson.M{"_id": paidExecID, "charge.status": "recorded", "charge.credits": 5}, 1),
		d.count("moderation_variation_jobs", bson.M{"_id": "var-exp-1", "state": "failed", "error": "generation_timeout"}, 1),
		d.count("moderation_variation_jobs", bson.M{"_id": "var-free-1", "state": "failed", "error": "plan_required"}, 1),
		// Included review must NOT create local usage debit marker.
		d.absentKeys("twitch:"+chFree+":ai:usage-local:"+defenseSHA256Hex([]byte("moderation:"+incBillID))),
		// Paid review must create local usage debit marker with ~31d TTL.
		d.keyTTLBetween("twitch:"+chPaid+":ai:usage-local:"+defenseSHA256Hex([]byte("moderation:"+paidExecID)), 30*defenseDay, 32*defenseDay),
		// Indexes on owned moderation collections.
		d.index("moderation_decisions", "expiresAt", false, true),
		d.index("moderation_decisions", "state deadline createdAt", false, false),
		d.index("moderation_decisions", "charge.status createdAt", false, false),
		d.index("moderation_variation_caches", "expiresAt", false, true),
		d.index("moderation_variation_jobs", "expiresAt", false, true),
		d.index("moderation_variation_jobs", "state createdAt", false, false),
	); err != nil {
		return fmt.Errorf("offline paths assertions: %w", err)
	}

	// Verify included review left chFree credit balance completely untouched, while paid review debited chPaid by 5.
	var freeCreds, paidCreds struct {
		Used    int `json:"used"`
		Balance int `json:"balance"`
	}
	rawFreeCreds, err := s.Redis.Get(ctx, "twitch:"+chFree+":ai:credits").Result()
	if err != nil || json.Unmarshal([]byte(rawFreeCreds), &freeCreds) != nil || freeCreds.Used != 0 || freeCreds.Balance != 1000 {
		return fmt.Errorf("included review must not debit credits: got %q err=%v", rawFreeCreds, err)
	}
	rawPaidCreds, err := s.Redis.Get(ctx, "twitch:"+chPaid+":ai:credits").Result()
	if err != nil || json.Unmarshal([]byte(rawPaidCreds), &paidCreds) != nil || paidCreds.Used != 5 || paidCreds.Balance != 995 {
		return fmt.Errorf("paid review must debit 5 credits once: got %q err=%v", rawPaidCreds, err)
	}

	// Verify exact Polar Usage Events units (cost=USD, _cost.amount=cents, credits=0 for included / 5 for paid).
	freePolar, err := d.listJSON("twitch:" + chFree + ":ai:polarshevent")
	if err != nil || len(freePolar) != 1 {
		return fmt.Errorf("expected 1 queued Polar event for %s, got %d err=%v", chFree, len(freePolar), err)
	}
	if err := defenseVerifyPolarEvent(freePolar[0], "cust-"+chFree, "moderation:"+incBillID, 0, 0.000155, 0.0155, "openai"); err != nil {
		return fmt.Errorf("included Polar event: %w", err)
	}
	paidPolar, err := d.listJSON("twitch:" + chPaid + ":ai:polarshevent")
	if err != nil || len(paidPolar) != 1 {
		return fmt.Errorf("expected 1 queued Polar event for %s, got %d err=%v", chPaid, len(paidPolar), err)
	}
	if err := defenseVerifyPolarEvent(paidPolar[0], "cust-"+chPaid, "moderation:"+paidExecID, 5, 0.000042, 0.0042, "openai"); err != nil {
		return fmt.Errorf("paid Polar event: %w", err)
	}
	receipts, err := d.listJSON(defenseReceiptQ)
	if err != nil || len(receipts) != 2 {
		return fmt.Errorf("expected 2 queued AI usage receipts, got %d err=%v", len(receipts), err)
	}

	// 2. Injected fake OpenRouter: Luna included review (BYOK upstream cost, multibyte UTF-8, broadcaster login),
	// overall-score contradiction guard + invitation, paid continuous Luna, exhausted Lite fallback,
	// Muse variation generation (multibyte NFC "café", cached reuse, zero credit debit),
	// fail-open errors (429/500/invalid) and 2-rune multibyte variation rejection ("ño").
	if err := s.Reset(ctx); err != nil {
		return err
	}
	now = time.Now().UTC().Truncate(time.Millisecond)
	if _, err := s.DB.Collection("users").InsertMany(ctx, []bson.M{
		{"accounts": bson.A{bson.M{"type": "twitch", "id": chFree, "name": "stored_free"}}, "plan_tier": "free", "polar_sh_customer_id": "cust-" + chFree},
		{"accounts": bson.A{bson.M{"type": "twitch", "id": chPaid, "name": "paid_streamer"}}, "plan_tier": "premium", "polar_sh_customer_id": "cust-" + chPaid},
		{"accounts": bson.A{bson.M{"type": "twitch", "id": chExh, "name": "exh_streamer"}}, "plan_tier": "pro", "polar_sh_customer_id": "cust-" + chExh},
	}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("channel_moderation_settings").InsertMany(ctx, []bson.M{
		{"channelID": chPaid, "channel": "paid_streamer", "enabled": false, "spamProtection": bson.M{"enabled": true, "reviewAllMessages": true}, "rules": bson.A{}, "settingsVersion": 1},
		{"channelID": chExh, "channel": "exh_streamer", "enabled": false, "spamProtection": bson.M{"enabled": true, "reviewAllMessages": true}, "rules": bson.A{}, "settingsVersion": 1},
	}); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chFree+":ai:credits", defenseCreditsSnapshot(0, 1000, "available"), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chPaid+":ai:credits", defenseCreditsSnapshot(0, 1000, "available"), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chExh+":ai:credits", defenseCreditsSnapshot(1000, 0, "exhausted"), time.Hour).Err(); err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, "twitch:"+chExh+":ai:exhaust", "true", time.Hour).Err(); err != nil {
		return err
	}

	// Pre-cache "rinn" variation so Muse is called ONLY for missing multibyte term "café".
	if _, err := s.DB.Collection("moderation_variation_caches").InsertOne(ctx, bson.M{
		"_id": defenseVariationKey(chPaid, "rinn"), "channelID": chPaid, "model": defenseMuseModel,
		"expiresAt": now.Add(180 * defenseDay),
		"entry": bson.M{
			"term": "rinn", "spellings": bson.A{"rinn", "rin", "rrriinn"}, "version": defenseVarVersion,
			"pattern": bson.M{"id": "auto-cached", "source": "(?:r+i+n+|r+i+n+)", "boundary": "whole_word", "ignoreCase": true},
		},
	}); err != nil {
		return err
	}

	const utf8SpamMsg = "ᐯ𝕀𝐸ᗯ𝙴ᖇ𝚂 𝓞ᑎ 𝖳ᕼᴇ 𝚂𝓽𝕣𝓮𝖺𝐦_𝓟ʀ𝗈𝓶𝑜𝐭𝕚𝚘𝓷_𝖻𝑜ｔ"
	decIncID := defenseModerationDecisionID(chFree, "m-or-inc", defenseSpamRuleID)
	decContraID := defenseModerationDecisionID(chFree, "m-or-contra", defenseSpamRuleID)
	protectedRule := defenseSpamRuleDoc("paid_streamer", false)
	protectedRule["semantic"].(bson.M)["categories"] = bson.A{"spam", "ads", "self_promotion", "sexual_solicitation"}
	decPaidID := defenseModerationDecisionID(chPaid, "m-or-paid", defenseSpamRuleID)
	decLiteID := defenseModerationDecisionID(chExh, "m-or-lite", defenseSpamRuleID)

	if _, err := s.DB.Collection("moderation_decisions").InsertMany(ctx, []bson.M{
		{
			"_id": decIncID, "channelID": chFree, "userID": "2001", "userLogin": "spammer1", "username": "Spammer1",
			"messageID": "m-or-inc", "messageText": utf8SpamMsg, "ruleID": defenseSpamRuleID,
			"rule": defenseSpamRuleDoc("New_Name", false), "settingsVersion": 0, "matches": bson.A{}, "context": bson.A{},
			"mode": "semantic", "reviewSource": "first_message", "messageOrdinal": 1,
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(25 * time.Second),
			"createdAt": now.Add(-4 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": decContraID, "channelID": chFree, "userID": "2002", "userLogin": "fan1", "username": "Fan1",
			"messageID": "m-or-contra", "messageText": "CONTRADICT follow my link", "ruleID": defenseSpamRuleID,
			"rule": defenseSpamRuleDoc("new_name", true), "settingsVersion": 0, "matches": bson.A{}, "context": bson.A{},
			"mode": "semantic", "reviewSource": "first_message", "messageOrdinal": 1,
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(25 * time.Second),
			"createdAt": now.Add(-3 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": decPaidID, "channelID": chPaid, "userID": "2003", "userLogin": "regular1", "username": "Regular1",
			"messageID": "m-or-paid", "messageText": "Busco chat hot, escríbeme por privado", "ruleID": defenseSpamRuleID,
			"rule": protectedRule, "settingsVersion": 1, "matches": bson.A{}, "context": bson.A{},
			"mode": "semantic", "reviewSource": "spam_continuous",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(25 * time.Second),
			"createdAt": now.Add(-2 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": decLiteID, "channelID": chExh, "userID": "2004", "userLogin": "regular2", "username": "Regular2",
			"messageID": "m-or-lite", "messageText": "Hello LITE_ALLOW", "ruleID": defenseSpamRuleID,
			"rule": defenseSpamRuleDoc("exh_streamer", false), "settingsVersion": 1, "matches": bson.A{}, "context": bson.A{},
			"mode": "semantic", "reviewSource": "spam_continuous",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(25 * time.Second),
			"createdAt": now.Add(-1 * time.Second), "expiresAt": now.Add(180 * defenseDay),
		},
	}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("moderation_variation_jobs").InsertOne(ctx, bson.M{
		"_id": "var-ok-1", "channelID": chPaid, "terms": bson.A{"café", "rinn"}, "state": "pending", "entries": bson.A{},
		"error": "", "attempts": 1, "createdAt": now.Add(-2 * time.Second), "deadline": now.Add(60 * time.Second),
		"expiresAt": now.Add(180 * defenseDay), "model": defenseMuseModel, "version": defenseVarVersion, "providerUsage": bson.A{},
	}); err != nil {
		return err
	}

	var (
		mu        sync.Mutex
		decCalls  int
		museCalls int
		httpErrs  []error
	)
	orHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.Host != "openrouter.ai" {
			httpErrs = append(httpErrs, fmt.Errorf("unexpected OpenRouter request %s %s%s", r.Method, r.Host, r.URL.Path))
			defenseWriteJSON(w, http.StatusNotFound, nil, nil)
			return
		}
		if r.Header.Get("Authorization") != "Bearer fixture-or-key" {
			httpErrs = append(httpErrs, errors.New("missing OpenRouter Bearer key"))
		}
		switch r.URL.Path {
		case "/api/alpha/decisions":
			decCalls++
			var req struct {
				Model     string `json:"model"`
				User      string `json:"user"`
				Questions map[string]struct {
					Instructions string            `json:"instructions"`
					Criteria     map[string]string `json:"criteria"`
				} `json:"questions"`
				State struct {
					Output struct {
						Content string `json:"content"`
					} `json:"output"`
				} `json:"state"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				httpErrs = append(httpErrs, err)
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				return
			}
			msg := req.State.Output.Content
			switch {
			case msg == utf8SpamMsg:
				for _, name := range []string{"spam", "ads", "unsafe"} {
					if !strings.Contains(req.Questions[name].Criteria["true"], "viewer-selling pitch") {
						httpErrs = append(httpErrs, fmt.Errorf("missing viewer campaign guidance in %s", name))
					}
				}
				if req.Model != defenseLunaModel {
					httpErrs = append(httpErrs, fmt.Errorf("included review must use %s, got %q", defenseLunaModel, req.Model))
				}
				if !strings.Contains(req.Questions["self_promotion"].Instructions, `"new_name"`) {
					httpErrs = append(httpErrs, fmt.Errorf("self_promotion question missing broadcaster login new_name"))
				}
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"id": "or-inc-1", "model": defenseLunaModel, "provider": "openai",
					"answers": map[string]any{
						"spam":           map[string]any{"type": "noul", "noul": 0.80},
						"ads":            map[string]any{"type": "noul", "noul": 0.95},
						"self_promotion": map[string]any{"type": "noul", "noul": 0.10},
						"unsafe":         map[string]any{"type": "noul", "noul": 0.92},
					},
					"usage": map[string]any{
						"input_tokens": 400, "cost": 0.0,
						"cost_details": map[string]any{"upstream_inference_cost": 0.000155},
					},
				})
			case strings.Contains(msg, "CONTRADICT"):
				if strings.Contains(req.Questions["self_promotion"].Instructions, `"new_name"`) {
					httpErrs = append(httpErrs, errors.New("broadcaster invitation must omit broadcaster note"))
				}
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"id": "or-contra-1", "model": defenseLunaModel, "provider": "openai",
					"answers": map[string]any{
						"spam":           map[string]any{"type": "noul", "noul": 0.02},
						"ads":            map[string]any{"type": "noul", "noul": 0.99},
						"self_promotion": map[string]any{"type": "noul", "noul": 0.01},
						"unsafe":         map[string]any{"type": "noul", "noul": 0.04},
					},
					"usage": map[string]any{"input_tokens": 300, "cost": 0.0},
				})
			case msg == "Busco chat hot, escríbeme por privado":
				if len(req.Questions) != 6 || strings.Contains(req.Questions["unsafe"].Criteria["true"], "sexting") ||
					!strings.Contains(req.Questions["sexual_solicitation"].Criteria["true"], "sexting") ||
					!strings.Contains(req.Questions["solicitation_unsafe"].Criteria["true"], "sexting") {
					httpErrs = append(httpErrs, errors.New("expected independent solicitation and standard questions"))
				}
				if req.Model != defenseLunaModel {
					httpErrs = append(httpErrs, fmt.Errorf("paid continuous review must use %s, got %q", defenseLunaModel, req.Model))
				}
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"id": "or-paid-1", "model": defenseLunaModel, "provider": "openai",
					"answers": map[string]any{
						"spam":                map[string]any{"type": "noul", "noul": 0.02},
						"ads":                 map[string]any{"type": "noul", "noul": 0.73},
						"self_promotion":      map[string]any{"type": "noul", "noul": 0.01},
						"unsafe":              map[string]any{"type": "noul", "noul": 0.49},
						"sexual_solicitation": map[string]any{"type": "noul", "noul": 0.87},
						"solicitation_unsafe": map[string]any{"type": "noul", "noul": 0.43},
					},
					"usage": map[string]any{"input_tokens": 1000, "cost": 0.0001},
				})
			case strings.Contains(msg, "LITE_ALLOW"):
				if req.Model != defenseLiteModel {
					httpErrs = append(httpErrs, fmt.Errorf("exhausted continuous review must fall back to %s, got %q", defenseLiteModel, req.Model))
				}
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"id": "or-lite-1", "model": defenseLiteModel, "provider": "respan",
					"answers": map[string]any{
						"spam":           map[string]any{"type": "noul", "noul": 0.01},
						"ads":            map[string]any{"type": "noul", "noul": 0.01},
						"self_promotion": map[string]any{"type": "noul", "noul": 0.01},
						"unsafe":         map[string]any{"type": "noul", "noul": 0.02},
					},
					"usage": map[string]any{"input_tokens": 500, "cost": 0.00002},
				})
			case strings.Contains(msg, "ERR_429"):
				defenseWriteJSON(w, http.StatusTooManyRequests, nil, map[string]any{"error": "rate_limited"})
			case strings.Contains(msg, "ERR_500"):
				defenseWriteJSON(w, http.StatusInternalServerError, nil, map[string]any{"error": "unavailable"})
			case strings.Contains(msg, "ERR_INVALID"):
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"id": "or-bad-1", "model": defenseLunaModel,
					"answers": map[string]any{"spam": map[string]any{"type": "noul", "noul": 1.5}},
					"usage":   map[string]any{"input_tokens": 100, "cost": 0.0},
				})
			default:
				httpErrs = append(httpErrs, fmt.Errorf("unexpected decision message %q", msg))
				defenseWriteJSON(w, http.StatusNotFound, nil, nil)
			}
		case "/api/v1/chat/completions":
			museCalls++
			var req struct {
				Model    string `json:"model"`
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				httpErrs = append(httpErrs, err)
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				return
			}
			if req.Model != defenseMuseModel || len(req.Messages) < 2 {
				httpErrs = append(httpErrs, fmt.Errorf("unexpected variation model %q", req.Model))
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				return
			}
			var payload struct {
				Terms []string `json:"terms"`
			}
			if err := json.Unmarshal([]byte(req.Messages[1].Content), &payload); err != nil {
				httpErrs = append(httpErrs, err)
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
				return
			}
			if len(payload.Terms) == 1 && payload.Terms[0] == "café" {
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"model": defenseMuseModel,
					"choices": []map[string]any{{
						"finish_reason": "stop",
						"message": map[string]any{
							"content": `{"entries":[{"term":"café","spellings":["kafe","cafee"]}]}`,
						},
					}},
					"usage": map[string]any{"prompt_tokens": 50, "completion_tokens": 20, "cost": 0.00001},
				})
			} else if len(payload.Terms) == 1 && payload.Terms[0] == "ño" {
				// 2-rune multibyte term (3 UTF-8 bytes) must NOT accept an expanded spelling.
				defenseWriteJSON(w, http.StatusOK, nil, map[string]any{
					"model": defenseMuseModel,
					"choices": []map[string]any{{
						"finish_reason": "stop",
						"message": map[string]any{
							"content": `{"entries":[{"term":"ño","spellings":["noo"]}]}`,
						},
					}},
					"usage": map[string]any{"prompt_tokens": 20, "completion_tokens": 10, "cost": 0.000005},
				})
			} else {
				httpErrs = append(httpErrs, fmt.Errorf("unexpected variation terms (cache reuse broken?): %v", payload.Terms))
				defenseWriteJSON(w, http.StatusBadRequest, nil, nil)
			}
		default:
			httpErrs = append(httpErrs, fmt.Errorf("unexpected OpenRouter path %s", r.URL.Path))
			defenseWriteJSON(w, http.StatusNotFound, nil, nil)
		}
	})

	vars := map[string]string{"OPENROUTER_API_KEY": "fixture-or-key"}
	if err := s.Injected(ctx, vars, orHandler); err != nil {
		return fmt.Errorf("injected OpenRouter pass 1: %w", err)
	}

	// Verify pass 1 outcomes before pass 2 flushes pending included Polar event & runs fail-open cases.
	var contraDoc struct {
		Verdict string             `bson:"verdict"`
		Status  string             `bson:"status"`
		Scores  map[string]float64 `bson:"scores"`
	}
	if err := d.findOne("moderation_decisions", bson.M{"_id": decContraID}, &contraDoc); err != nil {
		return err
	}
	if contraDoc.Verdict != "uncertain" || contraDoc.Status != "uncertain" ||
		!defenseNear(contraDoc.Scores["safe"], 0.96, 1e-6) || !defenseNear(contraDoc.Scores["violation"], 0.99, 1e-6) {
		return fmt.Errorf("contradiction guard failed: %+v", contraDoc)
	}
	if err := errors.Join(
		d.count("moderation_decisions", bson.M{"_id": decIncID, "state": "completed", "verdict": "violation", "status": "completed", "model": defenseLunaModel, "cost": 0.000155, "charge.credits": 0, "charge.status": "pending", "charge.customerID": "cust-" + chFree}, 1),
		d.count("moderation_decisions", bson.M{"_id": decPaidID, "state": "completed", "verdict": "violation", "scores.sexual_solicitation": 0.87, "scores.violation": 0.87, "scores.standard_safe": 0.51, "scores.safe": bson.M{"$gt": 0.56, "$lt": 0.58}, "status": "completed", "model": defenseLunaModel, "charge.credits": 5, "charge.status": "pending", "charge.pricingVersion": defensePricingVer}, 1),
		d.count("moderation_decisions", bson.M{"_id": decLiteID, "state": "completed", "verdict": "allow", "status": "completed", "model": defenseLiteModel, "charge.credits": 0, "charge.status": "none"}, 1),
		d.count("moderation_variation_jobs", bson.M{"_id": "var-ok-1", "state": "completed", "error": "", "entries": bson.M{"$size": 2}}, 1),
		d.count("moderation_variation_caches", bson.M{"_id": defenseVariationKey(chPaid, "café"), "channelID": chPaid, "entry.term": "café", "expiresAt": bson.M{"$type": "date"}}, 1),
	); err != nil {
		return fmt.Errorf("OpenRouter pass 1 assertions: %w", err)
	}

	// Pass 2: fail-open errors (429, 500, invalid_response) + rejected 2-rune multibyte variation ("ño"),
	// while maintainSemanticDecisions records decIncID's zero-credit Polar event without debiting credits.
	dec429ID := defenseModerationDecisionID(chPaid, "m-429", defenseSpamRuleID)
	dec500ID := defenseModerationDecisionID(chPaid, "m-500", defenseSpamRuleID)
	decBadID := defenseModerationDecisionID(chPaid, "m-inv", defenseSpamRuleID)
	if _, err := s.DB.Collection("moderation_decisions").InsertMany(ctx, []bson.M{
		{
			"_id": dec429ID, "channelID": chPaid, "userID": "3001", "username": "u429", "messageID": "m-429",
			"messageText": "ERR_429", "ruleID": defenseSpamRuleID, "rule": defenseSpamRuleDoc("paid_streamer", false),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "spam_continuous",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(25 * time.Second),
			"createdAt": now, "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": dec500ID, "channelID": chPaid, "userID": "3002", "username": "u500", "messageID": "m-500",
			"messageText": "ERR_500", "ruleID": defenseSpamRuleID, "rule": defenseSpamRuleDoc("paid_streamer", false),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "spam_continuous",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(25 * time.Second),
			"createdAt": now, "expiresAt": now.Add(180 * defenseDay),
		},
		{
			"_id": decBadID, "channelID": chPaid, "userID": "3003", "username": "uinv", "messageID": "m-inv",
			"messageText": "ERR_INVALID", "ruleID": defenseSpamRuleID, "rule": defenseSpamRuleDoc("paid_streamer", false),
			"settingsVersion": 1, "matches": bson.A{}, "context": bson.A{}, "mode": "semantic", "reviewSource": "spam_continuous",
			"state": "pending", "verdict": "uncertain", "status": "pending",
			"charge":      bson.M{"status": "none", "credits": 0, "externalID": "", "customerID": ""},
			"consequence": bson.M{"status": "none"}, "deadline": now.Add(25 * time.Second),
			"createdAt": now, "expiresAt": now.Add(180 * defenseDay),
		},
	}); err != nil {
		return err
	}
	if _, err := s.DB.Collection("moderation_variation_jobs").InsertOne(ctx, bson.M{
		"_id": "var-short-utf8", "channelID": chPaid, "terms": bson.A{"ño"}, "state": "pending", "entries": bson.A{},
		"error": "", "attempts": 1, "createdAt": now, "deadline": now.Add(60 * time.Second),
		"expiresAt": now.Add(180 * defenseDay), "model": defenseMuseModel, "version": defenseVarVersion, "providerUsage": bson.A{},
	}); err != nil {
		return err
	}

	if err := s.Injected(ctx, vars, orHandler); err != nil {
		return fmt.Errorf("injected OpenRouter pass 2: %w", err)
	}

	if err := errors.Join(
		d.count("moderation_decisions", bson.M{"_id": decIncID, "charge.status": "recorded", "charge.credits": 0}, 1),
		d.count("moderation_decisions", bson.M{"_id": dec429ID, "state": "completed", "verdict": "uncertain", "status": "rate_limited", "charge.credits": 0, "charge.status": "none"}, 1),
		d.count("moderation_decisions", bson.M{"_id": dec500ID, "state": "completed", "verdict": "uncertain", "status": "unavailable", "charge.credits": 0, "charge.status": "none"}, 1),
		d.count("moderation_decisions", bson.M{"_id": decBadID, "state": "completed", "verdict": "uncertain", "status": "invalid_response", "charge.credits": 0, "charge.status": "none"}, 1),
		d.count("moderation_variation_jobs", bson.M{"_id": "var-short-utf8", "state": "failed", "error": "invalid_generation"}, 1),
		d.count("moderation_variation_caches", bson.M{"_id": defenseVariationKey(chPaid, "ño")}, 0),
	); err != nil {
		return fmt.Errorf("OpenRouter pass 2 assertions: %w", err)
	}

	// Verify included review Polar event queued with 0 credits and neither chFree nor chPaid (variation) was debited.
	incPolar, err := d.listJSON("twitch:" + chFree + ":ai:polarshevent")
	if err != nil || len(incPolar) != 1 {
		return fmt.Errorf("expected 1 Polar event for included review, got %d err=%v", len(incPolar), err)
	}
	if err := defenseVerifyPolarEvent(incPolar[0], "cust-"+chFree, "moderation:"+decIncID, 0, 0.000155, 0.0155, "openai"); err != nil {
		return err
	}
	rawFreeCreds, err = s.Redis.Get(ctx, "twitch:"+chFree+":ai:credits").Result()
	if err != nil || json.Unmarshal([]byte(rawFreeCreds), &freeCreds) != nil || freeCreds.Used != 0 || freeCreds.Balance != 1000 {
		return fmt.Errorf("included review debited free balance: %q", rawFreeCreds)
	}
	rawPaidCreds, err = s.Redis.Get(ctx, "twitch:"+chPaid+":ai:credits").Result()
	if err != nil || json.Unmarshal([]byte(rawPaidCreds), &paidCreds) != nil || paidCreds.Used != 0 || paidCreds.Balance != 1000 {
		return fmt.Errorf("variation job or unexecuted paid review debited paid balance: %q", rawPaidCreds)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(httpErrs) > 0 {
		return errors.Join(httpErrs...)
	}
	if decCalls != 7 || museCalls != 2 {
		return fmt.Errorf("unexpected OpenRouter call counts: decisions=%d muse=%d", decCalls, museCalls)
	}
	return nil
}

func defenseVerifyPolarEvent(ev map[string]any, wantCustomer, wantExternal string, wantCredits, wantCostUSD, wantCostCents float64, wantVendor string) error {
	if ev["name"] != "ai_usage" || ev["customerId"] != wantCustomer || ev["externalId"] != wantExternal {
		return fmt.Errorf("polar identity mismatch: name=%v customer=%v external=%v", ev["name"], ev["customerId"], ev["externalId"])
	}
	meta, ok := ev["metadata"].(map[string]any)
	if !ok {
		return errors.New("polar event missing metadata object")
	}
	credits, _ := meta["credits"].(float64)
	costUSD, _ := meta["cost"].(float64)
	costObj, _ := meta["_cost"].(map[string]any)
	costCents, _ := costObj["amount"].(float64)
	llmObj, _ := meta["_llm"].(map[string]any)
	if !defenseNear(credits, wantCredits, 1e-9) {
		return fmt.Errorf("polar credits: got %v, want %v", credits, wantCredits)
	}
	if !defenseNear(costUSD, wantCostUSD, 1e-9) {
		return fmt.Errorf("polar cost USD: got %v, want %v", costUSD, wantCostUSD)
	}
	if !defenseNear(costCents, wantCostCents, 1e-9) || costObj["currency"] != "usd" {
		return fmt.Errorf("polar _cost: got %v, want %v usd", costObj, wantCostCents)
	}
	if llmObj["vendor"] != wantVendor || meta["reason"] != "contextual_moderation" {
		return fmt.Errorf("polar llm/reason mismatch: llm=%v reason=%v", llmObj, meta["reason"])
	}
	return nil
}
