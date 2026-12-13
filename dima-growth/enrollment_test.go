package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func (b *evb) start(anon byte, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"registration_started","anon_ref":%q}`, b.id(), b.at(d), ref(anon))
}

func (b *evb) authorize(creator byte, platform string, channel byte, role string, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"account_authorized","creator_ref":%q,"platform":%q,"channel_ref":%q,"account_role":%q}`,
		b.id(), b.at(d), ref(creator), platform, ref(channel), role)
}

func (b *evb) configure(creator byte, platform string, channel byte, module string, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"feature_configured","creator_ref":%q,"platform":%q,"channel_ref":%q,"module":%q}`,
		b.id(), b.at(d), ref(creator), platform, ref(channel), module)
}

func (b *evb) dashboard(creator byte, d time.Duration) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"dashboard_return","creator_ref":%q}`, b.id(), b.at(d), ref(creator))
}

func TestEnrollmentContract(t *testing.T) {
	b := evb{now: testNow}
	start := b.start('a', 0)
	account := b.authorize('1', "twitch", 'c', "broadcaster", 0)
	bot := strings.Replace(account, "broadcaster", "bot", 1)
	save := b.configure('1', "kick", 'd', "commands", 0)
	dashboard := b.dashboard('1', 0)
	events := mustParse(t, testNow, start, account, bot, save, dashboard)
	if events[1].fingerprint == events[2].fingerprint || events[2].AccountRole != "bot" {
		t.Fatal("account role missing from fingerprint or parsed event")
	}
	for i, raw := range []string{
		strings.Replace(start, "anon_ref", "creator_ref", 1),
		strings.Replace(account, `,"account_role":"broadcaster"`, "", 1),
		strings.Replace(account, "broadcaster", "Broadcaster", 1),
		strings.Replace(account, "broadcaster", "owner", 1),
		strings.Replace(account, "twitch", "youtube", 1),
		strings.Replace(account, ref('c'), "raw", 1),
		strings.Replace(account, "channel_ref", "anon_ref", 1),
		strings.Replace(account, "creator_ref", "anon_ref", 1),
		strings.Replace(account, `"broadcaster"`, `"bot","account_role":"bot"`, 1),
		strings.Replace(save, "commands", "other", 1),
		strings.Replace(save, `,"module":"commands"`, "", 1),
		strings.Replace(save, "channel_ref", "stream_ref", 1),
		strings.Replace(save, "platform", "scope", 1),
		strings.Replace(dashboard, "creator_ref", "anon_ref", 1),
		strings.TrimSuffix(dashboard, "}") + `,"platform":"kick"}`,
		strings.TrimSuffix(save, "}") + `,"account_role":"bot"}`,
		visitJSON(99, `,"account_role":"broadcaster"`),
	} {
		if _, err := parseEvents(body(raw), testNow); err == nil {
			t.Errorf("accepted invalid enrollment input %d", i)
		}
	}

	store := &fakeStore{}
	server := newServer(config{IngestKey: testIngestKey, ReadKey: testReadKey, ProductKey: ref('a'), BusinessKey: ref('b')}, store)
	server.now = func() time.Time { return testNow }
	h := server.routes()
	payload := body(start, account, save, dashboard, b.signup('1', 'a', 0))
	for _, tc := range []struct {
		path, key string
		code      int
	}{
		{"/v1/product-events", ref('a'), 400},
		{"/v1/business-events", ref('b'), 400},
		{"/v1/events", ref('a'), 401},
		{"/v1/events", testIngestKey, 200},
	} {
		w := do(h, "POST", tc.path, "Bearer "+tc.key, "application/json", payload)
		if w.Code != tc.code {
			t.Errorf("%s returned %d, want %d", tc.path, w.Code, tc.code)
		}
	}
	if len(store.got) != 5 {
		t.Fatal("runtime batch did not reach store")
	}
}

func TestStoreEnrollmentFunnel(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	const day = 24 * time.Hour
	events := mustParse(t, testNow,
		b.signup('1', 'a', -31*day),
		b.signup('1', 0, -day), // repeat must not reset retention
		b.signup('2', 0, -32*day),
		b.signup('3', 'b', -8*day),
		b.signup('4', 0, -7*day-time.Hour),
		b.signup('5', 0, -61*day), b.signup('5', 0, -day),
		b.visit('a', "direct", -40*day), b.start('a', -39*day), b.start('a', -38*day),
		b.start('b', -7*day), b.visit('b', "search", -6*day), b.start('c', -day),

		// Delivery order is irrelevant. Count one creator with multiple accounts
		// per platform and multiple saves, executions and reauthorizations.
		b.module("twitch", 'a', "authorized", "commands", '1', -27*day),
		b.module("twitch", 'a', "authorized", "commands", '1', -26*day),
		b.configure('1', "twitch", 'a', "commands", -31*day+time.Hour), // setup before joining chat
		b.configure('1', "twitch", 'a', "commands", -25*day),
		b.authorize('1', "twitch", 'a', "broadcaster", -30*day),
		b.authorize('1', "twitch", 'a', "broadcaster", -day),
		b.authorize('1', "twitch", 'b', "broadcaster", -30*day),
		b.authorize('1', "kick", 'a', "broadcaster", -30*day),
		b.authorize('1', "kick", 'b', "broadcaster", -30*day),
		b.authorize('1', "twitch", 'c', "bot", -30*day),

		b.authorize('2', "twitch", 'd', "broadcaster", -30*day),
		b.configure('2', "twitch", 'd', "commands", -27*day),
		b.module("twitch", 'd', "authorized", "commands", '2', -28*day), // before save
		b.module("twitch", 'd', "authorized", "tts", '2', -26*day),
		b.module("twitch", 'd', "ecosystem", "commands", '2', -26*day),
		b.module("kick", 'd', "authorized", "commands", '2', -26*day),
		b.module("twitch", 'e', "authorized", "commands", '2', -26*day),
		b.authorize('3', "kick", 'f', "bot", -7*day),
		b.configure('3', "kick", 'f', "commands", -6*day),
		b.module("kick", 'f', "authorized", "commands", '3', -day),
		b.authorize('4', "twitch", 'f', "broadcaster", -9*day), // before signup
		b.authorize('5', "kick", 'e', "broadcaster", -day),     // older cohort

		b.dashboard('1', -24*day), b.dashboard('1', -24*day+time.Hour),
		b.dashboard('1', -time.Microsecond),               // last instant of D30
		b.dashboard('2', -24*day), b.dashboard('2', -day), // exclusive upper bounds
		b.dashboard('3', -day-time.Microsecond), // just before D7
		b.dashboard('4', 0),                     // incomplete D7
	)
	if res, err := s.ingest(ctx, events); err != nil || res.Accepted != len(events) {
		t.Fatalf("mixed batch: %+v %v", res, err)
	}
	if res, err := s.ingest(ctx, events); err != nil || res.Deduplicated != len(events) {
		t.Fatalf("mixed replay: %+v %v", res, err)
	}
	if err := applySchema(ctx, s.pool.Load()); err != nil {
		t.Fatal(err)
	}
	sum, err := s.summary(ctx, 60, testNow)
	if err != nil {
		t.Fatal(err)
	}
	e := sum.Enrollment
	if e.Visitors != 2 || e.RegistrationStarts != 3 || e.VisitorsStarted != 1 || e.Signups != 4 ||
		e.SignupsAfterStart != 1 || sum.Signups != 4 || sum.Attribution.AttributedSignups != 1 {
		t.Errorf("acquisition %+v, attribution %+v", e, sum.Attribution)
	}
	if e.AuthorizedCreators != 2 || e.Broadcasters.Twitch != (platformCounts{Accounts: 3, Creators: 2}) ||
		e.Broadcasters.Kick != (platformCounts{Accounts: 2, Creators: 1}) ||
		e.FirstConfigurationCreators != 2 || e.FirstExecutionCreators != 1 {
		t.Errorf("unexpected milestones %+v", e)
	}
	if w := e.D7; w.FromHourInclusive != 168 || w.ToHourExclusive != 192 || w.Eligible != 3 ||
		w.Returned != 1 || w.Incomplete != 1 || w.Rate == nil || *w.Rate != 0.3333 {
		t.Errorf("D7 %+v", w)
	}
	if w := e.D30; w.FromHourInclusive != 720 || w.ToHourExclusive != 744 || w.Eligible != 2 ||
		w.Returned != 1 || w.Incomplete != 2 || w.Rate == nil || *w.Rate != 0.5 {
		t.Errorf("D30 %+v", w)
	}
	short, err := s.summary(ctx, 8, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if e := short.Enrollment; e.Signups != 2 || e.AuthorizedCreators != 0 || e.D7.Eligible != 1 ||
		e.D7.Rate == nil || *e.D7.Rate != 0 || e.D30.Incomplete != 2 || e.D30.Rate != nil {
		t.Fatalf("short cohort %+v", e)
	}
}

func TestStoreEnrollmentConflicts(t *testing.T) {
	s, ctx := testStore(t)
	b := evb{now: testNow}
	account := b.authorize('1', "twitch", 'c', "broadcaster", 0)
	visit := b.visit('a', "search", 0)
	events := mustParse(t, testNow, account, account, visit, visit)
	if res, err := s.ingest(ctx, events); err != nil || res.Accepted != 2 || res.Deduplicated != 2 {
		t.Fatalf("duplicates in mixed batch: %+v %v", res, err)
	}
	for i, raw := range []string{
		strings.Replace(account, "broadcaster", "bot", 1),
		strings.Replace(visit, events[2].ID, events[0].ID, 1),
		strings.Replace(account, events[0].ID, events[2].ID, 1),
	} {
		start := b.start('d', 0)
		_, err := s.ingest(ctx, mustParse(t, testNow, start, raw))
		var conflict *conflictError
		if !errors.As(err, &conflict) || conflict.Index != 1 {
			t.Fatalf("conflict %d: %v", i, err)
		}
		if res, err := s.ingest(ctx, mustParse(t, testNow, start)); err != nil || res.Accepted != 1 {
			t.Fatalf("conflict %d failed to roll back batch: %+v %v", i, res, err)
		}
	}
	// A concurrent cross-table claim must have exactly one winner.
	pair := mustParse(t, testNow, b.dashboard('1', 0), b.visit('b', "direct", 0))
	pair[1].ID = pair[0].ID
	results := make(chan error, 2)
	for i := range pair {
		go func() {
			_, err := s.ingest(ctx, pair[i:i+1])
			results <- err
		}()
	}
	a, c := <-results, <-results
	var conflict *conflictError
	if !(a == nil && errors.As(c, &conflict) || c == nil && errors.As(a, &conflict)) {
		t.Fatalf("concurrent ID claims: %v %v", a, c)
	}
}

func TestStoreEnrollmentPrivacyAndCleanup(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	creator := ref('1')
	p, err := setPreferences(ctx, pool, creator, preferences{Analytics: true, Wrapped: true, Personalization: true, Same: true, Cross: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	b := evb{now: now}
	events := mustParse(t, now,
		b.start('a', 0), b.start('b', 0), b.signup('1', 'a', 0), b.link('b', '1', 0),
		b.authorize('1', "kick", 'd', "broadcaster", 0), b.authorize('1', "kick", 'c', "bot", 0),
		b.configure('1', "kick", 'd', "commands", 0), b.dashboard('1', 0))
	other := mustParse(t, now, b.start('c', 0), b.dashboard('2', 0))
	if _, err := s.ingest(ctx, append(events, other...)); err != nil {
		t.Fatal(err)
	}
	checkRows := func(want int) {
		t.Helper()
		var rows, signals, products, wrap int
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM growth_enrollment_events),
 (SELECT count(*) FROM growth_signals),(SELECT count(*) FROM growth_product_events),
 (SELECT count(*) FROM growth_wrap_daily)`).Scan(&rows, &signals, &products, &wrap)
		if err != nil || rows != want || signals != 0 || products != 0 || wrap != 0 {
			t.Fatalf("rows %d want %d, signals %d products %d wrap %d err %v", rows, want, signals, products, wrap, err)
		}
	}
	checkRows(8)
	report, err := provenance(ctx, pool, events[4].ID, false, now)
	if err != nil || report.OfferRule != "runtime_excluded" || len(report.Fields) != 3 {
		t.Fatalf("enrollment provenance %+v %v", report, err)
	}
	for _, k := range []string{"type", "platform", "account_role"} {
		if uses := report.Fields[k].Uses; len(uses) != 1 || uses[0] != "product_analytics" {
			t.Errorf("unexpected uses for %s: %v", k, uses)
		}
	}
	blocked := func() {
		t.Helper()
		for _, e := range events {
			_, err := s.ingest(ctx, []Event{e})
			var conflict *conflictError
			if !errors.As(err, &conflict) || conflict.Reason != "identity unavailable" {
				t.Fatalf("accepted blocked %s or wrong error: %v", e.Type, err)
			}
			if _, err := provenance(ctx, pool, e.ID, false, now); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("expected hidden provenance for %s: %v", e.Type, err)
			}
		}
		sum, err := s.summary(ctx, 30, now)
		if err != nil {
			t.Fatal(err)
		}
		if e := sum.Enrollment; e.RegistrationStarts != 1 || e.Signups != 0 || e.AuthorizedCreators != 0 ||
			e.FirstConfigurationCreators != 0 || e.D7.Rate != nil {
			t.Fatalf("blocked enrollment counted %+v", e)
		}
	}
	if _, err := setPreferences(ctx, pool, creator, preferences{Version: p.Version}); err != nil {
		t.Fatal(err)
	}
	blocked()
	checkRows(8)
	if err := s.erase(ctx, creator); err != nil {
		t.Fatal(err)
	}
	blocked()
	checkRows(2)
	if _, err := s.cleanup(ctx, now.AddDate(6, 0, 0)); err != nil {
		t.Fatal(err)
	}
	checkRows(0)
}
