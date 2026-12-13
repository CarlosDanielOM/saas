package main

import (
	"context"
	"sync"
	"testing"
	"time"
)

func exposeAt(t *testing.T, s *pgStore, ctx context.Context, name string, creator byte, variant string, at time.Time) (string, bool) {
	t.Helper()
	stored, ok, err := s.exposeExperiment(ctx, name, ref(creator), variant, at)
	if err != nil {
		t.Fatal(err)
	}
	return stored, ok
}

func exposureRows(t *testing.T, s *pgStore, ctx context.Context, creator byte) int {
	t.Helper()
	var n int
	if err := s.pool.Load().QueryRow(ctx, `SELECT count(*) FROM growth_experiment_exposures WHERE creator_ref=$1`, ref(creator)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func experimentArms(t *testing.T, s *pgStore, ctx context.Context, cfg experimentConfig, now time.Time) experimentSummary {
	t.Helper()
	out, err := s.experimentReport(ctx, cfg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Experiments) != 1 || len(out.Experiments[0].Arms) != 2 || out.Experiments[0].Arms[0].Variant != variantControl ||
		out.Experiments[0].Arms[1].Variant != variantTreatment || !out.Window.To.Equal(now) || !out.Window.From.Equal(historyStart(now)) {
		t.Fatalf("report shape %+v", out)
	}
	return out.Experiments[0]
}

func TestStoreExperimentExposureLifecycle(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	at := testNow.Add(-2 * time.Hour)

	if blocked, exposed, err := s.experimentState(ctx, experimentOnboarding, ref('1')); err != nil || blocked || exposed != "" {
		t.Fatalf("fresh state %v %q %v", blocked, exposed, err)
	}
	if exposureRows(t, s, ctx, '1') != 0 {
		t.Fatal("reading the assignment state wrote a row")
	}
	// First exposure wins; retries keep its arm and time.
	if v, ok := exposeAt(t, s, ctx, experimentOnboarding, '1', variantTreatment, at); !ok || v != variantTreatment {
		t.Fatalf("first exposure %q %v", v, ok)
	}
	if v, ok := exposeAt(t, s, ctx, experimentOnboarding, '1', variantControl, testNow); !ok || v != variantTreatment {
		t.Fatalf("retry %q %v", v, ok)
	}
	var stored time.Time
	if err := pool.QueryRow(ctx, `SELECT exposed_at FROM growth_experiment_exposures WHERE creator_ref=$1`, ref('1')).Scan(&stored); err != nil || !stored.Equal(at) {
		t.Fatalf("exposure time moved: %v %v", stored, err)
	}
	if blocked, exposed, err := s.experimentState(ctx, experimentOnboarding, ref('1')); err != nil || blocked || exposed != variantTreatment {
		t.Fatalf("exposed state %v %q %v", blocked, exposed, err)
	}
	if exposureRows(t, s, ctx, '1') != 1 {
		t.Fatal("idempotent exposure stored twice")
	}

	// Opted out: no assignment, no stored ref. Opting back in allows it.
	if _, err := setPreferences(ctx, pool, ref('2'), preferences{}); err != nil {
		t.Fatal(err)
	}
	if blocked, _, err := s.experimentState(ctx, experimentOnboarding, ref('2')); err != nil || !blocked {
		t.Fatal("opted-out creator was assignable", err)
	}
	if _, ok := exposeAt(t, s, ctx, experimentOnboarding, '2', variantControl, at); ok || exposureRows(t, s, ctx, '2') != 0 {
		t.Fatal("opted-out creator was exposed")
	}
	if _, err := setPreferences(ctx, pool, ref('2'), preferences{Version: 1, Analytics: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok := exposeAt(t, s, ctx, experimentOnboarding, '2', variantControl, at); !ok {
		t.Fatal("opt-in did not restore exposure")
	}
	// Opting out later hides but keeps history, and blocks the state read.
	if _, err := setPreferences(ctx, pool, ref('2'), preferences{Version: 2}); err != nil {
		t.Fatal(err)
	}
	if blocked, exposed, err := s.experimentState(ctx, experimentOnboarding, ref('2')); err != nil || !blocked || exposed != "" {
		t.Fatalf("opted-out exposed state %v %q %v", blocked, exposed, err)
	}
	if _, ok := exposeAt(t, s, ctx, experimentOnboarding, '2', variantControl, at); ok || exposureRows(t, s, ctx, '2') != 1 {
		t.Fatal("opted-out creator re-exposed or history deleted")
	}

	// Erasure removes exposures and blocks replay.
	if err := s.erase(ctx, ref('1')); err != nil {
		t.Fatal(err)
	}
	if exposureRows(t, s, ctx, '1') != 0 {
		t.Fatal("erasure left exposures")
	}
	if blocked, _, err := s.experimentState(ctx, experimentOnboarding, ref('1')); err != nil || !blocked {
		t.Fatal("erased creator was assignable", err)
	}
	if _, ok := exposeAt(t, s, ctx, experimentOnboarding, '1', variantControl, testNow); ok || exposureRows(t, s, ctx, '1') != 0 {
		t.Fatal("erased creator was exposed again")
	}
	// An older image only inserts the tombstone; the trigger still deletes.
	exposeAt(t, s, ctx, experimentOnboarding, '3', variantControl, at)
	if _, err := pool.Exec(ctx, `INSERT INTO growth_erased(digest) VALUES (sha256(convert_to('creator:'||$1,'UTF8')))`, ref('3')); err != nil {
		t.Fatal(err)
	}
	if exposureRows(t, s, ctx, '3') != 0 {
		t.Fatal("old-image erasure left exposures")
	}

	// Schema re-runs keep rows; retention removes expired exposures only.
	cut := historyStart(testNow)
	exposeAt(t, s, ctx, experimentOnboarding, '4', variantControl, cut)
	exposeAt(t, s, ctx, experimentOnboarding, '5', variantTreatment, cut.Add(-time.Microsecond))
	for range 2 {
		if err := applySchema(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	if exposureRows(t, s, ctx, '4')+exposureRows(t, s, ctx, '5') != 2 {
		t.Fatal("schema re-run changed exposures")
	}
	if _, err := s.cleanup(ctx, testNow); err != nil {
		t.Fatal(err)
	}
	if exposureRows(t, s, ctx, '4') != 1 || exposureRows(t, s, ctx, '5') != 0 {
		t.Fatal("retention boundary is wrong")
	}

	// The database rejects forged rows on its own.
	for _, bad := range []string{
		`INSERT INTO growth_experiment_exposures VALUES ('onboarding_checklist_v1',repeat('6',64),sha256('x'),'control',now())`,
		`INSERT INTO growth_experiment_exposures VALUES ('onboarding_checklist_v1',repeat('6',64),sha256(convert_to('creator:'||repeat('6',64),'UTF8')),'winner',now())`,
		`INSERT INTO growth_experiment_exposures VALUES ('Bad Name',repeat('6',64),sha256(convert_to('creator:'||repeat('6',64),'UTF8')),'control',now())`,
		`INSERT INTO growth_experiment_exposures VALUES ('onboarding_checklist_v1',repeat('G',64),sha256(convert_to('creator:'||repeat('G',64),'UTF8')),'control',now())`,
		`INSERT INTO growth_experiment_exposures VALUES ('onboarding_checklist_v1',repeat('6',64),sha256(convert_to('creator:'||repeat('6',64),'UTF8')),'control','infinity')`,
	} {
		if _, err := pool.Exec(ctx, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestStoreExperimentConcurrency(t *testing.T) {
	s, ctx := testStore(t)
	var wg sync.WaitGroup
	results := make([]string, 8)
	errs := make([]error, 8)
	for i := range results {
		variant := variantControl
		if i%2 == 1 {
			variant = variantTreatment
		}
		wg.Go(func() {
			results[i], _, errs[i] = s.exposeExperiment(ctx, experimentOnboarding, ref('1'), variant, testNow)
		})
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil || results[i] != results[0] || results[0] == "" {
			t.Fatalf("concurrent exposures disagree: %v %v", results, errs)
		}
	}
	if exposureRows(t, s, ctx, '1') != 1 {
		t.Fatal("concurrent exposures stored more than once")
	}
	// Exposure racing erasure never leaves a row behind.
	for i := range 8 {
		wg.Go(func() {
			if i == 4 {
				errs[i] = s.erase(ctx, ref('2'))
				return
			}
			_, _, errs[i] = s.exposeExperiment(ctx, experimentOnboarding, ref('2'), variantControl, testNow)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if exposureRows(t, s, ctx, '2') != 0 {
		t.Fatal("exposure survived a concurrent erasure")
	}
}

func checkExperimentRate(t *testing.T, name string, r experimentRate, eligible, converted int64) {
	t.Helper()
	if r.Eligible != eligible || r.Converted != converted {
		t.Fatalf("%s: got %d/%d want %d/%d", name, r.Converted, r.Eligible, converted, eligible)
	}
	if eligible == 0 && r.Rate != nil || eligible > 0 && (r.Rate == nil || *r.Rate != float64(converted)/float64(eligible)) {
		t.Fatalf("%s: rate %v", name, r.Rate)
	}
}

func TestStoreExperimentOutcomes(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	cfg := experimentConfig{Enabled: true, Rollouts: [1]int{50}}
	const h, d = time.Hour, 24 * time.Hour
	empty := experimentArms(t, s, ctx, cfg, testNow)
	if empty.Ready || !empty.Enabled || empty.RolloutPercent != 50 || empty.MinimumPerArm != experimentMinimumPerArm {
		t.Fatalf("empty report %+v", empty)
	}
	for _, a := range empty.Arms {
		if a.Exposed != 0 || a.Activation24h.Rate != nil || a.RetentionD7.Rate != nil || a.ConversionD30.Rate != nil {
			t.Fatalf("empty arm %+v", a)
		}
	}
	e1, e3, e5 := -40*d, -10*d, -31*d
	for _, x := range []struct {
		creator byte
		variant string
		at      time.Duration
	}{
		{'1', variantControl, e1}, {'2', variantControl, e1}, {'3', variantControl, e3}, {'4', variantControl, -2 * h},
		{'5', variantTreatment, e5}, {'6', variantTreatment, -35 * d}, {'7', variantTreatment, -5 * d},
	} {
		exposeAt(t, s, ctx, experimentOnboarding, x.creator, x.variant, testNow.Add(x.at))
	}
	// Another experiment's exposure never leaks into this one.
	exposeAt(t, s, ctx, "other_experiment", '8', variantTreatment, testNow.Add(-40*d))

	b := evb{now: testNow}
	use := func(creator byte, at time.Duration) string {
		return b.module("twitch", creator, "authorized", "commands", creator, at)
	}
	if _, err := s.ingest(ctx, mustParse(t, testNow,
		use('1', e1+h), use('1', e1+170*h),
		use('2', e1+24*h), b.module("twitch", '2', "ecosystem", "commands", '2', e1+h), use('2', e1-h), use('2', e1+192*h),
		use('3', e3+168*h),
		use('4', -h),
		use('5', e5+24*h-time.Minute),
		use('6', -35*d+h), use('6', -35*d+170*h),
		use('7', -5*d+h),
		use('8', -40*d+h),
	)); err != nil {
		t.Fatal(err)
	}
	paid := func(creator byte, at time.Duration) string {
		return b.subscription(creator, creator, "premium", "", "monthly", at, `,"amount_cents":1000`)
	}
	storeCommercial(t, s, ctx, testNow, paid('1', e1+5*d), paid('2', e1-d), paid('2', e1+d), paid('5', e5+720*h), paid('6', -34*d))
	if _, err := setPreferences(ctx, pool, ref('6'), preferences{}); err != nil {
		t.Fatal(err)
	}

	r := experimentArms(t, s, ctx, cfg, testNow)
	control, treatment := r.Arms[0], r.Arms[1]
	if control.Exposed != 4 || treatment.Exposed != 2 || r.Ready {
		t.Fatalf("exposed %d/%d ready %v", control.Exposed, treatment.Exposed, r.Ready)
	}
	// Use at exactly +24h, ecosystem use and use before exposure do not count.
	checkExperimentRate(t, "control activation", control.Activation24h, 3, 1)
	// Day 7 is [168h,192h).
	checkExperimentRate(t, "control retention", control.RetentionD7, 3, 2)
	// A payment before exposure removes the creator from the conversion base.
	checkExperimentRate(t, "control conversion", control.ConversionD30, 1, 1)
	// Creator 5 activated at +23h59m and creator 7 at +1h. Creator 6 opted out.
	checkExperimentRate(t, "treatment activation", treatment.Activation24h, 2, 2)
	checkExperimentRate(t, "treatment retention", treatment.RetentionD7, 1, 0)
	// A payment at exactly +720h is outside the window.
	checkExperimentRate(t, "treatment conversion", treatment.ConversionD30, 1, 0)

	// Opting back in restores the hidden history.
	if _, err := setPreferences(ctx, pool, ref('6'), preferences{Version: 1, Analytics: true}); err != nil {
		t.Fatal(err)
	}
	r = experimentArms(t, s, ctx, cfg, testNow)
	checkExperimentRate(t, "restored retention", r.Arms[1].RetentionD7, 2, 1)
	checkExperimentRate(t, "restored conversion", r.Arms[1].ConversionD30, 2, 1)

	// Erasure removes the exposure and its outcomes from the report.
	if err := s.erase(ctx, ref('1')); err != nil {
		t.Fatal(err)
	}
	r = experimentArms(t, s, ctx, experimentConfig{}, testNow)
	if r.Enabled || r.RolloutPercent != 0 || r.Arms[0].Exposed != 3 {
		t.Fatalf("after erase %+v", r)
	}
	checkExperimentRate(t, "erased activation", r.Arms[0].Activation24h, 2, 0)
	checkExperimentRate(t, "erased conversion", r.Arms[0].ConversionD30, 0, 0)

	// An earlier report time sees only windows closed by then.
	r = experimentArms(t, s, ctx, cfg, testNow.Add(-9*d))
	if r.Arms[0].Exposed != 2 || r.Arms[1].Exposed != 2 {
		t.Fatalf("later exposures counted: %+v", r.Arms)
	}
	checkExperimentRate(t, "early activation", r.Arms[0].Activation24h, 2, 0)
	checkExperimentRate(t, "early retention", r.Arms[0].RetentionD7, 1, 0)
}

func TestStoreExperimentReadiness(t *testing.T) {
	s, ctx := testStore(t)
	at := testNow.Add(-31 * 24 * time.Hour)
	for i := range 2 * experimentMinimumPerArm {
		variant := variantControl
		if i%2 == 1 {
			variant = variantTreatment
		}
		if _, ok, err := s.exposeExperiment(ctx, experimentOnboarding, hexOf('a', 60)+experimentRefSuffix(i), variant, at); err != nil || !ok {
			t.Fatal(err)
		}
	}
	r := experimentArms(t, s, ctx, experimentConfig{}, testNow)
	if !r.Ready {
		t.Fatalf("minimum reached but not ready: %+v", r)
	}
	for _, a := range r.Arms {
		checkExperimentRate(t, a.Variant, a.ConversionD30, experimentMinimumPerArm, 0)
	}
	// One hidden creator drops an arm below the minimum.
	if _, err := setPreferences(ctx, s.pool.Load(), hexOf('a', 60)+experimentRefSuffix(0), preferences{}); err != nil {
		t.Fatal(err)
	}
	if r := experimentArms(t, s, ctx, experimentConfig{}, testNow); r.Ready || r.Arms[0].Exposed != experimentMinimumPerArm-1 {
		t.Fatalf("below minimum but ready: %+v", r)
	}
}

func experimentRefSuffix(i int) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[i>>12&15], digits[i>>8&15], digits[i>>4&15], digits[i&15]})
}
