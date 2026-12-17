package core

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"time"
)

type processVars struct{}

func (processVars) Get(key string) string            { return os.Getenv(key) }
func (processVars) Lookup(key string) (string, bool) { return os.LookupEnv(key) }

// MapVars is an explicit, process-independent configuration for offline callers.
type MapVars map[string]string

func (m MapVars) Get(key string) string            { return m[key] }
func (m MapVars) Lookup(key string) (string, bool) { v, ok := m[key]; return v, ok }

type RealClock struct{}

func (RealClock) Now() time.Time                         { return time.Now() }
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }
func (RealClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (e *Env) HasArg(flag string) bool { return slices.Contains(e.Args, flag) }

var ErrDryRun = errors.New("external operation disabled in dry run")

func NewEnv(args []string) *Env {
	e := &Env{Args: slices.Clone(args), Vars: processVars{}, Clock: RealClock{}, Stdout: os.Stdout}
	metrics := newTelemetry(e)
	e.Metrics = metrics
	e.Log = newLogger(os.Stderr, metrics)
	e.Mongo = &mongoProvider{env: e}
	e.Redis = &redisProvider{env: e}
	transport := http.DefaultTransport
	if base, ok := transport.(*http.Transport); ok {
		transport = base.Clone()
	}
	e.HTTP = &httpService{env: e, client: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	return e
}

// DrainTelemetry stops the process sampler and drains the owned exporter.
// Repeated drains after core.Run or before Close are harmless.
func (e *Env) DrainTelemetry(ctx context.Context) error {
	if t, ok := e.Metrics.(*telemetry); ok {
		t.close(ctx)
	}
	return nil
}

// Close drains pending telemetry and disconnects initialized providers.
// Injected services remain owned by the caller.
func (e *Env) Close(ctx context.Context) error {
	err := e.DrainTelemetry(ctx)
	if m, ok := e.Mongo.(*mongoProvider); ok {
		err = errors.Join(err, m.close(ctx))
	}
	if r, ok := e.Redis.(*redisProvider); ok {
		err = errors.Join(err, r.close(ctx))
	}
	if h, ok := e.HTTP.(*httpService); ok {
		h.client.CloseIdleConnections()
	}
	return err
}
