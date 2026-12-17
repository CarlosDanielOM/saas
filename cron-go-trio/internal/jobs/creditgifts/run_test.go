package creditgifts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/commands"
	"dimacron/internal/core"
	"dimacron/internal/gifts"
)

func TestGiftWithActivityDisabledAndNoMessageID(t *testing.T) {
	f := newFixture(t)
	f.env.Vars.(core.MapVars)["ACTIVITY_LOG_ENABLED"] = "false"
	client, err := commands.New(f.env)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := client.Close(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	f.proc = newProcessor(f.env, f, client.Activity)
	f.user.Language = ""
	f.chatBody = `{"data":[]}`
	f.pass(1, false)
	f.now = f.gift.NextAttemptAt
	f.pass(0, false)
	if f.sends != 1 || f.gift.AnnouncedAt.IsZero() || f.gift.AnnouncementMessageID != "" || f.gift.Attempts != 0 {
		t.Fatal(f.gift)
	}
}

func TestGiftRetryThenAnnounceOnce(t *testing.T) {
	f := newFixture(t)
	f.chatStatus, f.chatBody = 403, `{"error":"Forbidden","message":"refused"}`
	f.pass(1, true)
	g := &f.gift
	if g.Status != gifts.StatusDelivered || g.Attempts != 1 || g.AnnouncementAttempts != 1 || !g.AnnouncedAt.IsZero() ||
		g.LastError != "Gift chat announcement failed" || g.NextAttemptAt.Sub(f.now) != 15*time.Second || len(f.rows) != 1 {
		t.Fatal(g, f.rows)
	}
	first := f.rows[0]
	if first.Outcome != "failed" || first.Reason != "twitch_rejected" || first.DurationMs == nil || first.Data["httpStatus"] != 403 ||
		first.Data["twitchMessage"] != "refused" || first.Ref != "" || len(first.Data) != 3 {
		t.Fatal(first)
	}
	f.pass(0, false)
	f.now = g.NextAttemptAt
	f.chatStatus, f.chatBody = 200, `{"data":[{"message_id":"ack","is_sent":true}]}`
	f.panicActivity = true
	f.pass(1, false)
	f.now = g.NextAttemptAt
	f.pass(0, false)
	if g.AnnouncementMessageID != "ack" || g.AnnouncedAt.IsZero() || g.LastError != "" || g.AnnouncementAttempts != 2 ||
		f.sends != 2 || len(f.rows) != 2 || f.reads != 0 || f.invalidations != 0 || len(f.snapshots) != 0 {
		t.Fatal(g, f.rows)
	}
	row := f.rows[1]
	if row.Kind != "bot_message" || row.ChannelID != "42" || row.Name != "bot" || row.Actor != nil || row.DedupeKey != "" ||
		row.Outcome != "ok" || row.Reason != "" || row.Ref != "ack" || row.DurationMs == nil || row.Data["origin"] != "bot" ||
		row.Data["messageId"] != "ack" || len(row.Data) != 2 ||
		row.Text != "🎁 @ab regaló 40.000 créditos permanentes de IA a @ana. ¡Ya están disponibles! ¡Gracias!" {
		t.Fatal(row)
	}
}

func TestGiftHeldForModerationStops(t *testing.T) {
	f := newFixture(t)
	f.chatBody = `{"data":[{"message_id":"held","is_sent":false,"drop_reason":{"message":"review"}}]}`
	f.pass(1, false)
	f.now = f.gift.NextAttemptAt
	f.pass(0, false)
	if f.gift.AnnouncementStoppedAt.IsZero() || !f.gift.AnnouncedAt.IsZero() || f.gift.AnnouncementMessageID != "" ||
		f.gift.LastError != "Gift announcement held for moderation" || f.gift.Attempts != 0 || f.sends != 1 || len(f.rows) != 1 {
		t.Fatal(f.gift, f.rows)
	}
	row := f.rows[0]
	if row.Outcome != "blocked" || row.Reason != "held_for_moderation" || row.Ref != "held" || row.Data["twitchMessage"] != "review" ||
		row.Data["messageId"] != "held" || row.DurationMs == nil {
		t.Fatal(row)
	}
}

func TestGiftFailedResponses(t *testing.T) {
	for _, test := range []struct {
		name, body, outcome, reason string
		noToken, timed              bool
	}{
		{"token unavailable", "", "failed", "no_token", true, false},
		{"invalid JSON", "{", "failed", "exception", false, false},
		// The source records sent before accessing data[0] throws; the gift still retries.
		{"missing data", `{}`, "ok", "", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t)
			f.chatBody, f.noToken = test.body, test.noToken
			for i := 1; i <= 5; i++ {
				f.pass(1, true)
				if f.gift.AnnouncementAttempts != i || f.gift.Attempts != i || len(f.rows) != i ||
					f.gift.NextAttemptAt.Sub(f.now) != gifts.RetryDelay(i) || f.gift.AnnouncementStoppedAt.IsZero() != (i < 5) {
					t.Fatal(f.gift, f.rows)
				}
				row := f.rows[i-1]
				if row.Outcome != test.outcome || row.Reason != test.reason || (row.DurationMs != nil) != test.timed ||
					len(row.Data) != 1 || row.Data["origin"] != "bot" {
					t.Fatal(row)
				}
				f.now = f.gift.NextAttemptAt
			}
			f.pass(0, false)
			if f.gift.Status != gifts.StatusDelivered || f.gift.GrantID != "grant" || f.reads != 0 || (test.noToken && f.sends != 0) {
				t.Fatal(f.gift)
			}
		})
	}
}

func TestGiftRecipientChanged(t *testing.T) {
	f := newFixture(t)
	f.user.Accounts[1].ID = "other"
	f.pass(1, true)
	if f.gift.LastError != "Gift recipient account changed or disappeared" || f.gift.AnnouncementAttempts != 0 || len(f.rows) != 0 || f.sends != 0 {
		t.Fatal(f.gift)
	}
}

const grantPath = "/v1/benefit-grants/?customer_id=customer&limit=100&page=1&sorting=-created_at"

func awaitingGrant(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.gift.Status, f.gift.DeliveredAt, f.gift.GrantID = gifts.StatusDelivering, time.Time{}, ""
	owner := f.user.ID.Hex()
	metadata := `{"source":"dimabot_gift_fulfillment","gift_id":"gift","parent_order_id":"purchase"}`
	f.polar["/v1/checkouts/checkout"] = `{"id":"checkout","status":"succeeded","product_id":"free","customer_id":"customer",
		"customer_external_id":"` + owner + `","amount":0,"total_amount":0,"discount_amount":0,"currency":"usd","metadata":` + metadata + `}`
	f.polar["/v1/orders/?checkout_id=checkout&limit=2"] = `{"items":[{"id":"order","checkout_id":"checkout","status":"paid",
		"paid":true,"product_id":"free","customer_id":"customer","customer":{"id":"customer","external_id":"` + owner + `"},
		"refunded_amount":0,"discount_amount":0,"total_amount":0,"currency":"usd","metadata":` + metadata + `}]}`
	f.polar[grantPath] = `{"items":[{"id":"grant","order_id":"order","customer_id":"customer","benefit_id":"benefit",
		"is_granted":true,"granted_at":"2026-07-31T23:59:55Z","benefit":{"id":"benefit","type":"meter_credit",
		"properties":{"meter_id":"` + billing.MeterID + `","units":40000,"rollover":true}}}],"pagination":{"max_page":1}}`
	f.polar["/v1/customers/customer/state"] = `{"active_meters":[{"meter_id":"` + billing.MeterID + `","credited_units":40000,"consumed_units":90000,"balance":-50000}]}`
	return f
}

func TestGiftDeliveryRequiresPermanentGrantAndRefreshesDebtOnce(t *testing.T) {
	f := awaitingGrant(t)
	valid := f.polar[grantPath]
	f.polar[grantPath] = `{"items":[{"order_id":"order","customer_id":"customer","benefit_id":"benefit","is_granted":true}],"pagination":{"max_page":1}}`
	f.pass(1, true)
	if f.gift.LastError != "Gift grant permanent credit confirmation is missing" || f.invalidations != 0 || len(f.snapshots) != 0 || f.sends != 0 {
		t.Fatal(f.gift)
	}
	f.now = f.gift.NextAttemptAt
	f.polar[grantPath] = valid
	f.pass(1, false)
	if f.gift.Status != gifts.StatusDelivered || f.gift.DeliveredAt.IsZero() || f.gift.FulfillmentOrderID != "order" ||
		f.gift.GrantID != "grant" || f.gift.RecipientCustomerID != "customer" || f.invalidations != 1 || len(f.snapshots) != 1 ||
		f.snapshots[0].Balance != -50000 || f.snapshots[0].Status != "exhausted" || f.sends != 0 {
		t.Fatal(f.gift, f.snapshots)
	}
	f.now = f.gift.NextAttemptAt
	f.pass(1, false)
	f.now = f.gift.NextAttemptAt
	f.pass(0, false)
	if f.sends != 1 || f.reads != 7 || f.invalidations != 1 || len(f.snapshots) != 1 || f.gift.AnnouncementMessageID != "msg" {
		t.Fatal(f.gift)
	}
}

func TestRevokedGrantFailsOnceAndDefersDelivery(t *testing.T) {
	f := awaitingGrant(t)
	f.gift.Attempts = 1 // an earlier checkout creation failed
	valid := f.polar[grantPath]
	f.polar[grantPath] = strings.Replace(valid, `"is_granted":true`, `"is_granted":true,"is_revoked":true`, 1)

	// Run the shared --once loop around the real gift pass with offline stores.
	env := core.NewEnv([]string{"--once"})
	env.Vars, env.Clock = f.env.Vars, f
	defer env.Close(t.Context())
	err := core.Run(t.Context(), env, core.Spec{
		Name: "credit-gifts", Prefix: "credit_gifts", BatchMetric: "batch_items", OnFailure: core.Retry,
		Setup: func(context.Context) (core.Runtime, error) {
			return core.Runtime{Pass: func(ctx context.Context) (core.Outcome, error) {
				return Pass(ctx, f.proc)
			}, Delay: Delay}, nil
		},
	})
	g := &f.gift
	if !errors.Is(err, core.ErrPassFailed) || g.LastError != "Gift credit grant was revoked" || g.Attempts != 2 ||
		g.Status != gifts.StatusDelivering || g.FulfillmentOrderID != "order" || g.GrantID != "" || !g.DeliveredAt.IsZero() ||
		g.LeaseToken != "" || !g.LeaseUntil.IsZero() || !g.NextAttemptAt.Equal(f.now.Add(30*time.Second)) ||
		f.invalidations != 0 || len(f.snapshots) != 0 || f.sends != 0 {
		t.Fatal("revocation must fail the pass and record a retry without delivery")
	}
	f.pass(0, false)
	f.now = g.NextAttemptAt
	f.polar[grantPath] = valid
	f.pass(1, false)
	if g.Status != gifts.StatusDelivered || g.GrantID != "grant" || g.LastError != "" || g.Attempts != 2 ||
		!g.DeliveredAt.Equal(f.now) || f.invalidations != 1 || len(f.snapshots) != 1 || f.sends != 0 {
		t.Fatal("verified grant did not resume delivery exactly once")
	}
}

func TestGiftCustomerRelinkBlocksDelivery(t *testing.T) {
	f := awaitingGrant(t)
	f.user.CustomerID = "other"
	f.pass(1, true)
	if f.gift.LastError != "Gift recipient customer mapping changed" || f.gift.Status != gifts.StatusDelivering ||
		f.gift.GrantID != "" || f.reads != 3 || f.sends != 0 || f.invalidations != 0 || len(f.snapshots) != 0 {
		t.Fatal(f.gift)
	}
}
