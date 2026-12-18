// Package core defines process services and the shared bounded worker loop.
package core

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type Worker struct {
	Name, Prefix, EnabledEnv string
	Run                      func(context.Context, *Env) error
}

type Vars interface {
	Get(string) string
	Lookup(string) (string, bool)
}

type Clock interface {
	Now() time.Time
	Sleep(context.Context, time.Duration) error
	After(time.Duration) <-chan time.Time
}

type HTTP interface {
	Do(*http.Request) (*http.Response, error)
}

type Mongo interface {
	Database(ctx context.Context, caller string) (*mongo.Database, error)
}

type Redis interface {
	Client(ctx context.Context, caller string) (*redis.Client, error)
}

type Fields = map[string]any

type Logger interface {
	Info(message string, fields Fields)
	Warn(message string, fields Fields)
	Error(message string, fields Fields)
}

type Metrics interface {
	Observe(kind, name string, value float64, outcome string)
	Flush(context.Context) error
}

// NewEnv takes command arguments excluding argv[0]. A process owns its Env
// and calls Close once after Run. Providers are shared and initialized on use.
type Env struct {
	Args    []string
	Vars    Vars
	Clock   Clock
	HTTP    HTTP
	Mongo   Mongo
	Redis   Redis
	Log     Logger
	Metrics Metrics
	Stdout  io.Writer

	// Optional fixed first export delay for deterministic clock tests.
	// Zero selects a random phase within the first ten seconds.
	TelemetryPhase time.Duration
	// Optional factory for the exporter's dedicated connection. Configure
	// before starting the process. The exporter owns and closes each client.
	NewTelemetryClient func(*redis.Options) TelemetryClient
}

type Phases = map[string]float64 // milliseconds
type Health = map[string]any     // numbers, booleans or nil

// Failed marks a completed but partially failed pass. A non-nil pass error
// instead means the pass aborted. Phases may be returned in either case.
type Outcome struct {
	Events int
	Failed bool
	Phases Phases
	Ready  bool // optional pacing hint, independent of Events
}

type Runtime struct {
	Pass   func(context.Context) (Outcome, error)
	Delay  func(*Outcome) time.Duration          // nil outcome on pass error
	Health func(context.Context) (Health, error) // optional
	Close  func(context.Context) error           // optional, worker-owned resources only
}

const (
	Exit  = "exit"
	Retry = "retry"
)

type Spec struct {
	Name, Prefix, BatchMetric, DryRun string
	OnFailure                         string // Exit or Retry
	Watchdog                          time.Duration
	Setup                             func(context.Context) (Runtime, error)
}
