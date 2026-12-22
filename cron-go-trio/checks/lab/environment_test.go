package lab

import (
	"context"
	"maps"
	"strings"
	"testing"
)

func TestRegistrations(t *testing.T) {
	checkCase := func(context.Context, *Suite) error { return nil }
	r := make(registrations)
	for _, name := range workers {
		r[name] = append(r[name], checkCase)
	}
	if len(r) != 32 || r.validate() != nil {
		t.Fatalf("invalid independent worker list: %v", r.validate())
	}
	delete(r, "goals")
	r["duel"] = append(r["duel"], checkCase)
	r["unexpected"] = []check{checkCase}
	r["timer"] = []check{nil}
	err := r.validate()
	for _, name := range []string{"goals", "duel", "unexpected", "timer"} {
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("missing registration diagnostic for %s: %v", name, err)
		}
	}
}

func TestGuardRequiresExactSettings(t *testing.T) {
	values := required()
	if err := guard(values.Get); err != nil {
		t.Fatal(err)
	}
	for key, expected := range values {
		for _, bad := range []string{"", expected + " ", expected + "?authSource=admin", "localhost", "wrong-value"} {
			changed := maps.Clone(values)
			changed[key] = bad
			err := guard(changed.Get)
			if err == nil || !strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "wrong-value") {
				t.Fatalf("unsafe guard result for %s: %v", key, err)
			}
		}
	}
}

func TestEnvironment(t *testing.T) {
	t.Setenv("UNRELATED_LAB_SECRET", "private")
	seen := map[string]bool{}
	for _, name := range workers {
		v, err := environment(name, map[string]string{
			"GROWTH_HMAC_KEY": "fake", "GROWTH_INGEST_KEY": "fake", "GROWTH_BUSINESS_KEY": "fake",
			"GROWTH_URL": "http://127.0.0.1:8080/fixture",
		})
		if err != nil {
			t.Fatal(err)
		}
		db := dbName(name)
		if seen[db] || !strings.HasPrefix(db, "cron_trio_lab_") || v["MONGO_URI"] != "mongodb://mongo:27017/"+db {
			t.Errorf("database mismatch for %s", name)
		}
		seen[db] = true
		if v["CRON_SUPERVISOR"] != "true" || v["CRON_WORKER_NAME"] != name || v["UNRELATED_LAB_SECRET"] != "" {
			t.Errorf("invalid child isolation for %s", name)
		}
		commercial, delivery := name == "growth-commercial", name == "growth-delivery"
		for k, want := range map[string]bool{
			"GROWTH_BUSINESS_KEY": commercial, "GROWTH_HMAC_KEY": !delivery,
			"GROWTH_INGEST_KEY": delivery, "GROWTH_URL": commercial || delivery,
		} {
			if _, ok := v[k]; ok != want {
				t.Errorf("wrong %s visibility in %s", k, name)
			}
		}
	}
}

func TestRejectUnsafeOverrides(t *testing.T) {
	if _, err := environment("../admin", nil); err == nil {
		t.Error("accepted unknown worker")
	}
	for _, key := range []string{"DRAGONFLY_HOST", "DRAGONFLY_PASSWORD", "DRAGONFLY_PORT", "MONGO_URI", "REDIS_URL",
		"SAAS_TARGET", "CRON_SUPERVISOR", "CRON_WORKER_NAME", "PATH", "HTTP_PROXY", "LD_PRELOAD", "A=B", "A\x00B"} {
		if _, err := environment("timer", map[string]string{key: "fake"}); err == nil {
			t.Errorf("accepted %q", key)
		}
	}
	for _, endpoint := range []string{"http://127.0.0.1", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://localhost:80",
		"https://127.0.0.1:80", "http://127.0.0.1.evil.invalid:80", "http://127.0.0.1:80@other.invalid",
		"http://user@127.0.0.1:80", "//example.invalid", "other.invalid:80", "http://[::1]:80"} {
		if _, err := environment("growth-commercial", map[string]string{"GROWTH_URL": endpoint}); err == nil {
			t.Errorf("accepted endpoint %q", endpoint)
		}
	}
}

func TestPrivateOriginOnlyInGrowthFakes(t *testing.T) {
	const origin = "http://dima-growth:3212"
	conflict := map[string]string{
		"GROWTH_URL": origin, "GROWTH_INGEST_KEY": "ingest",
		"GROWTH_BUSINESS_KEY": "business", "GROWTH_HMAC_KEY": "hmac",
	}
	for _, name := range workers {
		if _, err := environment(name, conflict); err == nil {
			t.Fatalf("%s allowed private URL in the binary", name)
		}
		v, err := settings(name, conflict, true)
		if name != "growth-delivery" && name != "growth-commercial" {
			if err == nil {
				t.Fatalf("%s allowed private URL", name)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for key, value := range conflict {
			if v[key] != value {
				t.Errorf("injected %s removed %s", name, key)
			}
		}
		for _, bad := range []map[string]string{
			{"GROWTH_URL": origin + "/"}, {"GROWTH_URL": origin + "?x=1"},
			{"GROWTH_URL": origin + "@malicious.invalid"}, {"SERVICE_URL": origin},
			{"GROWTH_URL": "http://dima-growth:3213"}, {"GROWTH_URL": "https://dima-growth:3212"},
		} {
			if _, err := settings(name, bad, true); err == nil {
				t.Fatal("accepted a private origin alias")
			}
		}
	}
	if _, err := settings("domain-events", nil, true); err == nil {
		t.Fatal("dispatcher must never re-exec the fixture runner")
	}
}

func TestRuntimeSettingsAreFixed(t *testing.T) {
	for k, want := range map[string]string{
		"PATH": "/usr/local/bin:/usr/bin:/bin", "HOME": "/home/cron", "TZ": "UTC", "GOMAXPROCS": "1",
	} {
		child, err := environment("timer", nil)
		if err != nil || required()[k] != want || child[k] != want {
			t.Fatalf("incorrect runtime default for %s", k)
		}
		for _, injected := range []bool{false, true} {
			if _, err := settings("timer", map[string]string{k: "override"}, injected); err == nil {
				t.Fatalf("accepted %s override", k)
			}
		}
	}
}
