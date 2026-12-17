package lab

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

func testSuite() *Suite {
	base, err := parseMongoURI("mongodb://mongo:27017/cron_go_lab_fixture")
	if err != nil {
		panic(err)
	}
	uri, err := buildMongoURI(base, "cron_go_lab_timer")
	if err != nil {
		panic(err)
	}
	return &Suite{Worker: "timer", mongoURI: uri, dragonflyHost: disposableRedisHost}
}

func mapLookup(values map[string]string) lookupFunc {
	return func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok
	}
}

func TestWorkersRegistryOrder(t *testing.T) {
	names := Workers()
	if len(names) != WorkerCount || WorkerCount != 31 {
		t.Fatalf("expected 31 workers, got len=%d WorkerCount=%d", len(names), WorkerCount)
	}
	if len(expectedWorkers) != WorkerCount {
		t.Fatalf("expectedWorkers has %d entries", len(expectedWorkers))
	}
	if names[0] != "dashboard-activity" || names[len(names)-1] != "growth-delivery" {
		t.Fatalf("unexpected endpoints: %q .. %q", names[0], names[len(names)-1])
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			t.Fatalf("duplicate worker %q", name)
		}
		seen[name] = true
		if !isKnownWorker(name) {
			t.Fatalf("isKnownWorker(%q) = false", name)
		}
	}
	if isKnownWorker("unknown-worker") {
		t.Fatal("unknown-worker must not be known")
	}
	names[0] = "mutated"
	if Workers()[0] != "dashboard-activity" {
		t.Fatal("Workers must return a defensive copy")
	}
}

func TestParseMongoURI(t *testing.T) {
	valid := []string{
		"mongodb://mongo:27017/cron_go_lab",
		"mongodb://mongo:27017/cron_go_lab_fixture",
		"mongodb://mongo/cron_go_lab_fixture",
		"mongodb://mongo:27017/cron_go_lab_timer?retryWrites=false",
	}
	for _, raw := range valid {
		u, err := parseMongoURI(raw)
		if err != nil {
			t.Errorf("parseMongoURI(%q) error: %v", raw, err)
			continue
		}
		if u.Scheme != "mongodb" || u.Host != "mongo:27017" || u.User != nil {
			t.Errorf("parseMongoURI(%q) = %q", raw, u.String())
		}
	}

	invalid := []string{
		"",
		" mongodb://mongo:27017/cron_go_lab_fixture",
		"mongodb+srv://mongo/cron_go_lab_fixture",
		"http://mongo:27017/cron_go_lab_fixture",
		"mongodb://user:pass@mongo:27017/cron_go_lab_fixture",
		"mongodb://prod.example:27017/cron_go_lab_fixture",
		"mongodb://127.0.0.1:27017/cron_go_lab_fixture",
		"mongodb://localhost:27017/cron_go_lab_fixture",
		"mongodb://mongo:27018/cron_go_lab_fixture",
		"mongodb://mongo:27017/",
		"mongodb://mongo:27017/dimadot",
		"mongodb://mongo:27017/cron_go_lab_BAD",
		"mongodb://mongo:27017/cron_go_lab_fixture/extra",
		"mongodb://mongo:27017/cron_go_lab_fixture#frag",
		"mongodb://mongo:27017,evil.example:27017/cron_go_lab_fixture",
		"mongodb://mongo:/cron_go_lab_fixture",
		"mongodb://mongo:27017/cron_go_lab_fixture?bad=%zz",
	}
	for _, raw := range invalid {
		if _, err := parseMongoURI(raw); err == nil {
			t.Errorf("parseMongoURI(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestLoadFixtureConfig(t *testing.T) {
	base := map[string]string{
		"SAAS_TARGET":     Target,
		"MONGO_URI":       "mongodb://mongo:27017/cron_go_lab_fixture",
		"DRAGONFLY_HOST":  "redis",
		"DRAGONFLY_PORT":  "",
		"UNRELATED_VALUE": "must-not-be-read",
	}
	cfg, err := loadFixtureConfig(mapLookup(base))
	if err != nil {
		t.Fatalf("loadFixtureConfig valid: %v", err)
	}
	if cfg.mongoHostPort != "mongo:27017" || cfg.dragonflyHost != "redis" || cfg.redisAddr != "redis:6379" {
		t.Fatalf("unexpected config: %+v", cfg)
	}

	cases := []map[string]string{
		{},
		{"SAAS_TARGET": "cron", "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis"},
		{"SAAS_TARGET": Target, "DRAGONFLY_HOST": "redis"},
		{"SAAS_TARGET": Target, "MONGO_URI": "mongodb://prod.example:27017/cron_go_lab_fixture", "DRAGONFLY_HOST": "redis"},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis", "DRAGONFLY_PORT": "6380"},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "localhost", "DRAGONFLY_PORT": "6379"},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis", "DRAGONFLY_PASSWORD": "secret"},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis", "DRAGONFLY_USERNAME": "default"},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": " redis "},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis", "DRAGONFLY_PORT": " 6379 "},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis", "DRAGONFLY_PORT": "+6379"},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis", "HTTP_PROXY": "http://127.0.0.1:8080"},
		{"SAAS_TARGET": Target, "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": "redis", "https_proxy": ""},
	}
	for index, values := range cases {
		if _, err := loadFixtureConfig(mapLookup(values)); err == nil {
			t.Errorf("case %d unexpectedly accepted: %+v", index, values)
		}
	}
}

func TestMergeEnv(t *testing.T) {
	s := testSuite()
	env, err := s.mergeEnv("timer", map[string]string{
		"TIMER_WORKER_INTERVAL_MS": "60000",
		"POLARSH_API_BASE_URL":     "http://127.0.0.1:18080",
		"QDRANT_HOST":              "127.0.0.1",
		"S3_ENDPOINT":              "localhost",
	})
	if err != nil {
		t.Fatalf("mergeEnv valid: %v", err)
	}
	if env["MONGO_URI"] != "mongodb://mongo:27017/cron_go_lab_timer" {
		t.Fatalf("MONGO_URI = %q", env["MONGO_URI"])
	}
	if env["DRAGONFLY_HOST"] != "redis" || env["DRAGONFLY_PORT"] != "6379" {
		t.Fatalf("cache env = %q/%q", env["DRAGONFLY_HOST"], env["DRAGONFLY_PORT"])
	}
	if env["CRON_SUPERVISOR"] != "true" || env["CRON_WORKER_NAME"] != "timer" || env["SAAS_TARGET"] != Target {
		t.Fatalf("worker identity env missing: %+v", env)
	}
	if env["GOMAXPROCS"] != "1" {
		t.Fatalf("fixed child GOMAXPROCS = %q, want 1", env["GOMAXPROCS"])
	}
	if env["TIMER_WORKER_INTERVAL_MS"] != "60000" || env["POLARSH_API_BASE_URL"] != "http://127.0.0.1:18080" {
		t.Fatalf("extra env missing: %+v", env)
	}
	if _, ok := env["UNRELATED_VALUE"]; ok {
		t.Fatal("unrelated process env leaked")
	}

	rejections := []map[string]string{
		{"MONGO_URI": "mongodb://mongo:27017/cron_go_lab_other"},
		{"DRAGONFLY_HOST": "localhost"},
		{"DRAGONFLY_PORT": "6380"},
		{"CRON_SUPERVISOR": "false"},
		{"CRON_WORKER_NAME": "goals"},
		{"SAAS_TARGET": "cron"},
		{"PATH": "/tmp"},
		{"lowercase": "1"},
		{"BAD-NAME": "1"},
		{"NODE_OPTIONS": "bad\x00value"},
		{"OPENROUTER_API_KEY": "line\nbreak"},
		{"OPENROUTER_API_KEY": string([]byte{0xff, 0xfe})},
		{"POLARSH_API_BASE_URL": "https://api.polar.sh"},
		{"POLARSH_API_BASE_URL": "http://user:pass@127.0.0.1:18080"},
		{"GROWTH_URL": "http://dima-growth:3212"},
		{"QDRANT_HOST": "qdrant"},
		{"S3_ENDPOINT": "s3.amazonaws.com"},
		{"SOME_URL": "not-a-url"},
		{"SOME_URI": "ftp://127.0.0.1/file"},
	}
	for index, extra := range rejections {
		if _, err := s.mergeEnv("timer", extra); err == nil {
			t.Errorf("rejection case %d unexpectedly accepted: %+v", index, extra)
		}
	}
}

func TestBuildExecPlan(t *testing.T) {
	s := testSuite()

	plan, err := s.buildExecPlan(RunOptions{})
	if err != nil {
		t.Fatalf("default plan: %v", err)
	}
	if got, want := strings.Join(plan.args, " "), "--worker timer --once"; got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}
	if plan.timeout != DefaultTimeout || plan.maxOutput != DefaultMaxOutputBytes || plan.dryRun {
		t.Fatalf("unexpected defaults: timeout=%s max=%d dryRun=%v", plan.timeout, plan.maxOutput, plan.dryRun)
	}
	if len(plan.env) != 13 {
		t.Fatalf("base env has %d entries: %+v", len(plan.env), plan.env)
	}
	if plan.env["GOMAXPROCS"] != "1" {
		t.Fatalf("base GOMAXPROCS = %q, want 1", plan.env["GOMAXPROCS"])
	}

	plan, err = s.buildExecPlan(RunOptions{Worker: "goals", DryRun: true, Timeout: MinTimeout, MaxOutputBytes: 1024})
	if err != nil {
		t.Fatalf("configured plan: %v", err)
	}
	if got, want := strings.Join(plan.args, " "), "--worker goals --dry-run --once"; got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}
	if plan.timeout != MinTimeout || plan.maxOutput != 1024 || !plan.dryRun {
		t.Fatalf("unexpected configured values: timeout=%s max=%d dryRun=%v", plan.timeout, plan.maxOutput, plan.dryRun)
	}
	if plan.env["CRON_WORKER_NAME"] != "goals" {
		t.Fatalf("CRON_WORKER_NAME = %q", plan.env["CRON_WORKER_NAME"])
	}
	if plan.env["MONGO_URI"] != "mongodb://mongo:27017/cron_go_lab_timer" {
		t.Fatalf("RunWorker must stay in the suite database, got %q", plan.env["MONGO_URI"])
	}

	if _, err := s.buildExecPlan(RunOptions{Timeout: MinTimeout - time.Nanosecond}); err == nil {
		t.Fatal("timeout below 10s must be rejected")
	}
	if _, err := s.buildExecPlan(RunOptions{MaxOutputBytes: -1}); err == nil {
		t.Fatal("negative MaxOutputBytes must be rejected")
	}
	if _, err := s.buildExecPlan(RunOptions{Worker: "not-a-worker"}); err == nil {
		t.Fatal("unknown worker must be rejected")
	}
	if _, err := s.buildExecPlan(RunOptions{Env: map[string]string{"MONGO_URI": "mongodb://mongo:27017/cron_go_lab_x"}}); err == nil {
		t.Fatal("reserved env override must be rejected")
	}
}

func TestBaseEnvIsDefensiveCopy(t *testing.T) {
	s := testSuite()
	env := s.BaseEnv()
	env["MONGO_URI"] = "mutated"
	env["EXTRA"] = "mutated"
	again := s.BaseEnv()
	if again["MONGO_URI"] != "mongodb://mongo:27017/cron_go_lab_timer" {
		t.Fatalf("BaseEnv mutation leaked: %q", again["MONGO_URI"])
	}
	if _, ok := again["EXTRA"]; ok {
		t.Fatal("BaseEnv mutation added key")
	}
}

func TestEnvListSorted(t *testing.T) {
	list := envList(map[string]string{"Z_KEY": "z", "A_KEY": "a", "M_KEY": "m"})
	want := []string{"A_KEY=a", "M_KEY=m", "Z_KEY=z"}
	if len(list) != len(want) {
		t.Fatalf("envList len = %d", len(list))
	}
	for i := range want {
		if list[i] != want[i] {
			t.Fatalf("envList[%d] = %q, want %q", i, list[i], want[i])
		}
	}
}

func TestLimitedBuffer(t *testing.T) {
	b := newLimitedBuffer(5)
	n, err := b.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Fatalf("write hello: n=%d err=%v", n, err)
	}
	if b.String() != "hello" || b.Truncated() {
		t.Fatalf("unexpected buffer after exact fit: %q truncated=%v", b.String(), b.Truncated())
	}
	n, err = b.Write([]byte("world"))
	if err != nil || n != 5 {
		t.Fatalf("write world: n=%d err=%v", n, err)
	}
	if b.String() != "hello" || !b.Truncated() {
		t.Fatalf("unexpected buffer after overflow: %q truncated=%v", b.String(), b.Truncated())
	}

	c := newLimitedBuffer(4)
	if _, err := c.Write([]byte("ñ😀!")); err != nil {
		t.Fatal(err)
	}
	// "ñ" is 2 bytes, "😀" is 4 bytes: byte-bounded prefix keeps the first 4 bytes
	// ("ñ" + first 2 bytes of the emoji) and drains the rest, never blocks.
	if len(c.String()) != 4 || !c.Truncated() {
		t.Fatalf("byte-bounded buffer len=%d truncated=%v", len(c.String()), c.Truncated())
	}
}

func TestRegistryValidation(t *testing.T) {
	r := &registry{tests: make(map[string]testFunc)}
	noop := func(context.Context, *Suite) error { return nil }
	r.register("unknown-worker", noop)
	r.register("timer", nil)
	r.register("timer", noop)
	r.register("timer", noop)
	if _, err := r.beginRun(); err == nil {
		t.Fatal("invalid registration must fail")
	} else {
		for _, part := range []string{"unknown worker", "nil test", "duplicate registration", "missing registered workers"} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("registration error %q missing %q", err.Error(), part)
			}
		}
	}

	valid := &registry{tests: make(map[string]testFunc)}
	for _, worker := range expectedWorkers {
		valid.register(worker, noop)
	}
	snapshot, err := valid.beginRun()
	if err != nil {
		t.Fatalf("valid registration failed: %v", err)
	}
	if len(snapshot) != WorkerCount {
		t.Fatalf("snapshot has %d workers", len(snapshot))
	}
	if _, err := valid.beginRun(); err == nil {
		t.Fatal("concurrent/completed beginRun guard did not reject")
	}
	valid.register("goals", noop)
	valid.endRun()
	if _, err := valid.beginRun(); err == nil {
		t.Fatal("registration problem recorded during run must fail next run")
	}
}

func TestInvokeTestRecovery(t *testing.T) {
	s := testSuite()
	if err := invokeTest(context.Background(), "timer", func(context.Context, *Suite) error {
		return errors.New("boom")
	}, s); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("returned error not preserved: %v", err)
	}
	err := invokeTest(context.Background(), "timer", func(context.Context, *Suite) error {
		panic("bad test")
	}, s)
	if err == nil || !strings.Contains(err.Error(), "panic in worker test timer") || !strings.Contains(err.Error(), "bad test") {
		t.Fatalf("panic not converted to error: %v", err)
	}
}

func TestRunProcessStartError(t *testing.T) {
	res, err := runProcess(context.Background(), "/nonexistent/cron-lab-binary", "timer", []string{"--once"}, map[string]string{}, MinTimeout, 32)
	if err == nil {
		t.Fatal("missing binary must return an error")
	}
	if res.Worker != "timer" || res.ExitCode != -1 || res.TimedOut {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestZeroAndNilContextGuards(t *testing.T) {
	var s *Suite
	if _, err := s.Exec(context.Background(), RunOptions{}); err == nil {
		t.Fatal("nil suite must fail")
	}
	if _, err := s.Exec(nil, RunOptions{}); err == nil {
		t.Fatal("nil context must fail")
	}
	if err := RunWithOutput(nil, nil); err == nil {
		t.Fatal("nil context must fail")
	}
}

func TestMergeEnvRejectsProxyOverrides(t *testing.T) {
	s := testSuite()
	names := []string{
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"Http_Proxy", "Https_Proxy", "All_Proxy", "No_Proxy",
		"FTP_PROXY", "socks_proxy", "PROXY", "proxy",
	}
	for _, name := range names {
		for _, value := range []string{"http://127.0.0.1:8080", "socks5://127.0.0.1:1080", ""} {
			_, err := s.mergeEnv("timer", map[string]string{name: value})
			if err == nil {
				t.Errorf("mergeEnv accepted proxy variable %q=%q", name, value)
				continue
			}
			if !strings.Contains(strings.ToLower(err.Error()), "proxy") {
				t.Errorf("mergeEnv rejection for %q did not mention proxy: %v", name, err)
			}
		}
	}
}

func TestValidateRunnerProxyEnvCaseInsensitive(t *testing.T) {
	if err := validateRunnerProxyEnv([]string{"PATH=/bin", "SAAS_TARGET=cron-go-lab"}); err != nil {
		t.Fatalf("safe environment rejected: %v", err)
	}
	for _, entry := range []string{
		"HTTP_PROXY=http://127.0.0.1:8080",
		"https_proxy=",
		"HtTp_PrOxY=http://127.0.0.1:8080",
		"ALL_PROXY=socks5://127.0.0.1:1080",
		"No_Proxy=*",
		"FTP_PROXY=http://127.0.0.1:21",
		"proxy=http://127.0.0.1:8080",
	} {
		err := validateRunnerProxyEnv([]string{"PATH=/bin", entry, "OTHER=value"})
		if err == nil {
			t.Errorf("validateRunnerProxyEnv accepted %q", entry)
			continue
		}
		if strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "socks5://") || strings.Contains(err.Error(), "*") {
			t.Errorf("validateRunnerProxyEnv leaked value for %q: %v", entry, err)
		}
	}
}

func TestChildEnvSanitizedAndDoesNotInheritRunnerEnv(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("http_proxy", "http://127.0.0.1:9")
	t.Setenv("UNRELATED_SECRET", "must-not-leak")

	s := testSuite()
	env, err := s.mergeEnv("timer", map[string]string{"TIMER_WORKER_INTERVAL_MS": "60000"})
	if err != nil {
		t.Fatalf("mergeEnv with runner proxies set: %v", err)
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "UNRELATED_SECRET"} {
		if _, ok := env[key]; ok {
			t.Fatalf("runner variable %s leaked into child env", key)
		}
	}
	if got := envList(env); len(got) != 14 {
		t.Fatalf("child env has %d entries, want 14: %v", len(got), got)
	}
	for _, entry := range envList(env) {
		upper := strings.ToUpper(entry)
		if strings.HasPrefix(upper, "HTTP_PROXY=") || strings.HasPrefix(upper, "HTTPS_PROXY=") || strings.HasPrefix(upper, "ALL_PROXY=") || strings.HasPrefix(upper, "NO_PROXY=") {
			t.Fatalf("proxy entry leaked into child env list: %q", entry)
		}
		if strings.HasPrefix(entry, "UNRELATED_SECRET=") {
			t.Fatalf("unrelated runner env leaked: %q", entry)
		}
	}
}

func TestEndpointValidationLocalProviderRules(t *testing.T) {
	s := testSuite()
	valid := []map[string]string{
		{"POLARSH_API_BASE_URL": "http://127.0.0.1:8080"},
		{"POLARSH_API_BASE_URL": "https://localhost:8443/path"},
		{"POLARSH_API_BASE_URL": "http://[::1]:8080"},
		{"SOME_WS_URL": "wss://127.0.0.1:8443/socket"},
		{"QDRANT_HOST": "127.0.0.1"},
		{"QDRANT_HOST": "::1"},
		{"QDRANT_HOST": "[::1]:6333"},
		{"QDRANT_HOST": "localhost"},
		{"S3_ENDPOINT": "127.0.0.1:9000"},
		{"S3_ENDPOINT": "localhost"},
		{"S3_ENDPOINT_URL": "http://127.0.0.1:9000"},
	}
	for index, env := range valid {
		if _, err := s.mergeEnv("timer", env); err != nil {
			t.Errorf("valid loopback case %d rejected: %v", index, env)
		}
	}

	invalid := []map[string]string{
		{"POLARSH_API_BASE_URL": "https://api.polar.sh"},
		{"POLARSH_API_BASE_URL": "http://10.0.0.1:8080"},
		{"POLARSH_API_BASE_URL": "http://127.0.0.1.evil.example:8080"},
		{"POLARSH_API_BASE_URL": "http://2130706433:8080"},
		{"POLARSH_API_BASE_URL": "http://user:pass@127.0.0.1:8080"},
		{"POLARSH_API_BASE_URL": "file:///tmp/secret"},
		{"POLARSH_API_BASE_URL": "ftp://127.0.0.1/file"},
		{"POLARSH_API_BASE_URL": "//127.0.0.1:8080"},
		{"POLARSH_API_BASE_URL": "http://127.0.0.1:0"},
		{"POLARSH_API_BASE_URL": "http://127.0.0.1:65536"},
		{"POLARSH_API_BASE_URL": "http://127.0.0.1:"},
		{"POLARSH_API_BASE_URL": "http://127.0.0.1:abc"},
		{"QDRANT_HOST": "qdrant"},
		{"QDRANT_HOST": "10.0.0.5"},
		{"QDRANT_HOST": "127.0.0.1.evil.example"},
		{"QDRANT_HOST": "127.0.0.1:bad"},
		{"QDRANT_HOST": "127.0.0.1:99999"},
		{"QDRANT_HOST": "127.0.0.1:80,evil.example:80"},
		{"QDRANT_HOST": "[::1"},
		{"S3_ENDPOINT": "s3.amazonaws.com"},
		{"S3_ENDPOINT": "http://s3.amazonaws.com"},
		{"GROWTH_URL": "http://dima-growth:3212"},
	}
	for index, env := range invalid {
		if _, err := s.mergeEnv("timer", env); err == nil {
			t.Errorf("invalid case %d unexpectedly accepted: %v", index, env)
		}
	}
}

func TestValidationErrorsDoNotLeakSecrets(t *testing.T) {
	secrets := []string{"super-secret-token", "polar-secret", "mongo-secret", "redis-secret"}
	checkNoSecret := func(label string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s unexpectedly succeeded", label)
		}
		for _, secret := range secrets {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("%s error leaked %q: %v", label, secret, err)
			}
		}
	}

	_, err := parseMongoURI("mongodb://user:super-secret-token@mongo:27017/cron_go_lab_fixture")
	checkNoSecret("mongo credentials", err)
	_, err = parseMongoURI("mongodb://mongo:27017/cron_go_lab_fixture%zzmongo-secret")
	checkNoSecret("mongo invalid path escape", err)
	_, err = parseMongoURI("mongodb://mongo:27017/cron_go_lab_fixture?bad=%zzmongo-secret")
	checkNoSecret("mongo invalid query escape", err)
	_, err = parseMongoURI("mongodb://mongo-secret:27017/cron_go_lab_fixture")
	checkNoSecret("mongo host", err)

	s := testSuite()
	_, err = s.mergeEnv("timer", map[string]string{"POLARSH_API_BASE_URL": "http://user:polar-secret@127.0.0.1:8080"})
	checkNoSecret("url credentials", err)
	_, err = s.mergeEnv("timer", map[string]string{"POLARSH_API_BASE_URL": "http://127.0.0.1:%zzpolar-secret"})
	checkNoSecret("url invalid escape", err)
	_, err = s.mergeEnv("timer", map[string]string{"POLARSH_API_BASE_URL": "http://polar-secret.evil.example"})
	checkNoSecret("url external host", err)
	_, err = s.mergeEnv("timer", map[string]string{"QDRANT_HOST": "polar-secret@127.0.0.1"})
	checkNoSecret("host malformed", err)
	_, err = s.mergeEnv("timer", map[string]string{"QDRANT_HOST": "polar-secret"})
	checkNoSecret("host external", err)

	base := map[string]string{
		"SAAS_TARGET":    Target,
		"MONGO_URI":      "mongodb://mongo:27017/cron_go_lab_fixture",
		"DRAGONFLY_HOST": "redis",
	}
	withPassword := map[string]string{
		"SAAS_TARGET": base["SAAS_TARGET"], "MONGO_URI": base["MONGO_URI"], "DRAGONFLY_HOST": base["DRAGONFLY_HOST"],
		"DRAGONFLY_PASSWORD": "redis-secret",
	}
	_, err = loadFixtureConfig(mapLookup(withPassword))
	checkNoSecret("redis password", err)
	withMongoSecret := map[string]string{
		"SAAS_TARGET": base["SAAS_TARGET"], "DRAGONFLY_HOST": base["DRAGONFLY_HOST"],
		"MONGO_URI": "mongodb://user:mongo-secret@mongo:27017/cron_go_lab_fixture",
	}
	_, err = loadFixtureConfig(mapLookup(withMongoSecret))
	checkNoSecret("mongo uri secret", err)
}

func TestFailureReportSanitizesMultilineAndSecrets(t *testing.T) {
	s := testSuite()
	s.rememberEnvironment(map[string]string{
		"POLARSH_OAT":           "polar-oat-secret-123",
		"EMAIL_AUTH_JWT_SECRET": "jwt-secret-ñ秘密😀",
		"S3_ACCESS_KEY":         "access-secret-456",
		"CLIENT_ID":             "visible-client-id",
	})
	secrets := s.secretValues()
	raw := "line1\nok timer (1ms)\x00polar-oat-secret-123 jwt-secret-ñ秘密😀 access-secret-456 visible-client-id " + string([]byte{0xff}) + "\r\nline2"
	got := sanitizeFailureText(raw, secrets)
	if strings.ContainsAny(got, "\r\n\x00") {
		t.Fatalf("sanitized failure retained control characters: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("sanitized failure is not valid UTF-8: %q", got)
	}
	for _, secret := range []string{"polar-oat-secret-123", "jwt-secret-ñ秘密😀", "access-secret-456"} {
		if strings.Contains(got, secret) {
			t.Fatalf("sanitized failure leaked %q: %q", secret, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") || !strings.Contains(got, "visible-client-id") {
		t.Fatalf("unexpected sanitized failure: %q", got)
	}

	var buf bytes.Buffer
	writeWorkerLine(&buf, "timer", 15*time.Millisecond, nil, nil)
	if buf.String() != "ok timer (15ms)\n" {
		t.Fatalf("success line = %q", buf.String())
	}
	buf.Reset()
	writeWorkerLine(&buf, "timer", 15*time.Millisecond,
		errors.New("boom\nok timer (1ms)\nSECRET-TOKEN\r\nsecond line"), []string{"SECRET-TOKEN"})
	line := buf.String()
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Fatalf("failure line must be exactly one line: %q", line)
	}
	if !strings.HasPrefix(line, "FAIL timer (15ms): ") {
		t.Fatalf("failure attribution = %q", line)
	}
	if strings.Contains(line, "SECRET-TOKEN") || strings.Contains(line, "SECRET") {
		t.Fatalf("failure line leaked secret: %q", line)
	}
	if !strings.Contains(line, "[REDACTED]") {
		t.Fatalf("failure line did not mark redaction: %q", line)
	}

	var summary bytes.Buffer
	writeSummaryLine(&summary, 31, 0)
	if summary.String() != "31 passed, 0 failed\n" {
		t.Fatalf("summary line = %q", summary.String())
	}
}

func TestSanitizeFailureTextTruncatesOnRuneBoundary(t *testing.T) {
	prefix := strings.Repeat("a", maxFailureReportBytes-1)
	text := prefix + "😀" + strings.Repeat("tail", 100)
	cut := truncateUTF8Prefix(text, maxFailureReportBytes)
	if len(cut) > maxFailureReportBytes || !utf8.ValidString(cut) {
		t.Fatalf("truncated prefix invalid: len=%d valid=%v", len(cut), utf8.ValidString(cut))
	}
	if cut != prefix {
		t.Fatalf("truncated prefix should drop split emoji, got len=%d", len(cut))
	}
	sanitized := sanitizeFailureText(text, nil)
	if len(sanitized) > maxFailureReportBytes+len(" [truncated]") || !utf8.ValidString(sanitized) {
		t.Fatalf("sanitized truncation invalid: len=%d valid=%v", len(sanitized), utf8.ValidString(sanitized))
	}
}

func TestInvokeTestRequiresRealBinaryExecution(t *testing.T) {
	ctx := context.Background()
	s := testSuite()
	err := invokeTest(ctx, "timer", func(context.Context, *Suite) error { return nil }, s)
	if err == nil || !strings.Contains(err.Error(), "did not execute real") {
		t.Fatalf("injected-only test must fail: %v", err)
	}

	s.recordExecutionAttempt(execPlan{worker: "timer", args: []string{"--worker", "timer", "--dry-run", "--once"}, dryRun: true})
	if total, once := s.executionAttempts(); total != 1 || once != 0 {
		t.Fatalf("dry-run counts total=%d once=%d", total, once)
	}
	err = invokeTest(ctx, "timer", func(context.Context, *Suite) error { return nil }, s)
	if err == nil || !strings.Contains(err.Error(), "only attempted --dry-run") {
		t.Fatalf("dry-run-only test must fail: %v", err)
	}

	s.recordExecutionAttempt(execPlan{worker: "timer", args: []string{"--worker", "timer", "--once"}})
	if total, once := s.executionAttempts(); total != 2 || once != 1 {
		t.Fatalf("real attempt counts total=%d once=%d", total, once)
	}
	if err := invokeTest(ctx, "timer", func(context.Context, *Suite) error { return nil }, s); err != nil {
		t.Fatalf("real-executed test failed: %v", err)
	}

	other := testSuite()
	other.recordExecutionAttempt(execPlan{worker: "goals", args: []string{"--worker", "goals", "--once"}})
	if err := invokeTest(ctx, "timer", func(context.Context, *Suite) error { return nil }, other); err == nil {
		t.Fatal("attempt for another worker must not count")
	}
}

func TestExecRejectsUnsafeEnvBeforeLaunch(t *testing.T) {
	s := testSuite()
	s.DB = new(mongo.Database)
	s.Redis = new(redis.Client)
	cases := []map[string]string{
		{"HTTP_PROXY": "http://127.0.0.1:8080"},
		{"HTTPS_PROXY": "http://127.0.0.1:8080"},
		{"ALL_PROXY": "socks5://127.0.0.1:1080"},
		{"POLARSH_API_BASE_URL": "https://api.polar.sh"},
		{"QDRANT_HOST": "qdrant"},
		{"MONGO_URI": "mongodb://mongo:27017/cron_go_lab_other"},
	}
	for index, env := range cases {
		if _, err := s.Exec(context.Background(), RunOptions{Env: env}); err == nil {
			t.Errorf("unsafe env case %d unexpectedly accepted: %v", index, env)
		}
		if total, once := s.executionAttempts(); total != 0 || once != 0 {
			t.Fatalf("validation rejection case %d counted as execution: total=%d once=%d", index, total, once)
		}
	}
}

func TestExecRecordsAttemptOnlyAfterStartSucceeds(t *testing.T) {
	ctx := context.Background()
	s := testSuite()
	s.DB = new(mongo.Database)
	s.Redis = new(redis.Client)
	s.binaryPath = "/nonexistent/cron-go-lab-start-failure"
	res, err := s.Exec(ctx, RunOptions{Timeout: MinTimeout})
	if err == nil {
		t.Fatal("failed process start must return an error")
	}
	if res.ExitCode != -1 || res.TimedOut {
		t.Fatalf("unexpected failed-start result: %+v", res)
	}
	if total, once := s.executionAttempts(); total != 0 || once != 0 {
		t.Fatalf("failed launch counted as execution: total=%d once=%d", total, once)
	}
	if err := invokeTest(ctx, "timer", func(context.Context, *Suite) error { return nil }, s); err == nil || !strings.Contains(err.Error(), "did not execute real") {
		t.Fatalf("later success must still require real binary coverage: %v", err)
	}

	started := testSuite()
	started.DB = new(mongo.Database)
	started.Redis = new(redis.Client)
	started.binaryPath = os.Args[0]
	res, err = started.Exec(ctx, RunOptions{Timeout: MinTimeout})
	if err != nil {
		t.Fatalf("started process returned framework error: %v", err)
	}
	if res.TimedOut {
		t.Fatalf("started probe timed out: %+v", res)
	}
	if total, once := started.executionAttempts(); total != 1 || once != 1 {
		t.Fatalf("started real --once attempt counts total=%d once=%d, want 1/1", total, once)
	}
}

func TestRecordExecutionAttemptRequiresRealOncePlan(t *testing.T) {
	s := testSuite()
	nonReal := []execPlan{
		{worker: "timer", args: []string{"--worker", "timer", "--dry-run", "--once"}, dryRun: true},
		{worker: "timer", args: []string{"--worker", "timer"}},
		{worker: "timer", args: []string{"--worker", "timer", "--dry-run"}},
		{worker: "timer", args: []string{"--worker", "goals", "--once"}},
	}
	for index, plan := range nonReal {
		s.recordExecutionAttempt(plan)
		if _, once := s.executionAttempts(); once != 0 {
			t.Fatalf("non-real plan %d counted as real --once coverage", index)
		}
	}
	s.recordExecutionAttempt(execPlan{worker: "timer", args: []string{"--worker", "timer", "--once"}})
	if _, once := s.executionAttempts(); once != 1 {
		t.Fatalf("real --once plan coverage = %d, want 1", once)
	}
}

func TestGOMAXPROCSFixedLaunchEnvRejectsOverrides(t *testing.T) {
	s := testSuite()
	for _, value := range []string{"1", "2", "0", "", " 1"} {
		_, err := s.mergeEnv("timer", map[string]string{"GOMAXPROCS": value})
		if err == nil {
			t.Fatalf("mergeEnv accepted GOMAXPROCS override %q", value)
		}
		if !strings.Contains(err.Error(), "GOMAXPROCS") || !strings.Contains(err.Error(), "cannot be overridden") {
			t.Fatalf("GOMAXPROCS override rejection = %v", err)
		}
	}
	if _, err := s.mergeEnv("timer", map[string]string{"gomaxprocs": "2"}); err == nil {
		t.Fatal("mergeEnv accepted lowercase gomaxprocs override")
	}
	t.Setenv("GOMAXPROCS", "8")
	if got := s.BaseEnv()["GOMAXPROCS"]; got != "1" {
		t.Fatalf("BaseEnv GOMAXPROCS = %q, want 1", got)
	}
	plan, err := s.buildExecPlan(RunOptions{})
	if err != nil {
		t.Fatalf("buildExecPlan: %v", err)
	}
	if got := plan.env["GOMAXPROCS"]; got != "1" {
		t.Fatalf("plan GOMAXPROCS = %q, want 1", got)
	}
	s.DB = new(mongo.Database)
	s.Redis = new(redis.Client)
	if _, err := s.Exec(context.Background(), RunOptions{Env: map[string]string{"GOMAXPROCS": "2"}}); err == nil {
		t.Fatal("Exec accepted GOMAXPROCS override")
	}
	if total, once := s.executionAttempts(); total != 0 || once != 0 {
		t.Fatalf("GOMAXPROCS rejection counted as execution: total=%d once=%d", total, once)
	}
}

func TestInProcessSecretsRedactedWithoutBinaryCoverage(t *testing.T) {
	ctx := context.Background()
	s := testSuite()
	token := "synthetic-inprocess-token-ñ😀"
	key := "synthetic-inprocess-key-秘密"
	s.RememberEnvSecrets(map[string]string{
		"POLARSH_OAT":        token,
		"OPENROUTER_API_KEY": key,
		"CLIENT_ID":          "visible-client-id",
	})
	s.RememberSecretValues("Bearer explicit-header-😀")
	if total, once := s.executionAttempts(); total != 0 || once != 0 {
		t.Fatalf("secret registration counted as execution: total=%d once=%d", total, once)
	}
	raw := "early failure Authorization=Bearer " + token + " and Bearer " + key +
		" and Bearer explicit-header-😀 visible-client-id"
	got := sanitizeFailureText(raw, s.secretValues())
	if !utf8.ValidString(got) || !strings.Contains(got, "[REDACTED]") || !strings.Contains(got, "visible-client-id") {
		t.Fatalf("unexpected sanitized in-process failure: %q", got)
	}
	for _, secret := range []string{
		token, key, "Bearer " + token, "Bearer " + key, "explicit-header-😀",
	} {
		if strings.Contains(got, secret) {
			t.Fatalf("sanitized failure leaked %q: %q", secret, got)
		}
	}
	if err := invokeTest(ctx, "timer", func(context.Context, *Suite) error { return nil }, s); err == nil || !strings.Contains(err.Error(), "did not execute real") {
		t.Fatalf("in-process secret registration must not satisfy binary coverage: %v", err)
	}

	cli := testSuite()
	cli.DB = new(mongo.Database)
	cli.Redis = new(redis.Client)
	if _, err := cli.Exec(ctx, RunOptions{Env: map[string]string{
		"POLARSH_OAT":          "early-cli-secret-秘",
		"POLARSH_API_BASE_URL": "https://api.polar.sh",
	}}); err == nil {
		t.Fatal("unsafe CLI env unexpectedly accepted")
	}
	if total, once := cli.executionAttempts(); total != 0 || once != 0 {
		t.Fatalf("CLI validation failure counted as execution: total=%d once=%d", total, once)
	}
	found := false
	for _, secret := range cli.secretValues() {
		if secret == "early-cli-secret-秘" {
			found = true
		}
	}
	if !found {
		t.Fatal("CLI validation failure did not retain synthetic secret for redaction")
	}
}
