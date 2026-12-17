package usage

import (
	"context"
	"testing"
	"time"
)

// These literals are deliberately independent of GiftPackPairs and the shared
// giftproducts package so a catalog typo or regression fails here directly.
const (
	giftProductTestMeterID    = "5103e79b-fd74-4ba8-a287-f95574f9addf"
	giftProductTestCustomerID = "customer-1"
)

type giftProductLiteralPack struct {
	name                 string
	productID            string
	fulfillmentProductID string
	credits              float64
}

func giftProductLiteralPacks() []giftProductLiteralPack {
	return []giftProductLiteralPack{
		{
			name:                 "gift_40k",
			productID:            "6e0c530d-affc-44be-a51b-e11453ef1fa7",
			fulfillmentProductID: "f14a61f4-a572-4c05-bf4e-1b013d0dc77a",
			credits:              40_000,
		},
		{
			name:                 "gift_250k",
			productID:            "815d0efe-1d23-4fca-8762-ae3a9253b0bc",
			fulfillmentProductID: "019b6291-80a0-4b31-bb09-feaaa9afe5eb",
			credits:              250_000,
		},
		{
			name:                 "gift_550k",
			productID:            "7d0d5f0e-102a-4255-abf3-6f379e2da4ce",
			fulfillmentProductID: "3f6010b6-4108-4bf9-ab83-b035eeed6962",
			credits:              550_000,
		},
	}
}

func giftProductTestEvents(creditID, grantID, benefitID string, units float64) []AiUsageEvent {
	return []AiUsageEvent{
		{
			"id": creditID, "name": "meter.credited", "source": "system",
			"timestamp": "2026-10-08T12:00:00.000Z",
			"metadata": map[string]any{
				"meter_id": giftProductTestMeterID, "units": units, "rollover": true,
			},
		},
		{
			"id": "benefit-event-" + creditID, "name": "benefit.granted", "source": "system",
			"timestamp": "2026-10-08T12:00:00.100Z",
			"metadata": map[string]any{
				"benefit_type": "meter_credit", "benefit_grant_id": grantID, "benefit_id": benefitID,
			},
		},
	}
}

func giftProductTestGrant(grantID, benefitID, orderID string, units float64) *CreditGrant {
	meterID := giftProductTestMeterID
	rollover := true
	return &CreditGrant{
		ID: grantID, CustomerID: giftProductTestCustomerID, BenefitID: benefitID,
		OrderID: strPtr(orderID),
		Benefit: CreditBenefit{
			ID: benefitID, Type: "meter_credit",
			Properties: CreditBenefitProperties{
				MeterID: &meterID, Units: &units, Rollover: &rollover,
			},
		},
	}
}

func giftProductTestOrder(orderID, productID string, totalAmount float64) *CreditOrder {
	return &CreditOrder{
		ID: orderID, CustomerID: giftProductTestCustomerID, ProductID: productID,
		Paid: true, TotalAmount: totalAmount,
		Metadata: map[string]any{
			"source": "dimabot_gift_fulfillment", "gift_id": "gift-" + orderID,
		},
	}
}

type giftProductTestReads struct {
	grants map[string]*CreditGrant
	orders map[string]*CreditOrder
}

func (r *giftProductTestReads) Grant(ctx context.Context, id string) (*CreditGrant, error) {
	return r.grants[id], nil
}

func (r *giftProductTestReads) Order(ctx context.Context, id string) (*CreditOrder, error) {
	return r.orders[id], nil
}

type giftProductTestDashboardStore struct {
	rows []DailyAggregateRow
}

func (s *giftProductTestDashboardStore) AggregateDashboard(ctx context.Context, filter DashboardAggregateFilter) ([]DailyAggregateRow, error) {
	return s.rows, nil
}

func (s *giftProductTestDashboardStore) FindDashboardByKey(ctx context.Context, key string) (*DashboardDocument, error) {
	return nil, nil
}

func (s *giftProductTestDashboardStore) SaveDashboard(ctx context.Context, document DashboardDocument) error {
	return nil
}

func (s *giftProductTestDashboardStore) FindOpenDashboards(ctx context.Context, now time.Time, limit int) ([]DashboardDocument, error) {
	return nil, nil
}

func (s *giftProductTestDashboardStore) UpdateDashboardData(ctx context.Context, id any, data DashboardData, refreshedAt time.Time) error {
	return nil
}

type giftProductTestDashboardStates struct{}

func (s *giftProductTestDashboardStates) FindLedgerState(ctx context.Context, channelID, customerID string) (*LedgerState, error) {
	return nil, nil
}

func TestGiftPackCatalogMatchesPinnedBaselineLiterals(t *testing.T) {
	expected := giftProductLiteralPacks()
	if len(GiftPackPairs) != len(expected) {
		t.Fatalf("gift pack count = %d, want %d", len(GiftPackPairs), len(expected))
	}
	for i, want := range expected {
		got := GiftPackPairs[i]
		if got.ProductID != want.productID || got.FulfillmentProductID != want.fulfillmentProductID ||
			got.Credits != int64(want.credits) {
			t.Fatalf("%s shared catalog = %+v, want product=%s fulfillment=%s credits=%.0f",
				want.name, got, want.productID, want.fulfillmentProductID, want.credits)
		}
	}
}

func TestClassifyPolarCreditSourcesLiteralSuccessPaths(t *testing.T) {
	// Subscription path.
	meterID := giftProductTestMeterID
	rollover := true
	subUnits := 800_000.0
	subGrant := &CreditGrant{
		ID: "grant-sub", CustomerID: giftProductTestCustomerID, BenefitID: "benefit-sub",
		SubscriptionID: strPtr("sub-1"),
		Benefit: CreditBenefit{
			ID: "benefit-sub", Type: "meter_credit",
			Properties: CreditBenefitProperties{
				MeterID: &meterID, Units: &subUnits, Rollover: &rollover,
			},
		},
	}
	// Purchased pack path.
	packGrant := giftProductTestGrant("grant-pack", "benefit-pack", "order-pack", 40_000)
	packOrder := &CreditOrder{
		ID: "order-pack", CustomerID: giftProductTestCustomerID,
		ProductID: "45c32959-3fa2-41a6-855c-bbeafcf9ce3c",
		Paid:      true, TotalAmount: 500,
		Metadata: map[string]any{"source": "dimabot_credit_store"},
	}

	type classifyCase struct {
		name     string
		events   []AiUsageEvent
		grant    *CreditGrant
		order    *CreditOrder
		creditID string
		want     string
	}
	cases := []classifyCase{
		{
			name: "subscription_credits", events: giftProductTestEvents("credit-sub", "grant-sub", "benefit-sub", 40_000),
			grant: subGrant, creditID: "credit-sub", want: "subscription_credits",
		},
		{
			name: "purchased_pack", events: giftProductTestEvents("credit-pack", "grant-pack", "benefit-pack", 40_000),
			grant: packGrant, order: packOrder, creditID: "credit-pack", want: "purchased_pack",
		},
	}
	for _, pack := range giftProductLiteralPacks() {
		creditID := "credit-" + pack.name
		grantID := "grant-" + pack.name
		benefitID := "benefit-" + pack.name
		orderID := "order-" + pack.name
		cases = append(cases, classifyCase{
			name:     "gifted_" + pack.name,
			events:   giftProductTestEvents(creditID, grantID, benefitID, pack.credits),
			grant:    giftProductTestGrant(grantID, benefitID, orderID, pack.credits),
			order:    giftProductTestOrder(orderID, pack.fulfillmentProductID, 0),
			creditID: creditID, want: "gifted_credits",
		})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reads := &giftProductTestReads{
				grants: map[string]*CreditGrant{tc.grant.ID: tc.grant},
				orders: map[string]*CreditOrder{},
			}
			if tc.order != nil {
				reads.orders[tc.order.ID] = tc.order
			}
			sources, err := ClassifyPolarCreditSources(context.Background(), giftProductTestCustomerID, tc.events, reads)
			if err != nil {
				t.Fatalf("ClassifyPolarCreditSources: %v", err)
			}
			if len(sources) != 1 || sources[tc.creditID] != tc.want {
				t.Fatalf("classification = %#v, want %s=%s", sources, tc.creditID, tc.want)
			}
		})
	}
}

func TestGiftedCreditsClassificationHistoryAndDashboardEffect(t *testing.T) {
	start := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	window := AiUsageWindow{
		From: "2026-10-08", To: "2026-10-08", TimeZone: "UTC",
		StartTimestamp: start, EndTimestampExclusive: start.Add(24 * time.Hour),
		Days: []string{"2026-10-08"},
	}

	for _, pack := range giftProductLiteralPacks() {
		t.Run(pack.name, func(t *testing.T) {
			creditID := "credit-" + pack.name
			grantID := "grant-" + pack.name
			benefitID := "benefit-" + pack.name
			orderID := "order-" + pack.name
			events := giftProductTestEvents(creditID, grantID, benefitID, pack.credits)
			grant := giftProductTestGrant(grantID, benefitID, orderID, pack.credits)
			order := giftProductTestOrder(orderID, pack.fulfillmentProductID, 0)
			reads := &giftProductTestReads{
				grants: map[string]*CreditGrant{grantID: grant},
				orders: map[string]*CreditOrder{orderID: order},
			}
			listEvents := func(ctx context.Context, request PolarEventsListRequest) (PolarEventsPage, error) {
				switch request.Name {
				case "meter.credited":
					return PolarEventsPage{Items: []AiUsageEvent{events[0]}}, nil
				case "benefit.granted":
					return PolarEventsPage{Items: []AiUsageEvent{events[1]}}, nil
				default:
					return PolarEventsPage{Items: []AiUsageEvent{}}, nil
				}
			}

			transactions, err := FetchAiUsageTransactions(
				context.Background(), giftProductTestCustomerID, window, listEvents, reads)
			if err != nil {
				t.Fatalf("FetchAiUsageTransactions: %v", err)
			}
			if len(transactions) != 1 {
				t.Fatalf("transactions = %#v, want one gifted credit adjustment", transactions)
			}
			transaction := transactions[0]
			if transaction.ID != "polar-credit:"+creditID ||
				transaction.AdjustmentType == nil || *transaction.AdjustmentType != "gifted_credits" ||
				transaction.EntryKind != "adjustment" || transaction.Category != CategoryCreditAdjustment ||
				transaction.Operation != "permanent_credit_grant" ||
				transaction.Credits != -pack.credits {
				t.Fatalf("history transaction = %#v", transaction)
			}
			if transaction.Source == nil || *transaction.Source != "polar_meter_credit" {
				t.Fatalf("history transaction source = %v", transaction.Source)
			}

			summary := BuildAiUsageSummary(transactions, window)
			if summary.GrantedCredits != pack.credits || summary.TotalSpentCredits != 0 ||
				summary.NetConsumedCredits != -pack.credits || summary.TransactionCount != 0 ||
				len(summary.Daily) != 1 || summary.Daily[0].Credits != 0 {
				t.Fatalf("summary = %#v, gifted credits must not count as spend", summary)
			}

			document := receiptDocumentFromTransaction(transaction, "channel-1", giftProductTestCustomerID, TierPro, start)
			if document.AdjustmentType == nil || *document.AdjustmentType != "gifted_credits" {
				t.Fatalf("receipt adjustmentType = %v, want gifted_credits", document.AdjustmentType)
			}
			if stored := receiptBSON(document); stored["adjustmentType"] != "gifted_credits" {
				t.Fatalf("stored receipt adjustmentType = %#v, want gifted_credits", stored["adjustmentType"])
			}

			dashboard := &giftProductTestDashboardStore{rows: []DailyAggregateRow{{
				Date: "2026-10-08", Category: "credit_adjustment", EntryKind: "adjustment",
				AdjustmentType: *document.AdjustmentType, Granted: pack.credits, Adjustments: 1,
			}}}
			request := DashboardRequestFromInput(DashboardInput{
				ChannelID: "channel-1", CustomerID: giftProductTestCustomerID, PlanTier: "pro",
				AccountCreatedAt: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), Window: window,
			})
			data, err := ComputeDashboard(context.Background(), dashboard, &giftProductTestDashboardStates{}, request, start)
			if err != nil {
				t.Fatalf("ComputeDashboard: %v", err)
			}
			if data.Summary == nil || data.Summary.GrantedCredits != pack.credits ||
				len(data.Summary.Adjustments) != 1 ||
				data.Summary.Adjustments[0].Type != "gifted_credits" ||
				data.Summary.Adjustments[0].GrantedCredits != pack.credits ||
				data.Summary.Adjustments[0].TransactionCount != 1 {
				t.Fatalf("dashboard summary = %#v", data.Summary)
			}
		})
	}
}

func TestGiftedCreditClassificationRejectsWrongProducts(t *testing.T) {
	cases := []struct {
		name      string
		productID string
		credits   float64
	}{
		{
			name:      "550k_fulfillment_typo",
			productID: "3f6016b6-4108-4bf9-ab83-b035eeed6962",
			credits:   550_000,
		},
		{
			name:      "40k_paid_product",
			productID: "6e0c530d-affc-44be-a51b-e11453ef1fa7",
			credits:   40_000,
		},
		{
			name:      "250k_paid_product",
			productID: "815d0efe-1d23-4fca-8762-ae3a9253b0bc",
			credits:   250_000,
		},
		{
			name:      "550k_paid_product",
			productID: "7d0d5f0e-102a-4255-abf3-6f379e2da4ce",
			credits:   550_000,
		},
		{
			name:      "unknown_product",
			productID: "00000000-0000-4000-8000-000000000000",
			credits:   40_000,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			creditID := "credit-" + tc.name
			grantID := "grant-wrong-product"
			benefitID := "benefit-wrong-product"
			orderID := "order-wrong-product"
			reads := &giftProductTestReads{
				grants: map[string]*CreditGrant{
					grantID: giftProductTestGrant(grantID, benefitID, orderID, tc.credits),
				},
				orders: map[string]*CreditOrder{
					orderID: giftProductTestOrder(orderID, tc.productID, 0),
				},
			}
			sources, err := ClassifyPolarCreditSources(
				context.Background(), giftProductTestCustomerID,
				giftProductTestEvents(creditID, grantID, benefitID, tc.credits), reads)
			if err != nil {
				t.Fatalf("ClassifyPolarCreditSources: %v", err)
			}
			if len(sources) != 0 {
				t.Fatalf("wrong product %s classified as %#v, want unclassified", tc.productID, sources)
			}
		})
	}
}
