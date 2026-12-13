package main

// Runs only in the disposable saas-ops growth environment.
// Each run works in its own schema and drops it afterwards.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func testStore(t *testing.T) (*pgStore, context.Context) {
	t.Helper()
	const dsn = "postgres://postgres@postgres:5432/observability_test?sslmode=disable"
	if os.Getenv("SAAS_TARGET") != "growth" || os.Getenv("DATABASE_URL") != dsn {
		t.Skip("requires disposable saas-ops postgres")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)

	schema := fmt.Sprintf("growth_test_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %s", safeErr(err))
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(context.Background())
	})

	cfg, err := poolConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	s := &pgStore{}
	if err := s.connect(ctx, cfg, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s, ctx
}

type evb struct {
	now time.Time
	n   int
}

func (b *evb) id() string { b.n++; return fmt.Sprintf("%032x", b.n) }

func (b *evb) at(d time.Duration) string { return b.now.Add(d).Format(time.RFC3339Nano) }

func (b *evb) visit(anon byte, source string, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"visit","anon_ref":%q,"source":%q}`, b.id(), b.at(d), ref(anon), source)
}

func (b *evb) signup(creator byte, anon byte, d time.Duration) string {
	extra := ""
	if anon != 0 {
		extra = fmt.Sprintf(`,"anon_ref":%q`, ref(anon))
	}
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"signup","creator_ref":%q%s}`, b.id(), b.at(d), ref(creator), extra)
}

func (b *evb) link(anon, creator byte, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"link","anon_ref":%q,"creator_ref":%q}`, b.id(), b.at(d), ref(anon), ref(creator))
}

func (b *evb) module(platform string, channel byte, scope, module string, creator byte, d time.Duration) string {
	extra := ""
	if creator != 0 {
		extra = fmt.Sprintf(`,"creator_ref":%q`, ref(creator))
	}
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"module_used","platform":%q,"channel_ref":%q,"scope":%q,"module":%q%s}`,
		b.id(), b.at(d), platform, ref(channel), scope, module, extra)
}

func mustParse(t *testing.T, now time.Time, events ...string) []Event {
	t.Helper()
	evs, err := parseEvents(body(events...), now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return evs
}

func TestStoreIngestAndSummary(t *testing.T) {
	s, ctx := testStore(t)
	now := time.Now().UTC()
	b := &evb{now: now}
	h := time.Hour

	// Creator 1 signs up and uses three modules; its visits arrive later (out of order).
	batch1 := []string{
		b.signup('1', 'a', -20*h),
		b.link('b', '1', -19*h),
		b.module("twitch", 'd', "authorized", "commands", '1', -10*h),
		b.module("twitch", 'd', "authorized", "tts", '1', -9*h),
		b.module("twitch", 'd', "authorized", "alerts", '1', -8*h),
		b.module("twitch", 'd', "authorized", "alerts", '1', -7*h),
		b.signup('2', 0, -10*h), // no anon: unattributed
		b.module("kick", 'e', "ecosystem", "overlays", 0, -2*h),
	}
	res, err := s.ingest(ctx, mustParse(t, now, batch1...))
	if err != nil || res.Accepted != len(batch1) || res.Deduplicated != 0 {
		t.Fatalf("batch1: %+v %v", res, err)
	}
	batch2 := []string{
		b.visit('a', "referral", -72*h),
		b.visit('b', "direct", -48*h),
		b.visit('c', "direct", -120*h),
	}
	if res, err := s.ingest(ctx, mustParse(t, now, batch2...)); err != nil || res.Accepted != 3 {
		t.Fatalf("batch2: %+v %v", res, err)
	}

	// Exact resend is deduplicated.
	res, err = s.ingest(ctx, mustParse(t, now, batch1...))
	if err != nil || res.Accepted != 0 || res.Deduplicated != len(batch1) {
		t.Fatalf("resend: %+v %v", res, err)
	}

	sum, err := s.summary(ctx, 30, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, got, want int64) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %d, want %d", name, got, want)
		}
	}
	check("visitors", sum.Visitors, 3)
	check("signups", sum.Signups, 2)
	check("active_creators", sum.ActiveCreators, 1)
	check("active_channels", sum.ActiveChannels, 2)
	check("authorized_channels", sum.AuthorizedChannels, 1)
	check("ecosystem_channels", sum.EcosystemChannels, 1)
	check("creators_3plus", sum.Creators3Plus, 1)
	check("modules.commands", sum.Modules["commands"], 1)
	check("modules.alerts", sum.Modules["alerts"], 1)
	check("modules.overlays", sum.Modules["overlays"], 1)
	check("modules.ai", sum.Modules["ai"], 0)
	check("attributed", sum.Attribution.AttributedSignups, 1)
	check("unattributed", sum.Attribution.UnattributedSignups, 1)
	check("funnel.visit", sum.Funnel[0].Count, 3)
	check("funnel.signup", sum.Funnel[1].Count, 1)
	check("funnel.activity", sum.Funnel[2].Count, 1)
	check("samples.events", sum.Samples.Events, 11)
	check("samples.module_activity_total", sum.Samples.ModuleActivityTotal, 5)
	for _, r := range sum.Acquisition {
		switch r.Source {
		case "referral": // first touch: anon a at -72h, before anon b's visit
			if r.Visitors != 1 || r.Signups != 1 || r.Activated != 1 {
				t.Errorf("referral row %+v", r)
			}
		case "direct":
			if r.Visitors != 2 || r.Signups != 0 {
				t.Errorf("direct row %+v", r)
			}
		}
	}

	// Window: 1 day keeps the signups but loses the visits, so no attribution.
	sum, err = s.summary(ctx, 1, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	check("1d visitors", sum.Visitors, 0)
	check("1d signups", sum.Signups, 2)
	check("1d unattributed", sum.Attribution.UnattributedSignups, 2)
}

func TestStoreConflictsAreAllOrNone(t *testing.T) {
	s, ctx := testStore(t)
	now := time.Now().UTC()
	b := &evb{now: now}
	h := time.Hour

	if _, err := s.ingest(ctx, mustParse(t, now, b.signup('1', 'a', -5*h))); err != nil {
		t.Fatal(err)
	}

	// anon a already belongs to creator 1: linking it to creator 2 conflicts,
	// and the valid visit in the same batch is not stored.
	visit := b.visit('9', "direct", -h)
	_, err := s.ingest(ctx, mustParse(t, now, visit, b.link('a', '2', -h)))
	var ce *conflictError
	if !errors.As(err, &ce) || ce.Index != 1 {
		t.Fatalf("want link conflict at index 1, got %v", err)
	}
	if res, err := s.ingest(ctx, mustParse(t, now, visit)); err != nil || res.Accepted != 1 {
		t.Fatalf("visit from the failed batch must not have been stored: %+v %v", res, err)
	}

	// Signup re-asserting the same link is fine; a creator may own many anons.
	if res, err := s.ingest(ctx, mustParse(t, now, b.link('a', '1', -h), b.link('f', '1', -h))); err != nil || res.Accepted != 2 {
		t.Fatalf("same-creator links: %+v %v", res, err)
	}

	// Conflicting links inside one batch.
	_, err = s.ingest(ctx, mustParse(t, now, b.link('8', '1', -h), b.link('8', '2', -h)))
	if !errors.As(err, &ce) || ce.Index != 1 {
		t.Fatalf("want in-batch link conflict, got %v", err)
	}

	// event_id reused with different content.
	orig := b.visit('7', "search", -h)
	if _, err := s.ingest(ctx, mustParse(t, now, orig)); err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(orig, `"search"`, `"social"`, 1)
	if _, err := s.ingest(ctx, mustParse(t, now, changed)); !errors.As(err, &ce) {
		t.Fatalf("want event_id conflict, got %v", err)
	}

	// Duplicate inside one new batch: one accepted, one deduplicated.
	dup := b.visit('6', "email", -h)
	if res, err := s.ingest(ctx, mustParse(t, now, dup, dup)); err != nil || res.Accepted != 1 || res.Deduplicated != 1 {
		t.Fatalf("in-batch duplicate: %+v %v", res, err)
	}
}

func TestStoreCleanupAndSchemaRerun(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	old := historyStart(time.Now()).Add(-24 * time.Hour)
	if _, err := pool.Exec(ctx, `INSERT INTO growth_events (event_id, type, occurred_at, fingerprint, anon_ref, source)
        VALUES ($1, 'visit', $2, $3, $4, 'direct')`, eid(1), old, make([]byte, 32), ref('a')); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO growth_identity_links (anon_ref, creator_ref, linked_at) VALUES ($1, $2, $3)`,
		ref('a'), ref('1'), old); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	b := &evb{now: now, n: 100}
	if _, err := s.ingest(ctx, mustParse(t, now, b.visit('b', "direct", -time.Hour))); err != nil {
		t.Fatal(err)
	}
	n, err := s.cleanup(ctx, time.Now())
	if err != nil || n != 2 {
		t.Fatalf("cleanup deleted %d (%v), want 2", n, err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_events`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("rows left %d (%v), want 1", left, err)
	}
	if err := applySchema(ctx, pool); err != nil {
		t.Fatalf("schema must be re-runnable: %v", err)
	}
	if err := s.ready(ctx); err != nil {
		t.Fatal(err)
	}
}
