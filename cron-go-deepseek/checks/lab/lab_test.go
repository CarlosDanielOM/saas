package lab

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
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
	if plan.timeout != DefaultTimeout || plan.maxOutput != DefaultMaxOutputBytes {
		t.Fatalf("unexpected defaults: timeout=%s max=%d", plan.timeout, plan.maxOutput)
	}
	if len(plan.env) != 12 {
		t.Fatalf("base env has %d entries: %+v", len(plan.env), plan.env)
	}

	plan, err = s.buildExecPlan(RunOptions{Worker: "goals", DryRun: true, Timeout: MinTimeout, MaxOutputBytes: 1024})
	if err != nil {
		t.Fatalf("configured plan: %v", err)
	}
	if got, want := strings.Join(plan.args, " "), "--worker goals --dry-run --once"; got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}
	if plan.timeout != MinTimeout || plan.maxOutput != 1024 {
		t.Fatalf("unexpected configured values: timeout=%s max=%d", plan.timeout, plan.maxOutput)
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
