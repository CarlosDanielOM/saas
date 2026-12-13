package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeExperimentStore struct {
	fakeStore
	blocked     bool
	exposed     map[string]string
	err         error
	stateCalls  int
	exposeCalls int
	exposedAt   time.Time
}

func (f *fakeExperimentStore) experimentState(_ context.Context, name, ref string) (bool, string, error) {
	f.stateCalls++
	if f.blocked {
		return true, "", f.err
	}
	return false, f.exposed[name+ref], f.err
}

func (f *fakeExperimentStore) exposeExperiment(_ context.Context, name, ref, variant string, now time.Time) (string, bool, error) {
	f.exposeCalls++
	if f.err != nil || f.blocked {
		return "", false, f.err
	}
	if f.exposed == nil {
		f.exposed = map[string]string{}
	}
	if f.exposed[name+ref] == "" {
		f.exposed[name+ref] = variant
		f.exposedAt = now
	}
	return f.exposed[name+ref], true, nil
}

func (f *fakeExperimentStore) experimentReport(_ context.Context, cfg experimentConfig, now time.Time) (*experimentsReport, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := newExperimentsReport(cfg, now)
	for i := range out.Experiments {
		out.Experiments[i].finish()
	}
	return out, nil
}

const testExperimentProductKey = "product-key-0123456789abcdefghijklmnopqrstu"

func experimentServer(store backend, exp experimentConfig, productKey string) (*server, http.Handler) {
	s := newServer(config{IngestKey: testIngestKey, ReadKey: testReadKey, ProductKey: productKey, Experiments: exp}, store)
	s.now = func() time.Time { return testNow }
	return s, s.routes()
}

// creatorsFor returns refs that are inside (or outside) a rollout.
func creatorsFor(t *testing.T, rollout int, inside bool, n int) []string {
	t.Helper()
	var out []string
	for i := 0; len(out) < n && i < 100000; i++ {
		r := fmt.Sprintf("%064x", i+1)
		if _, ok := assignVariant(experimentOnboarding, r, rollout); ok == inside {
			out = append(out, r)
		}
	}
	if len(out) != n {
		t.Fatal("not enough refs")
	}
	return out
}

func TestExperimentConfig(t *testing.T) {
	c, err := loadExperimentConfig(envMap(nil))
	if err != nil || c != (experimentConfig{}) || c.active(0) {
		t.Fatalf("default must be off: %+v %v", c, err)
	}
	c, err = loadExperimentConfig(envMap(map[string]string{envExperimentsEnabled: "true", envOnboardingRollout: "25"}))
	if err != nil || !c.Enabled || c.Rollouts[0] != 25 || !c.active(0) {
		t.Fatalf("valid config: %+v %v", c, err)
	}
	// Either switch alone keeps the experiment inactive.
	for _, m := range []map[string]string{
		{envExperimentsEnabled: "true", envOnboardingRollout: "0"},
		{envExperimentsEnabled: "false", envOnboardingRollout: "100"},
		{envOnboardingRollout: "100"},
	} {
		if c, err := loadExperimentConfig(envMap(m)); err != nil || c.active(0) {
			t.Fatalf("%v must stay inactive: %+v %v", m, c, err)
		}
	}
	bad := []map[string]string{
		{envExperimentsEnabled: "1"}, {envExperimentsEnabled: "TRUE"}, {envExperimentsEnabled: "yes"}, {envExperimentsEnabled: " true"},
		{envOnboardingRollout: "101"}, {envOnboardingRollout: "-1"}, {envOnboardingRollout: "+5"}, {envOnboardingRollout: "05"},
		{envOnboardingRollout: "5%"}, {envOnboardingRollout: "2.5"}, {envOnboardingRollout: " 5"}, {envOnboardingRollout: "abc"},
	}
	for _, m := range bad {
		_, err := loadExperimentConfig(envMap(m))
		if err == nil {
			t.Fatalf("accepted %v", m)
		}
		for k, v := range m {
			if !strings.Contains(err.Error(), k) || strings.Contains(err.Error(), v) {
				t.Fatalf("error %q must name %s without echoing the value", err, k)
			}
		}
	}
}

func TestExperimentAssignment(t *testing.T) {
	if experimentHash("rollout", experimentOnboarding, ref('a')) == experimentHash("variant", experimentOnboarding, ref('a')) ||
		experimentHash("variant", experimentOnboarding, ref('a')) == experimentHash("variant", "other_experiment", ref('a')) {
		t.Fatal("hash domains are not separated")
	}
	// The field separator prevents ambiguous concatenations.
	if experimentHash("variant", "ab", "c") == experimentHash("variant", "a", "bc") {
		t.Fatal("ambiguous hash input")
	}
	counts := map[string]int{}
	const n = 4000
	for i := 0; i < n; i++ {
		r := fmt.Sprintf("%064x", i*7919+1)
		if _, ok := assignVariant(experimentOnboarding, r, 0); ok {
			t.Fatal("rollout 0 assigned")
		}
		full, ok := assignVariant(experimentOnboarding, r, 100)
		if !ok {
			t.Fatal("rollout 100 skipped a creator")
		}
		again, _ := assignVariant(experimentOnboarding, r, 100)
		if again != full {
			t.Fatal("assignment is not deterministic")
		}
		counts[full]++
		// Progressive rollout: once included, a creator stays included with the same arm.
		included := false
		for _, pct := range []int{1, 5, 10, 25, 50, 75, 99} {
			v, ok := assignVariant(experimentOnboarding, r, pct)
			if included && !ok {
				t.Fatalf("raising rollout to %d removed a creator", pct)
			}
			if ok && v != full {
				t.Fatal("rollout changed the arm")
			}
			included = included || ok
			if ok {
				counts[fmt.Sprint(pct)]++
			}
		}
	}
	if counts[variantControl]+counts[variantTreatment] != n ||
		counts[variantControl] < n*45/100 || counts[variantTreatment] < n*45/100 {
		t.Fatalf("unbalanced arms: %v", counts)
	}
	if c := counts["10"]; c < n*7/100 || c > n*13/100 {
		t.Fatalf("10%% rollout included %d of %d", c, n)
	}
}

func TestExperimentRequestShape(t *testing.T) {
	if i, err := parseExperimentRequest([]byte(`{"name":"onboarding_checklist_v1"}`)); err != nil || i != 0 {
		t.Fatal(err)
	}
	if _, err := parseExperimentRequest([]byte(" {\n\"name\" : \"onboarding_checklist_v1\" }\n")); err != nil {
		t.Fatal("whitespace is valid JSON", err)
	}
	for _, raw := range []string{
		``, `null`, `[]`, `{}`, `"onboarding_checklist_v1"`,
		`{"name":"other"}`, `{"name":"ONBOARDING_CHECKLIST_V1"}`, `{"name":null}`, `{"name":1}`, `{"name":["onboarding_checklist_v1"]}`,
		`{"name":"onboarding_checklist_v1","variant":"treatment"}`, `{"variant":"treatment","name":"onboarding_checklist_v1"}`,
		`{"name":"onboarding_checklist_v1","name":"onboarding_checklist_v1"}`, `{"Name":"onboarding_checklist_v1"}`,
		`{"name":"onboarding_checklist_v1"}{}`, `{"name":"onboarding_checklist_v1"} x`, `{"name":"onboarding_checklist_v1"`,
		`{"name":"onboarding_checklist_v1",}`, `{"name":{"x":1}}`,
	} {
		if _, err := parseExperimentRequest([]byte(raw)); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
}

func experimentCall(h http.Handler, path, auth, creator string, headers map[string]string, b string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader(b))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	if creator != "" {
		r.Header.Set("X-Creator-Ref", creator)
	}
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func experimentAnswer(t *testing.T, w *httptest.ResponseRecorder) experimentDecision {
	t.Helper()
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("headers %v", w.Header())
	}
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || len(raw) != 2 || raw["variant"] == nil || raw["exposed"] == nil {
		t.Fatalf("response must have exactly variant and exposed: %s", w.Body)
	}
	var d experimentDecision
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

const experimentBody = `{"name":"onboarding_checklist_v1"}`

func TestExperimentRoutesDisabled(t *testing.T) {
	product := "Bearer " + testExperimentProductKey
	creator := ref('a')
	for _, exp := range []experimentConfig{{}, {Enabled: true}, {Rollouts: [1]int{100}}} {
		store := &fakeExperimentStore{}
		_, h := experimentServer(store, exp, testExperimentProductKey)
		for _, path := range []string{"/v1/experiments/assign", "/v1/experiments/expose"} {
			if d := experimentAnswer(t, experimentCall(h, path, product, creator, nil, experimentBody)); d.Variant != nil || d.Exposed {
				t.Fatalf("%+v: disabled experiment answered %+v", exp, d)
			}
			// Invalid requests are still rejected while disabled.
			if w := experimentCall(h, path, product, creator, nil, `{"name":"onboarding_checklist_v1","variant":"treatment"}`); w.Code != 400 {
				t.Fatalf("disabled route accepted extra member: %d", w.Code)
			}
		}
		if store.stateCalls+store.exposeCalls != 0 {
			t.Fatal("disabled experiment touched storage")
		}
	}
	// Without the product role the routes are unavailable, never open.
	_, h := experimentServer(&fakeExperimentStore{}, experimentConfig{Enabled: true, Rollouts: [1]int{100}}, "")
	if w := experimentCall(h, "/v1/experiments/assign", product, creator, nil, experimentBody); w.Code != 503 {
		t.Fatalf("missing product role: %d", w.Code)
	}
}

func TestExperimentRoutesEnabled(t *testing.T) {
	product := "Bearer " + testExperimentProductKey
	exp := experimentConfig{Enabled: true, Rollouts: [1]int{50}}
	inside := creatorsFor(t, 50, true, 1)[0]
	outside := creatorsFor(t, 50, false, 1)[0]
	want, _ := assignVariant(experimentOnboarding, inside, 50)
	store := &fakeExperimentStore{}
	_, h := experimentServer(store, exp, testExperimentProductKey)

	assign := func(creator string) experimentDecision {
		return experimentAnswer(t, experimentCall(h, "/v1/experiments/assign", product, creator, nil, experimentBody))
	}
	expose := func(creator string) experimentDecision {
		return experimentAnswer(t, experimentCall(h, "/v1/experiments/expose", product, creator, nil, experimentBody))
	}
	if d := assign(outside); d.Variant != nil || d.Exposed || store.stateCalls != 0 {
		t.Fatalf("outside rollout: %+v", d)
	}
	if d := expose(outside); d.Variant != nil || d.Exposed || store.exposeCalls != 0 {
		t.Fatalf("outside rollout exposure: %+v", d)
	}
	for range 2 {
		if d := assign(inside); d.Variant == nil || *d.Variant != want || d.Exposed {
			t.Fatalf("assignment %+v", d)
		}
	}
	if store.exposeCalls != 0 || len(store.exposed) != 0 {
		t.Fatal("assignment counted as exposure")
	}
	for range 2 {
		if d := expose(inside); d.Variant == nil || *d.Variant != want || !d.Exposed {
			t.Fatalf("exposure %+v", d)
		}
	}
	if store.exposeCalls != 2 || len(store.exposed) != 1 || !store.exposedAt.Equal(testNow) {
		t.Fatalf("exposure calls %d rows %d", store.exposeCalls, len(store.exposed))
	}
	if d := assign(inside); d.Variant == nil || *d.Variant != want || !d.Exposed {
		t.Fatalf("assignment after exposure %+v", d)
	}
	// A recorded arm wins over the computed one.
	other := variantControl
	if want == variantControl {
		other = variantTreatment
	}
	store.exposed[experimentOnboarding+inside] = other
	if d := assign(inside); d.Variant == nil || *d.Variant != other || !d.Exposed {
		t.Fatalf("recorded arm %+v", d)
	}
	store.blocked = true
	if d := assign(inside); d.Variant != nil || d.Exposed {
		t.Fatalf("blocked assignment %+v", d)
	}
	if d := expose(inside); d.Variant != nil || d.Exposed {
		t.Fatalf("blocked exposure %+v", d)
	}
	store.blocked, store.err = false, errors.New("boom secret")
	for _, path := range []string{"/v1/experiments/assign", "/v1/experiments/expose"} {
		w := experimentCall(h, path, product, inside, nil, experimentBody)
		if w.Code != 503 || strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), inside) {
			t.Fatalf("store failure: %d %s", w.Code, w.Body)
		}
	}
	// The plain fake has no experiment storage.
	_, plain := experimentServer(&fakeStore{}, exp, testExperimentProductKey)
	if w := experimentCall(plain, "/v1/experiments/expose", product, inside, nil, experimentBody); w.Code != 503 {
		t.Fatalf("missing storage: %d", w.Code)
	}
}

func TestExperimentRoutesStrict(t *testing.T) {
	product := "Bearer " + testExperimentProductKey
	exp := experimentConfig{Enabled: true, Rollouts: [1]int{100}}
	store := &fakeExperimentStore{}
	_, h := experimentServer(store, exp, testExperimentProductKey)
	creator := ref('a')
	cases := []struct {
		name, path, auth, creator string
		headers                   map[string]string
		body                      string
		want                      int
	}{
		{"read key", "/v1/experiments/assign", "Bearer " + testReadKey, creator, nil, experimentBody, 401},
		{"ingest key", "/v1/experiments/expose", "Bearer " + testIngestKey, creator, nil, experimentBody, 401},
		{"no auth", "/v1/experiments/expose", "", creator, nil, experimentBody, 401},
		{"no creator", "/v1/experiments/assign", product, "", nil, experimentBody, 400},
		{"upper creator", "/v1/experiments/assign", product, strings.ToUpper(creator), nil, experimentBody, 400},
		{"short creator", "/v1/experiments/assign", product, creator[1:], nil, experimentBody, 400},
		{"query", "/v1/experiments/assign?variant=treatment", product, creator, nil, experimentBody, 400},
		{"text", "/v1/experiments/assign", product, creator, map[string]string{"Content-Type": "text/plain"}, experimentBody, 415},
		{"latin1", "/v1/experiments/assign", product, creator, map[string]string{"Content-Type": "application/json; charset=latin1"}, experimentBody, 415},
		{"variant", "/v1/experiments/expose", product, creator, nil, `{"name":"onboarding_checklist_v1","variant":"control"}`, 400},
		{"unknown", "/v1/experiments/expose", product, creator, nil, `{"name":"pricing_v2"}`, 400},
		{"empty", "/v1/experiments/expose", product, creator, nil, ``, 400},
		{"large", "/v1/experiments/expose", product, creator, nil, `{"name":"onboarding_checklist_v1"` + strings.Repeat(" ", 300) + `}`, 413},
		{"charset ok", "/v1/experiments/assign", product, creator, map[string]string{"Content-Type": "application/json; charset=UTF-8"}, experimentBody, 200},
	}
	for _, c := range cases {
		w := experimentCall(h, c.path, c.auth, c.creator, c.headers, c.body)
		if w.Code != c.want {
			t.Fatalf("%s: got %d want %d: %s", c.name, w.Code, c.want, w.Body)
		}
		if w.Code != 200 && (strings.Contains(w.Body.String(), creator) || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatalf("%s: unsafe error response", c.name)
		}
	}
	// Two creator headers.
	r := httptest.NewRequest("POST", "/v1/experiments/expose", strings.NewReader(experimentBody))
	r.Header.Set("Authorization", product)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Add("X-Creator-Ref", creator)
	r.Header.Add("X-Creator-Ref", ref('b'))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatalf("duplicate creator header: %d", w.Code)
	}
	if store.exposeCalls != 0 {
		t.Fatal("rejected requests reached storage")
	}
	if w := do(h, "GET", "/v1/experiments/assign", product, "", nil); w.Code != 405 {
		t.Fatalf("GET assign: %d", w.Code)
	}
}

func TestExperimentReportRoute(t *testing.T) {
	exp := experimentConfig{Enabled: true, Rollouts: [1]int{10}}
	store := &fakeExperimentStore{}
	_, h := experimentServer(store, exp, testExperimentProductKey)
	read := "Bearer " + testReadKey
	if w := do(h, "GET", "/v1/experiments", "Bearer "+testExperimentProductKey, "", nil); w.Code != 401 {
		t.Fatalf("product key read report: %d", w.Code)
	}
	if w := do(h, "GET", "/v1/experiments?days=7", read, "", nil); w.Code != 400 {
		t.Fatalf("query: %d", w.Code)
	}
	r := httptest.NewRequest("GET", "/v1/experiments", nil)
	r.Header.Set("Authorization", read)
	r.Header.Set("X-Creator-Ref", ref('a'))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatalf("creator header on report: %d", w.Code)
	}
	w = do(h, "GET", "/v1/experiments", read, "", nil)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("report: %d %s", w.Code, w.Body)
	}
	want := `{"window":{"from":"2021-12-14T00:00:00Z","to":"2026-12-13T12:00:00Z"},"enabled":true,"experiments":[` +
		`{"name":"onboarding_checklist_v1","enabled":true,"rollout_percent":10,"minimum_per_arm":100,"ready":false,"arms":[` +
		`{"variant":"control","exposed":0,"activation_24h":{"eligible":0,"converted":0,"rate":null},"retention_d7":{"eligible":0,"converted":0,"rate":null},"conversion_d30":{"eligible":0,"converted":0,"rate":null}},` +
		`{"variant":"treatment","exposed":0,"activation_24h":{"eligible":0,"converted":0,"rate":null},"retention_d7":{"eligible":0,"converted":0,"rate":null},"conversion_d30":{"eligible":0,"converted":0,"rate":null}}]}]}`
	if strings.TrimSpace(w.Body.String()) != want {
		t.Fatalf("report shape:\n%s\nwant\n%s", w.Body, want)
	}
	// Disabled still lists the built-in experiment honestly.
	_, off := experimentServer(store, experimentConfig{}, "")
	w = do(off, "GET", "/v1/experiments", read, "", nil)
	if !strings.Contains(w.Body.String(), `"enabled":false,"experiments":[{"name":"onboarding_checklist_v1","enabled":false,"rollout_percent":0`) {
		t.Fatalf("disabled report: %s", w.Body)
	}
	store.err = errors.New("db secret")
	if w := do(h, "GET", "/v1/experiments", read, "", nil); w.Code != 503 || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("report failure: %d %s", w.Code, w.Body)
	}
}

func TestExperimentReadiness(t *testing.T) {
	e := newExperimentsReport(experimentConfig{}, testNow).Experiments[0]
	for i := range e.Arms {
		for _, r := range []*experimentRate{&e.Arms[i].Activation24h, &e.Arms[i].RetentionD7, &e.Arms[i].ConversionD30} {
			r.Eligible, r.Converted = 100, 25
		}
	}
	e.finish()
	if !e.Ready || *e.Arms[1].ConversionD30.Rate != 0.25 {
		t.Fatalf("ready at the minimum: %+v", e)
	}
	e.Arms[1].ConversionD30.Eligible = 99
	e.finish()
	if e.Ready {
		t.Fatal("one outcome below the minimum must block readiness")
	}
}
