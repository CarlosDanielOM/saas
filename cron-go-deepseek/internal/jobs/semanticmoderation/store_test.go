package semanticmoderation

import (
	"context"
	"testing"

	"dimacron/internal/collections"
	"dimacron/internal/moderation"
	"dimacron/internal/platform"
)

func TestModerationCollectionsMatchSharedContracts(t *testing.T) {
	if decisionCollection != collections.ModerationDecisions {
		t.Fatalf("decision collection = %q", decisionCollection)
	}
	if cacheCollection != collections.ModerationVariationCaches {
		t.Fatalf("variation cache collection = %q", cacheCollection)
	}
	if jobsCollection != collections.ModerationVariationJobs {
		t.Fatalf("variation job collection = %q", jobsCollection)
	}
	if settingsCollection != "channel_moderation_settings" {
		t.Fatalf("settings collection = %q", settingsCollection)
	}
}

func TestMaintainQueueFailureStaysPendingWithoutIncludedDebit(t *testing.T) {
	included := &moderation.ModerationDecision{
		ID: "inc-é", ChannelID: "ch-é", UserID: "u", Username: "Name", MessageID: "msg-é",
		Model: moderation.SpamClassifierModel, InputTokens: 120, Cost: 0.0005,
		Charge: moderation.Charge{
			Status: "pending", Credits: 0, BillableCostUSD: moderation.FloatPtr(0),
			ExternalID: "moderation:inc-é", CustomerID: "cust-é",
		},
	}
	deps := newFakeDeps()
	deps.charges = []*moderation.ModerationDecision{included}
	deps.sendDelivery = platform.Delivery{Message: "Failed to queue AI event"}
	clock := &testClock{now: testNow}
	service := testService(deps, clock)
	if err := service.MaintainSemanticDecisions(context.Background()); err != nil {
		t.Fatalf("queue failure maintenance: %v", err)
	}
	if len(deps.sent) != 1 || len(deps.recordedIDs) != 0 {
		t.Fatalf("queue failure sent=%d recorded=%v", len(deps.sent), deps.recordedIDs)
	}
	usage := deps.sent[0]
	if usage.Mode != "cache" || usage.ChargeCredits == nil || *usage.ChargeCredits || usage.Credits != 0 ||
		usage.ProviderCostUSD == nil || *usage.ProviderCostUSD != 0.0005 ||
		usage.CustomerID != "cust-é" || usage.EntryID != "moderation:inc-é" {
		t.Fatalf("included usage = %+v", usage)
	}

	deps.sendDelivery = platform.Delivery{Queued: true}
	if err := service.MaintainSemanticDecisions(context.Background()); err != nil {
		t.Fatalf("queue recovery maintenance: %v", err)
	}
	if len(deps.sent) != 2 || len(deps.recordedIDs) != 1 || deps.recordedIDs[0] != "inc-é" {
		t.Fatalf("queue recovery sent=%d recorded=%v", len(deps.sent), deps.recordedIDs)
	}

	deps.charges = nil
	if err := service.MaintainSemanticDecisions(context.Background()); err != nil {
		t.Fatalf("recorded rerun maintenance: %v", err)
	}
	if len(deps.sent) != 2 {
		t.Fatalf("recorded charge replayed: sent=%d", len(deps.sent))
	}
}
