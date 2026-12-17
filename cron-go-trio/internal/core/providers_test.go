package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestProcessEnvDryRun(t *testing.T) {
	args := []string{"--worker=domain-events", "--consumer=raid-history-v1", "--dry-run", "--once=false"}
	e := NewEnv(args)
	e.Vars = MapVars{"DRAGONFLY_HOST": "forbidden", "MONGO_URI": "mongodb://forbidden"}
	args[2] = "--once"
	if !e.HasArg("--dry-run") || e.HasArg("--once") {
		t.Fatal("arguments must be cloned and matched exactly")
	}
	if _, err := e.Redis.Client(t.Context(), "test"); !errors.Is(err, ErrDryRun) {
		t.Fatalf("Redis: %v", err)
	}
	if _, err := e.Mongo.Database(t.Context(), "test"); !errors.Is(err, ErrDryRun) {
		t.Fatalf("Mongo: %v", err)
	}
	if _, err := e.HTTP.Do(nil); !errors.Is(err, ErrDryRun) {
		t.Fatalf("HTTP: %v", err)
	}
	startTelemetry(e)
	if e.Metrics.(*telemetry).active.Load() {
		t.Fatal("dry run started telemetry")
	}
	if err := e.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestProcessEnvInvalidConfiguration(t *testing.T) {
	e := NewEnv(nil)
	v := MapVars{}
	e.Vars = v
	if _, err := e.Mongo.Database(t.Context(), "test"); err == nil || !strings.Contains(err.Error(), "MONGO_URI") {
		t.Fatal(err)
	}
	if _, err := e.Redis.Client(t.Context(), "test"); err == nil || !strings.Contains(err.Error(), "DRAGONFLY_HOST") {
		t.Fatal(err)
	}
	v["DRAGONFLY_HOST"] = "host"
	v["DRAGONFLY_PORT"] = "invalid"
	if _, err := e.Redis.Client(t.Context(), "test"); err == nil || !strings.Contains(err.Error(), "DRAGONFLY_PORT") {
		t.Fatal(err)
	}
	if err := e.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Mongo.Database(t.Context(), "test"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatal(err)
	}
}

func TestMongoDatabaseName(t *testing.T) {
	for uri, want := range map[string]string{
		"mongodb://a,b:27017/db?authSource=admin": "db",
		"mongodb+srv://host/":                     "test",
		"mongodb://[::1]:27017?replicaSet=rs0":    "test",
		"mongodb://name:p%40ss@host/%E7%8C%AB":    "猫",
	} {
		got, err := mongoName(uri)
		if err != nil || got != want {
			t.Fatalf("want %q got %q (%v)", want, got, err)
		}
	}
	for _, uri := range []string{"http://h", "mongodb:///bad", "mongodb://a/%xy", "mongodb://host/a/b", "mongodb://host/%00"} {
		if _, err := mongoName(uri); err == nil {
			t.Errorf("accepted %q", uri)
		}
	}
}

func TestRedisConfiguration(t *testing.T) {
	for _, test := range []struct{ host, port, user, password, addr, acl string }{
		{" redis ", " ", "", "", "redis:6379", ""},
		{"10.10.0.23", "6380", "", " p@ss:w/rd%猫 ", "10.10.0.23:6380", "default"},
		{"fd00::23", "", " cron ", "", "[fd00::23]:6379", "cron"},
		{"[::1]", "00001", "cron", "test", "[::1]:1", "cron"},
	} {
		opts, err := RedisOptions(MapVars{"DRAGONFLY_HOST": test.host, "DRAGONFLY_PORT": test.port, "DRAGONFLY_USERNAME": test.user, "DRAGONFLY_PASSWORD": test.password})
		if err != nil {
			t.Fatal(err)
		}
		if opts.Addr != test.addr || opts.Username != test.acl || opts.Password != test.password ||
			(opts.OnConnect != nil) != (test.acl != "" && test.password == "") || opts.MaxRetries != -1 {
			t.Errorf("incorrect options for host %s", test.host)
		}
	}
	for _, host := range []string{"", " ", "redis://10.10.0.23", "host:6379", "user@host", "cache host", "host/0", "[::1]:1"} {
		if _, err := RedisOptions(MapVars{"DRAGONFLY_HOST": host}); err == nil {
			t.Errorf("accepted host %q", host)
		}
	}
	for _, port := range []string{"0", "65536", "1_0", "63a", "-1", "+1", "6379.5", "000001", "undefined"} {
		if _, err := RedisOptions(MapVars{"DRAGONFLY_HOST": "host", "DRAGONFLY_PORT": port}); err == nil {
			t.Errorf("accepted port %q", port)
		}
	}
}

func TestLazySingleConnection(t *testing.T) {
	var l lazy[int]
	var calls atomic.Int32
	transient := errors.New("temporary")
	if _, err := l.get(t.Context(), func() (int, error) { return 0, transient }); !errors.Is(err, transient) {
		t.Fatal(err)
	}
	open := func() (int, error) { calls.Add(1); return 42, nil }
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			n, err := l.get(t.Context(), open)
			if err != nil || n != 42 {
				t.Errorf("got %d %v", n, err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("opened %d times", calls.Load())
	}
	count := 0
	for range 2 {
		if err := l.shutdown(t.Context(), func(n int) error { count += n; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	if count != 42 {
		t.Fatalf("close count %d", count)
	}
}

func TestLazyCanceledWaiter(t *testing.T) {
	var l lazy[int]
	start, finish := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = l.get(t.Context(), func() (int, error) { close(start); <-finish; return 7, nil })
	})
	<-start
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := l.get(ctx, func() (int, error) { t.Error("canceled caller opened a client"); return 0, nil })
	close(finish)
	wg.Wait()
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := (RealClock{}).Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
