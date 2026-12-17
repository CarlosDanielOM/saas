// Package analytics ports stream sessions, their metrics, the subscription
// ledger, viewer snapshot sampling, timeline moments and the
// stream-timeline-v1 / stream-analytics-v1 consumers from dimabot bb6f4075.
package analytics

import (
	"context"
	"math"
	"math/big"
	"time"

	"dimacron/internal/activity"
	"dimacron/internal/core"
	"dimacron/internal/domain"
	"dimacron/internal/queue"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Twitch is the shared Twitch client surface these jobs use.
type Twitch interface {
	activity.Helix
	LoadAccounts(ctx context.Context) error
	Streamers(ctx context.Context) ([]string, error)
}

// Growth receives confirmed stream effects (best effort, never fails a caller).
type Growth interface {
	RecordStreamEnded(channel, streamID string, startedAt, endedAt time.Time, platform ...string)
	RecordStreamConfirmed(channel, streamID string, capturedAt time.Time)
	RecordOnlineObserved(channel string, event domain.Event)
	// Close drains queued growth effects once at process exit.
	Close(ctx context.Context) error
}

// Deps are the shared services, injected for offline tests.
type Deps struct {
	Twitch Twitch
	Growth Growth
	// Summary is enqueueStreamMemorySummaryJob, Clip enqueueClipRecommendationJob.
	Summary func(ctx context.Context, in queue.SummaryInput) (queue.ProducerResult, error)
	Clip    func(ctx context.Context, in queue.ClipInput) (queue.ProducerResult, error)
	// Publish sends one Valkey pub/sub message (the widget feed).
	Publish func(ctx context.Context, channel, message string) error
}

// Service binds the analytics operations to one process Env.
type Service struct {
	env  *core.Env
	deps Deps
	// lastRetentionCleanup is process state, like the module variable.
	lastRetentionCleanup time.Time
}

// New uses the shared Twitch, growth and queue clients. It does no I/O.
func New(env *core.Env) *Service { return NewWith(env, defaultDeps(env)) }

// NewWith injects dependencies.
func NewWith(env *core.Env, deps Deps) *Service { return &Service{env: env, deps: deps} }

// LoadAccounts is TwitchStreamers.getTwitchAccountsFromDB; the shared
// client already logs a failure.
func (s *Service) LoadAccounts(ctx context.Context) error { return s.deps.Twitch.LoadAccounts(ctx) }

// Close drains the growth producer.
func (s *Service) Close(ctx context.Context) error { return s.deps.Growth.Close(ctx) }

func (s *Service) now() time.Time { return activity.Millis(s.env.Clock.Now()) }

func (s *Service) logError(function string, fields core.Fields) {
	f := core.Fields{"function": function}
	for k, v := range fields {
		f[k] = v
	}
	s.env.Log.Error("Error in "+function, f)
}

// toFixed1 is Number(x.toFixed(1)): the exact binary value rounded to one
// decimal, a tie choosing the larger magnitude.
func toFixed1(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) >= 1e21 {
		return x
	}
	sign := 1.0
	if x < 0 {
		sign, x = -1, -x
	}
	scaled := new(big.Float).SetPrec(200).SetFloat64(x)
	scaled.Mul(scaled, big.NewFloat(10))
	whole, _ := scaled.Int(nil)
	rest := new(big.Float).SetPrec(200).Sub(scaled, new(big.Float).SetPrec(200).SetInt(whole))
	if rest.Cmp(big.NewFloat(0.5)) >= 0 {
		whole.Add(whole, big.NewInt(1))
	}
	n, _ := new(big.Float).SetInt(whole).Float64()
	return sign * n / 10
}

// durationMinutes is getDurationMinutes.
func durationMinutes(startedAt, endedAt time.Time) float64 {
	ms := math.Max(0, float64(endedAt.UnixMilli()-startedAt.UnixMilli()))
	return toFixed1(ms / 60000)
}

// toDate is the source's toDate for optional string inputs: missing or
// invalid means now.
func (s *Service) toDate(raw string) time.Time {
	if raw == "" {
		return s.now()
	}
	if t, ok := activity.ParseDate(raw); ok {
		return t
	}
	return s.now()
}

// toPositiveInteger is the source helper for numeric inputs.
func toPositiveInteger(v any, fallback float64) float64 {
	n := jsNumberOf(v)
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return fallback
	}
	return math.Max(0, activity.JSRound(n))
}

// jsNumberOf is Number(value) for decoded JSON/BSON values.
func jsNumberOf(v any) float64 {
	switch x := v.(type) {
	case nil:
		return math.NaN() // undefined; callers apply ?? defaults first
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		return activity.JSNumber(x)
	case time.Time:
		return float64(x.UnixMilli())
	}
	if n, ok := activity.Float(v); ok {
		return n
	}
	if a, ok := v.(bson.A); ok {
		// Number([]) is 0 and Number([x]) is Number(String(x)).
		switch len(a) {
		case 0:
			return 0
		case 1:
			if a[0] == nil {
				return 0
			}
			return activity.JSNumber(activity.JSString(a[0]))
		}
	}
	return math.NaN()
}

// numberField is Number(record[key]): a missing key is undefined (NaN) and an
// explicit null is 0.
func numberField(record bson.M, key string) float64 {
	v, ok := record[key]
	if !ok {
		return math.NaN()
	}
	if v == nil {
		return 0
	}
	return jsNumberOf(v)
}

func finite(n float64) bool { return !math.IsNaN(n) && !math.IsInf(n, 0) }
