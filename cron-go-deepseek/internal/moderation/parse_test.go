package moderation

import (
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestDocumentParsersPreserveFieldsAndUTF8(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	raw := bson.M{
		"_id":             "dec-é",
		"channelID":       "ch-世界",
		"userID":          "u-1",
		"username":        "用户🎉",
		"userLogin":       "viewer_login",
		"messageID":       "msg-1",
		"messageText":     "Café 🎉 世界",
		"ruleID":          "custom",
		"settingsVersion": int32(1),
		"rule": bson.M{
			"id":      "custom",
			"type":    "blacklist",
			"enabled": true,
			"semantic": bson.M{
				"enabled":          true,
				"thresholdPercent": 85.5,
				"policy":           "Prohibit negative behavior.",
				"onUncertain":      "allow_and_log",
				"categories":       bson.A{"spam", "ads"},
				"examples":         bson.A{bson.M{"message": "bad", "label": "violation"}},
			},
		},
		"matches": bson.A{bson.M{"matcherID": "m", "text": "Café", "start": int32(5), "end": int32(10)}},
		"context": bson.A{bson.M{
			"messageID": "prior", "username": "streamer", "message": "你好 🎉",
			"timestamp": int64(1234), "isBroadcaster": true,
		}},
		"charge": bson.M{
			"status": "pending", "credits": int32(1), "billableCostUSD": 0.0000063,
			"pricingVersion": SemanticPricingVersion, "usdPerMillionInputTokens": 0.042,
			"externalID": "moderation:dec-é", "customerID": "cust",
		},
		"cost":     0.000155,
		"deadline": now,
	}
	decision := DecisionFromDoc(raw)
	if decision == nil || decision.ID != "dec-é" || decision.ChannelID != "ch-世界" || decision.Username != "用户🎉" ||
		!decision.UserLoginPresent || decision.UserLogin != "viewer_login" || decision.SettingsVersion != 1 {
		t.Fatalf("decision identity = %+v", decision)
	}
	if decision.Rule.Semantic == nil || decision.Rule.Semantic.Categories == nil || len(*decision.Rule.Semantic.Categories) != 2 ||
		(*decision.Rule.Semantic.Categories)[0] != SpamCategorySpam {
		t.Fatalf("semantic categories = %+v", decision.Rule.Semantic)
	}
	if decision.Rule.Semantic.ThresholdPercent == nil || *decision.Rule.Semantic.ThresholdPercent != 85.5 ||
		len(decision.Rule.Semantic.Examples) != 1 || decision.Rule.Semantic.Examples[0].Label != "violation" {
		t.Fatalf("semantic = %+v", decision.Rule.Semantic)
	}
	if len(decision.Matches) != 1 || decision.Matches[0].Start != 5 || decision.Matches[0].End != 10 || decision.Matches[0].Text != "Café" {
		t.Fatalf("matches = %+v", decision.Matches)
	}
	if len(decision.Context) != 1 || decision.Context[0].Timestamp != 1234 || !decision.Context[0].IsBroadcasterMessage() ||
		decision.Context[0].Message != "你好 🎉" {
		t.Fatalf("context = %+v", decision.Context)
	}
	if decision.Charge.Status != "pending" || decision.Charge.Credits != 1 || decision.Charge.BillableCostUSD == nil ||
		*decision.Charge.BillableCostUSD != 0.0000063 || decision.Charge.CustomerID != "cust" || decision.Cost != 0.000155 {
		t.Fatalf("charge = %+v cost=%v", decision.Charge, decision.Cost)
	}
	missingSettings := DecisionFromDoc(bson.M{"_id": "legacy", "channelID": "ch"})
	if missingSettings == nil || missingSettings.SettingsVersion != -1 {
		t.Fatalf("missing settings version = %+v", missingSettings)
	}

	settings := SettingsFromDoc(bson.M{
		"channelID": "ch", "enabled": true, "settingsVersion": int32(2),
		"spamProtection": bson.M{"enabled": false, "categories": bson.A{}},
		"rules":          bson.A{bson.M{"id": "custom", "enabled": true}},
	})
	if settings == nil || settings.ChannelID != "ch" || settings.SettingsVersion != 2 || settings.SpamProtection == nil ||
		settings.SpamProtection.Enabled || settings.SpamProtection.Categories == nil || len(settings.SpamProtection.Categories) != 0 {
		t.Fatalf("settings = %+v", settings)
	}
	if len(settings.Rules) != 1 || settings.Rules[0].ID != "custom" || !settings.Rules[0].Enabled {
		t.Fatalf("settings rules = %+v", settings.Rules)
	}
	owner := OwnerFromDoc(bson.M{
		"plan_tier": "pro", "polar_sh_customer_id": "cust",
		"accounts": bson.A{bson.M{"type": "twitch", "id": "ch", "name": "Stored_É"}},
	})
	if owner == nil || owner.BroadcasterName("ch") != "Stored_É" || owner.PlanTier != "pro" {
		t.Fatalf("owner = %+v", owner)
	}
	job := VariationJobFromDoc(bson.M{
		"_id": "job", "channelID": "ch", "terms": bson.A{"rinn"}, "state": "pending",
		"entries": bson.A{}, "deadline": now, "providerUsage": bson.A{},
	})
	if job == nil || job.ID != "job" || len(job.Terms) != 1 || job.Entries == nil || len(job.Entries) != 0 || job.ProviderUsage == nil {
		t.Fatalf("job = %+v", job)
	}
	entry, err := BuildVariation("rinn", []any{"rin"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, ok := ParseGeneratedVariation(bson.M{
		"term": entry.Term, "spellings": entry.Spellings, "version": entry.Version,
		"pattern": bson.M{"id": entry.Pattern.ID, "source": entry.Pattern.Source, "boundary": entry.Pattern.Boundary, "ignoreCase": entry.Pattern.IgnoreCase},
	})
	if !ok || parsed.Term != "rinn" || parsed.Pattern.Source != entry.Pattern.Source || !parsed.Pattern.IgnoreCase {
		t.Fatalf("parsed variation = %+v ok=%v", parsed, ok)
	}
}
