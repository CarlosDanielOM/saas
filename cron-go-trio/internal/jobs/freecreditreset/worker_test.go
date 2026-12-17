package freecreditreset

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/freereset"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type fixture struct {
	core.RealClock
	now                                                       time.Time
	u                                                         user
	grants                                                    []billing.Grant
	reads, invalidated, claims                                int
	failGrant, failComplete, lockLost, tierChanged, claimLost bool
	consumed                                                  float64
}

func setup() *fixture {
	anchor := time.Date(2024, 1, 31, 9, 10, 0, 0, time.UTC)
	return &fixture{
		now: time.Date(2024, 3, 31, 9, 12, 0, 0, time.UTC), consumed: 1234,
		u: user{ID: bson.NewObjectID(), Customer: "customer", Tier: billing.Free, Created: anchor,
			Accounts: []account{{Type: "kick", ID: "kick"}, {Type: "twitch", ID: "42"}},
			Previous: &freereset.Record{PeriodStart: anchor, Status: "completed"}},
	}
}
func (f *fixture) Now() time.Time { return f.now }
func (f *fixture) list(context.Context, *bson.ObjectID, int, time.Time) ([]user, error) {
	return []user{f.u}, nil
}
func (f *fixture) claim(_ context.Context, _ user, r freereset.Record) (bool, error) {
	f.claims++
	if f.claimLost {
		return false, nil
	}
	f.u.Previous = &r
	return true, nil
}
func (f *fixture) eligible(_ context.Context, u user, id string) (bool, error) {
	return !f.tierChanged && u.Customer == f.u.Customer && id == f.u.Previous.ExternalID && f.u.Previous.Status == "pending", nil
}
func (f *fixture) complete(_ context.Context, _ user, id string, zero bool, at time.Time) (bool, error) {
	if f.failComplete || id != f.u.Previous.ExternalID || zero != (f.u.Previous.Credits == 0) {
		return false, nil
	}
	f.u.Previous.CompletedAt = &at
	f.u.Previous.Status = "completed"
	return true, nil
}
func (f *fixture) Get(_ context.Context, path string, out any) error {
	f.reads++
	if path != "/v1/customers/customer/state" {
		return fmt.Errorf("unexpected request %s", path)
	}
	return json.Unmarshal([]byte(fmt.Sprintf(`{"id":"customer","active_subscriptions":[],"active_meters":[{"meter_id":%q,"consumed_units":%g,"credited_units":0,"created_at":"2024-01-31T09:10:00Z"}]}`, billing.MeterID, f.consumed)), out)
}
func (f *fixture) GrantCredits(_ context.Context, g billing.Grant) error {
	f.grants = append(f.grants, g)
	if f.failGrant {
		return errors.New("offline")
	}
	return nil
}
func (f *fixture) InvalidateCredits(_ context.Context, id string) error {
	if id != "42" {
		return errors.New("wrong channel")
	}
	f.invalidated++
	return nil
}
func (f *fixture) run(t *testing.T) (string, error) {
	s := scanner{&core.Env{Clock: f}, f, f, func(context.Context) bool { return !f.lockLost }}
	return s.process(t.Context(), f.u)
}

func TestPendingRetriesUseOriginalGrant(t *testing.T) {
	f := setup()
	f.failGrant = true
	if _, err := f.run(t); !errors.Is(err, errGrant) || f.u.Previous.Status != "pending" || f.invalidated != 0 {
		t.Fatal(err, f.u.Previous)
	}
	f.failGrant, f.failComplete = false, true
	f.now = f.now.AddDate(0, 2, 0)
	if _, err := f.run(t); !errors.Is(err, errComplete) || f.invalidated != 0 {
		t.Fatal(err)
	}
	f.failComplete = false
	if status, err := f.run(t); err != nil || status != "granted" || f.invalidated != 1 || f.reads != 1 || f.claims != 1 || len(f.grants) != 3 {
		t.Fatal(status, err, f)
	}
	want := billing.Grant{CustomerID: "customer", ChannelID: "42", ExternalID: "free-credit-reset-" + f.u.ID.Hex() + "-2024-03-31",
		Reason: "free_monthly_credit_reset", Credits: 1234, Source: "free_credit_reset_worker", AdminLogin: "free-credit-reset-worker"}
	for _, g := range f.grants {
		if g != want {
			t.Fatal(g)
		}
	}
}

func TestTierLockAndSettleGuards(t *testing.T) {
	for name, change := range map[string]func(*fixture){
		"paid":         func(f *fixture) { f.u.Tier = billing.Premium },
		"tier changed": func(f *fixture) { f.tierChanged = true },
		"race":         func(f *fixture) { f.claimLost = true },
		"lock":         func(f *fixture) { f.lockLost = true },
		"settle":       func(f *fixture) { f.now = f.now.Add(-time.Millisecond) },
		"account":      func(f *fixture) { f.u.Accounts = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup()
			change(f)
			status, err := f.run(t)
			if f.lockLost {
				if !errors.Is(err, errLost) {
					t.Fatal(err)
				}
			} else if err != nil || status != "skipped" {
				t.Fatal(status, err)
			}
			if len(f.grants) != 0 || f.invalidated != 0 || (name == "settle" && f.reads != 0) {
				t.Fatal(f)
			}
		})
	}
}

func TestBaselineAndZero(t *testing.T) {
	f := setup()
	f.u.Previous = nil
	if s, err := f.run(t); err != nil || s != "initialized" || f.reads != 0 {
		t.Fatal(s, err)
	}
	if s, err := f.run(t); err != nil || s != "skipped" || f.reads != 0 {
		t.Fatal(s, err)
	}
	f.now = f.now.AddDate(0, 2, 0)
	f.consumed = 0
	if s, err := f.run(t); err != nil || s != "zero" || f.invalidated != 0 || len(f.grants) != 0 || f.u.Previous.Status != "completed" {
		t.Fatal(s, err)
	}
}

func TestDryRunNoConnections(t *testing.T) {
	var buf bytes.Buffer
	env := &core.Env{Args: []string{"--dry-run", "--once"}, Stdout: &buf, Vars: core.MapVars{
		"FREE_CREDIT_RESET_BATCH_SIZE": "2000", "FREE_CREDIT_RESET_LOCK_TTL_SECONDS": "30",
		"FREE_CREDIT_RESET_INTERVAL_MS": "100", "FREE_CREDIT_RESET_RUN_ON_START": "false",
	}}
	if err := Run(t.Context(), env); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Config config `json:"config"`
	}
	if err := json.Unmarshal(buf.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Config != (config{60000, 1000, "worker:free-credit-reset:lock", 60, false, true}) {
		t.Fatal(doc.Config)
	}
}
