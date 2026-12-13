package main

import (
	"strings"
	"testing"
)

const (
	testIngestKey = "ingest-key-0123456789abcdefghijklmnopqrstuv"
	testReadKey   = "read-key-0123456789abcdefghijklmnopqrstuvwxyz"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadConfig(t *testing.T) {
	good := map[string]string{
		envDatabase:  "postgres://growth:secretpw@db:5432/growth",
		envIngestKey: testIngestKey,
		envReadKey:   testReadKey,
	}
	c, err := loadConfig(envMap(good))
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if c.IngestKey != testIngestKey || c.ReadKey != testReadKey {
		t.Fatal("keys not loaded")
	}

	bad := map[string]func(m map[string]string){
		"missing database":   func(m map[string]string) { delete(m, envDatabase) },
		"missing ingest key": func(m map[string]string) { delete(m, envIngestKey) },
		"missing read key":   func(m map[string]string) { delete(m, envReadKey) },
		"short ingest key":   func(m map[string]string) { m[envIngestKey] = strings.Repeat("x", 31) },
		"short read key":     func(m map[string]string) { m[envReadKey] = strings.Repeat("y", 31) },
		"huge key":           func(m map[string]string) { m[envReadKey] = strings.Repeat("y", 513) },
		"same keys":          func(m map[string]string) { m[envReadKey] = testIngestKey },
		"key with space":     func(m map[string]string) { m[envIngestKey] = testIngestKey + " x" },
		"key with newline":   func(m map[string]string) { m[envIngestKey] = testIngestKey + "\n" },
		"key non-ascii":      func(m map[string]string) { m[envReadKey] = testReadKey + "é" },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			m := map[string]string{}
			for k, v := range good {
				m[k] = v
			}
			mutate(m)
			_, err := loadConfig(envMap(m))
			if err == nil {
				t.Fatal("accepted invalid config")
			}
			for _, v := range m {
				if v != "" && strings.Contains(err.Error(), v) {
					t.Fatalf("error %q echoes a configured value", err)
				}
			}
		})
	}
}

func TestPoolConfig(t *testing.T) {
	cfg, err := poolConfig("postgres://growth:secretpw@db:5432/growth")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns > 8 || cfg.ConnConfig.RuntimeParams["statement_timeout"] == "" {
		t.Error("pool must be small and have a statement timeout")
	}
	_, err = poolConfig("postgres://growth:secretpw@db:notaport/growth")
	if err == nil || strings.Contains(err.Error(), "secretpw") {
		t.Fatalf("bad DSN: err=%v", err)
	}
}
