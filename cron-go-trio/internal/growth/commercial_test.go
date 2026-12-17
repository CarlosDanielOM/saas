package growth

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
)

func usageRow(id string) M {
	return M{"_id": oid(id), "occurredAt": epoch, "entryId": "source-" + id, "channelID": "private-channel", "customerId": "private-customer", "entryKind": "usage", "credits": 1.5, "category": "ai_chat"}
}

func TestCommercialProjections(t *testing.T) {
	r := usageRow(idAt(epoch))
	r["costUsd"] = 0.00041
	p := projectUsage(r, epoch)
	if p.draft["cost_nanos"] != int64(410000) || p.draft["credits"] != int64(2) || p.draft["feature"] != "ai" {
		t.Fatal(p)
	}
	body, err := p.finalize(testKey, owner{"owner", "unknown"})
	if err != nil || strings.Contains(body, "private") || !strings.Contains(body, mac(testKey, "creator", "owner")) {
		t.Fatal("commercial wire privacy", err)
	}
	delete(r, "costUsd")
	r["operation"] = "contextual_moderation"
	if d := projectUsage(r, epoch).draft; d["cost_nanos"] != nil || d["feature"] != "moderation" {
		t.Fatal(d)
	}
	r["model"] = "kokoro-82m/self-hosted"
	if projectUsage(r, epoch).draft["cost_nanos"] != int64(0) {
		t.Fatal("lost known zero")
	}
	r["credits"], r["adjustmentType"] = -3.5, "purchased_pack"
	if d := projectUsage(r, epoch).draft; d["type"] != "grant" || d["credits"] != int64(3) || d["kind"] != "pack" {
		t.Fatal(d)
	}
	r["entryKind"], r["credits"] = "adjustment", 2
	if projectUsage(r, epoch).draft["type"] != "debit" {
		t.Fatal("debit")
	}
	if projectUsage(r, epoch.Add(time.Second)).skip != "pre_cutoff" {
		t.Fatal("backfill")
	}
	r["channelID"] = "698614112"
	if projectUsage(r, epoch).skip != "bot" {
		t.Fatal("bot receipt")
	}

	payload := M{"orderId": "注文", "productId": "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134", "paid": true, "totalAmount": 1500, "currency": "usd", "customerId": "cust", "cadence": "month", "subscriptionId": "sub"}
	row := M{"type": "billing.order.paid", "eventKey": "webhook", "subject": M{"provider": "polar", "kind": "customer", "id": "cust"}, "occurredAt": epoch, "payload": payload}
	p = projectPolar(row, epoch)
	if p.draft["type"] != "subscription_paid" || p.draft["amount_cents"] != int64(1500) || p.draft["cadence"] != "monthly" {
		t.Fatal(p)
	}
	first, err := p.finalize(testKey, owner{"owner", "free"})
	if err != nil || !strings.Contains(first, `"plan":"premium"`) || !strings.Contains(first, mac(testKey, "commercial/subscription", "polar", "sub")) {
		t.Fatal(err, first)
	}
	row["eventKey"] = "second"
	second, err := projectPolar(row, epoch).finalize(testKey, owner{"owner", "pro"})
	if err != nil || second != first {
		t.Fatal("same payment counted twice")
	}
	payload["productId"] = "6e0c530d-affc-44be-a51b-e11453ef1fa7"
	payload["currency"] = "EUR"
	if d := projectPolar(row, epoch).draft; d["type"] != "pack_paid" || d["amount_cents"] != nil {
		t.Fatal("gift purchase", d)
	}
	payload["productId"] = "f14a61f4-a572-4c05-bf4e-1b013d0dc77a"
	if projectPolar(row, epoch).skip != "ignored" {
		t.Fatal("gift fulfillment counted")
	}
	row["type"] = "provider.polar.subscription.canceled"
	sub := M{"id": "sub", "customer": M{"id": "cust"}, "status": "canceled", "recurringInterval": "year", "productId": "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc", "endsAt": epoch.Add(time.Hour)}
	row["payload"] = M{"providerData": sub}
	if d := projectPolar(row, epoch).draft; d["status"] != "canceling" || d["cadence"] != "yearly" {
		t.Fatal(d)
	}
	sub["endedAt"] = epoch.Add(time.Minute)
	if projectPolar(row, epoch).draft["status"] != "ended" {
		t.Fatal("end tolerance")
	}
	sub["recurringIntervalCount"] = 2
	if projectPolar(row, epoch).skip != "ignored" {
		t.Fatal("multi-period")
	}
}

func TestOwnerRefusals(t *testing.T) {
	k := ownerKey{channel: "1", customer: "c"}
	a := M{"type": "twitch", "id": "1", "account_role": "bot"}
	u := M{"_id": "owner", "accounts": []M{a}, "polar_sh_customer_id": "c", "plan_tier": "pro"}
	if resolveOwner(k, []M{u}).id != "" {
		t.Fatal("bot")
	}
	a["account_role"] = "broadcaster"
	if resolveOwner(k, []M{u}).id != "owner" || resolveOwner(k, []M{u, u}).id != "" {
		t.Fatal("unique channel ownership")
	}
	k = ownerKey{customer: "c", pinned: "other"}
	if resolveOwner(k, []M{u, M{"_id": "other"}}).id != "" {
		t.Fatal("conflicting pinned owner")
	}
	if resolveOwner(k, []M{M{"_id": "other"}}).id != "other" {
		t.Fatal("unlinked pinned owner")
	}
}

type quiet struct{}

func (quiet) Info(string, core.Fields) {}

func (quiet) Warn(string, core.Fields) {}

func (quiet) Error(string, core.Fields) {}

type fakeStore struct {
	states        map[string]state
	rows          []M
	totals        totals
	race, blocked bool
}

func (m *fakeStore) open(_ context.Context, source string, start time.Time) (state, error) {
	if _, ok := m.states[source]; !ok {
		m.states[source] = state{idAt(start), idAt(start), start}
	}
	return m.states[source], nil
}

func (m *fakeStore) read(_ context.Context, source, after, before string, idsOnly bool, byID []string) ([]M, error) {
	var rows []M
	if source == "usage" {
		for _, r := range m.rows {
			id := idString(r["_id"])
			if id > after && id < before && (byID == nil || slices.Contains(byID, id)) {
				if idsOnly {
					rows = append(rows, M{"_id": r["_id"]})
				} else {
					rows = append(rows, r)
				}
			}
		}
	}
	return rows, nil
}

func (m *fakeStore) resolve(_ context.Context, keys map[ownerKey]bool) (map[ownerKey]owner, error) {
	users := map[ownerKey]owner{}
	for k := range keys {
		users[k] = owner{"owner", "premium"}
	}
	return users, nil
}

func (m *fakeStore) veto(_ context.Context, refs map[string]bool) (map[string]bool, error) {
	if m.blocked {
		return refs, nil
	}
	return nil, nil
}

func (m *fakeStore) advance(_ context.Context, source, lane, from, to string, counts totals) (bool, error) {
	s := m.states[source]
	v := &s.Cursor
	if lane == "trail" {
		v = &s.Trail
	}
	if m.race || *v != from {
		return false, nil
	}
	*v = to
	m.states[source] = s
	for k, n := range counts {
		m.totals[k] += n
	}
	return true, nil
}

func (*fakeStore) note(context.Context, string, totals, M) error { return nil }

func (*fakeStore) scanned(context.Context, string, time.Time, time.Time) error { return nil }

func newSync(m *fakeStore, now *time.Time, send sender) *commercialSync {
	return &commercialSync{store: m, started: epoch.Add(-time.Hour), key: testKey, stopping: context.Background(), now: func() time.Time { return *now }, log: quiet{}, deliver: send, lanes: map[string]*lane{}}
}

func TestCommercialRetryReplayAndLateArrival(t *testing.T) {
	a, b, c := idAt(epoch), idAt(epoch.Add(time.Second)), idAt(epoch.Add(2*time.Second))
	m := &fakeStore{states: map[string]state{}, rows: []M{usageRow(a), usageRow(c)}, totals: totals{}}
	now := epoch.Add(2 * time.Minute)
	s := newSync(m, &now, func(context.Context, []string) reply { return reply{kind: "retry", code: "network"} })
	o, halted, err := s.pass(t.Context())
	if err != nil || !o.Failed || halted || m.states["usage"].Cursor >= a || commercialDelay(&o, halted, s.failures) != 5*time.Second {
		t.Fatal("advanced past retry", o, err)
	}
	s.deliver = func(context.Context, []string) reply { return reply{kind: "halt", code: "unauthorized"} }
	o, halted, err = s.pass(t.Context())
	if err != nil || !o.Failed || !halted || commercialDelay(&o, halted, s.failures) != 5*time.Minute {
		t.Fatal("missing halt")
	}
	var first string
	s.deliver = func(_ context.Context, bodies []string) reply {
		first = bodies[0]
		return reply{kind: "ok", accepted: len(bodies)}
	}
	o, _, err = s.pass(t.Context())
	if err != nil || o.Events != 2 || m.states["usage"].Cursor != c || s.failures != 0 || m.totals["accepted"] != 2 {
		t.Fatal("recovery", o, err)
	}
	now = now.Add(6 * time.Minute)
	m.rows = []M{usageRow(a), usageRow(b), usageRow(c)}
	// A fresh process forgets the first row. Its stable event ID lets the engine deduplicate it.
	s = newSync(m, &now, func(_ context.Context, bodies []string) reply {
		if len(bodies) != 2 || bodies[0] != first || bodies[1] == first {
			t.Fatal("replay identity or missing late row")
		}
		return reply{kind: "ok", accepted: 1, duplicates: 1}
	})
	o, _, err = s.pass(t.Context())
	if err != nil || o.Events != 2 || m.states["usage"].Trail != c || m.totals["deduplicated"] != 1 {
		t.Fatal("trail", o, err)
	}
	o, _, err = s.pass(t.Context())
	if err != nil || o.Events != 0 {
		t.Fatal("repeated trail", o, err)
	}
}

func TestCommercialVetoRaceAndRefusal(t *testing.T) {
	a := idAt(epoch)
	now := epoch.Add(2 * time.Minute)
	m := &fakeStore{states: map[string]state{}, rows: []M{usageRow(a)}, totals: totals{}, blocked: true, race: true}
	s := newSync(m, &now, func(context.Context, []string) reply { t.Fatal("sent vetoed event"); return reply{} })
	o, _, err := s.pass(t.Context())
	if err != nil || !o.Failed || s.failures != 0 || s.lanes["usage"] != nil {
		t.Fatal("cursor race", o, err)
	}
	m.race = false
	o, _, err = s.pass(t.Context())
	if err != nil || o.Failed || m.totals["skip_vetoed"] != 1 {
		t.Fatal("veto", o, err)
	}
	p := scan{commercialSync: s, ctx: t.Context(), deadline: now.Add(time.Minute)}
	s.deliver = func(_ context.Context, b []string) reply {
		if slices.Contains(b, "bad") {
			return reply{kind: "rejected", status: 409}
		}
		if slices.Contains(b, "later") {
			return reply{kind: "retry", code: "bad_ack"}
		}
		return reply{kind: "ok", accepted: len(b)}
	}
	counts := totals{}
	n := p.deliverItems([]item{{body: "ok"}, {body: "bad"}, {body: "later"}, {skip: "ignored"}}, counts)
	if n != 2 || counts["rejected"] != 1 || counts["accepted"] != 1 || counts["skip_ignored"] != 0 || p.stop != "retry" {
		t.Fatal("noncontiguous resolution", n, counts)
	}
}
