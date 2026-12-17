package domainevents

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

// expectedConsumerOrder is the exact dimabot/src/domain_events/
// domain_event_consumers.ts registry order and single binary consumer route.
var expectedConsumerOrder = []string{
	"raid-history-v1",
	"stream-timeline-v1",
	"channel-goals-v1",
	"goal-custom-contributions-v1",
	"widget-actions-v1",
	"overlay-interactions-v1",
	"follow-defense-v1",
	"stream-analytics-v1",
	"stream-operations-v1",
	"chat-announcements-v1",
	"account-health-notifications-v1",
	"polar-plan-v1",
	"polar-credits-v1",
	"polar-rewards-v1",
	"polar-gifts-v1",
}

func TestBuildHandlersExactRegistryKeysAndUniqueHandlers(t *testing.T) {
	if got := ConsumerIDs(); !reflect.DeepEqual(got, expectedConsumerOrder) {
		t.Fatalf("registry order = %v, want %v", got, expectedConsumerOrder)
	}
	env := &platform.Env{Vars: platform.MapVars{}, Clock: platform.RealClock{}}
	handlers := buildHandlers(env)
	if len(handlers) != len(expectedConsumerOrder) {
		t.Fatalf("buildHandlers returned %d handlers, want %d", len(handlers), len(expectedConsumerOrder))
	}
	for _, key := range expectedConsumerOrder {
		handler, ok := handlers[key]
		if !ok {
			t.Fatalf("missing handler for consumer %q", key)
		}
		if handler == nil {
			t.Fatalf("nil handler for consumer %q", key)
		}
	}
	types := make(map[reflect.Type]string, len(handlers))
	pointers := make(map[uintptr]string, len(handlers))
	for _, key := range expectedConsumerOrder {
		handler := handlers[key]
		handlerType := reflect.TypeOf(handler)
		if previous, duplicate := types[handlerType]; duplicate {
			t.Fatalf("consumers %q and %q share handler type %s", previous, key, handlerType)
		}
		types[handlerType] = key
		value := reflect.ValueOf(handler)
		if value.Kind() != reflect.Ptr {
			t.Fatalf("handler for %q is %s, want pointer", key, value.Kind())
		}
		pointer := value.Pointer()
		if previous, duplicate := pointers[pointer]; duplicate {
			t.Fatalf("consumers %q and %q share the same handler instance", previous, key)
		}
		pointers[pointer] = key
	}
	if len(types) != len(expectedConsumerOrder) {
		t.Fatalf("got %d unique handler types, want %d", len(types), len(expectedConsumerOrder))
	}
}

func TestBuildHandlersUsesTSConstructorForEachConsumer(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{}, Clock: platform.RealClock{}}
	handlers := buildHandlers(env)
	expectedTypes := map[string]reflect.Type{
		"raid-history-v1":                 reflect.TypeOf(domain.NewRaidHistoryHandler(nil)),
		"stream-timeline-v1":              reflect.TypeOf(domain.NewStreamTimelineHandler(nil)),
		"channel-goals-v1":                reflect.TypeOf(domain.NewChannelGoalsHandler(nil)),
		"goal-custom-contributions-v1":    reflect.TypeOf(domain.NewGoalCustomContributionsHandler(nil)),
		"widget-actions-v1":               reflect.TypeOf(domain.NewWidgetActionsHandler(nil)),
		"overlay-interactions-v1":         reflect.TypeOf(domain.NewOverlayInteractionsHandler(nil)),
		"follow-defense-v1":               reflect.TypeOf(domain.NewFollowDefenseHandler(nil)),
		"stream-analytics-v1":             reflect.TypeOf(domain.NewStreamAnalyticsHandler(nil)),
		"stream-operations-v1":            reflect.TypeOf(domain.NewStreamOperationsHandler(nil)),
		"chat-announcements-v1":           reflect.TypeOf(domain.NewChatAnnouncementsHandler(nil)),
		"account-health-notifications-v1": reflect.TypeOf(domain.NewAccountHealthNotificationsHandler(nil)),
		"polar-plan-v1":                   reflect.TypeOf(domain.NewPolarPlanHandler(nil)),
		"polar-credits-v1":                reflect.TypeOf(domain.NewPolarCreditsHandler(nil)),
		"polar-rewards-v1":                reflect.TypeOf(domain.NewPolarRewardsHandler(nil)),
		"polar-gifts-v1":                  reflect.TypeOf(domain.NewPolarGiftsHandler(nil)),
	}
	for _, key := range expectedConsumerOrder {
		handler := handlers[key]
		if handler == nil {
			t.Fatalf("missing handler for %q", key)
		}
		if got := reflect.TypeOf(handler); got != expectedTypes[key] {
			t.Fatalf("consumer %q handler type = %s, want TS dispatch handler %s", key, got, expectedTypes[key])
		}
	}
}

func TestBuildHandlersPerformsNoIOAndKeepsDependenciesLazy(t *testing.T) {
	recorder := &invocationRecorder{}
	env := recorderEnv(recorder)
	handlers := buildHandlers(env)
	if len(handlers) != len(expectedConsumerOrder) {
		t.Fatalf("buildHandlers returned %d handlers, want %d", len(handlers), len(expectedConsumerOrder))
	}
	recorder.assertNone(t, "buildHandlers construction")

	// A guard-rejected envelope must not resolve any lazy platform dependency.
	ignored := domain.Envelope{
		EventKey:      "test:ignored",
		Source:        "ignored-source",
		SourceEventID: "ignored-source-event",
		Type:          "ignored.type",
		Topic:         domain.TopicTelemetry,
		SchemaVersion: 1,
		Payload:       bson.M{},
		Metadata:      bson.M{},
	}
	keys := make([]string, 0, len(handlers))
	for key := range handlers {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := handlers[key].Handle(context.Background(), ignored); err != nil {
			t.Fatalf("consumer %q rejected unrelated envelope with error: %v", key, err)
		}
	}
	recorder.assertNone(t, "guard-rejected dispatch")
}

func TestBuildHandlersAllowsNilIntegrationsWithoutIO(t *testing.T) {
	env := &platform.Env{Vars: platform.MapVars{}, Clock: platform.RealClock{}}
	handlers := buildHandlers(env)
	if len(handlers) != len(expectedConsumerOrder) {
		t.Fatalf("buildHandlers returned %d handlers, want %d", len(handlers), len(expectedConsumerOrder))
	}
	for _, key := range expectedConsumerOrder {
		if handlers[key] == nil {
			t.Fatalf("handler %q is nil with nil integrations", key)
		}
	}
}

type invocationRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *invocationRecorder) record(call string) {
	r.mu.Lock()
	r.calls = append(r.calls, call)
	r.mu.Unlock()
}

func (r *invocationRecorder) assertNone(t *testing.T, phase string) {
	t.Helper()
	r.mu.Lock()
	calls := append([]string(nil), r.calls...)
	r.mu.Unlock()
	if len(calls) > 0 {
		t.Fatalf("%s performed unexpected I/O: %v", phase, calls)
	}
}

var errNoIO = errors.New("unexpected platform I/O")

type recordingMongo struct{ recorder *invocationRecorder }

func (m recordingMongo) Database(context.Context, string) (*mongo.Database, error) {
	m.recorder.record("mongo.database")
	return nil, errNoIO
}

type recordingCache struct{ recorder *invocationRecorder }

func (c recordingCache) Client(context.Context, string) (redis.UniversalClient, error) {
	c.recorder.record("cache.client")
	return nil, errNoIO
}

type recordingDoer struct{ recorder *invocationRecorder }

func (d recordingDoer) Do(*http.Request) (*http.Response, error) {
	d.recorder.record("http.do")
	return nil, errNoIO
}

type recordingTwitch struct{ recorder *invocationRecorder }

func (t recordingTwitch) Helix(context.Context, platform.TwitchAuth, string, string, url.Values, any) (platform.HelixResponse, error) {
	t.recorder.record("twitch.helix")
	return platform.HelixResponse{}, errNoIO
}

type recordingPolar struct{ recorder *invocationRecorder }

func (p recordingPolar) SendAIUsage(context.Context, platform.AIUsage) (platform.Delivery, error) {
	p.recorder.record("polar.send")
	return platform.Delivery{}, errNoIO
}

func (p recordingPolar) FlushAIUsage(context.Context, string) (platform.Delivery, error) {
	p.recorder.record("polar.flush")
	return platform.Delivery{}, errNoIO
}

func (p recordingPolar) RetentionTier(context.Context, string) (string, error) {
	p.recorder.record("polar.retention")
	return "", errNoIO
}

type recordingGrowth struct{ recorder *invocationRecorder }

func (g recordingGrowth) Heartbeat(context.Context) error {
	g.recorder.record("growth.heartbeat")
	return errNoIO
}

func (g recordingGrowth) DrainRuntime(context.Context) (platform.GrowthDrain, error) {
	g.recorder.record("growth.drain")
	return platform.GrowthDrain{}, errNoIO
}

func (g recordingGrowth) SyncCommercial(context.Context, time.Time, time.Duration) (platform.GrowthCommercial, error) {
	g.recorder.record("growth.commercial")
	return platform.GrowthCommercial{}, errNoIO
}

func (g recordingGrowth) DeliveryHealth(context.Context) (map[string]any, error) {
	g.recorder.record("growth.delivery_health")
	return nil, errNoIO
}

func (g recordingGrowth) CommercialHealth(context.Context) (map[string]any, error) {
	g.recorder.record("growth.commercial_health")
	return nil, errNoIO
}

type recordingLogger struct{ recorder *invocationRecorder }

func (l recordingLogger) Log(context.Context, string, string, string, map[string]any, platform.LogOptions) error {
	l.recorder.record("log.write")
	return errNoIO
}

type recordingMetrics struct{ recorder *invocationRecorder }

func (m recordingMetrics) Observe(string, string, float64, string, string) {
	m.recorder.record("metrics.observe")
}

func (m recordingMetrics) Batch(string, string, int, time.Duration, bool, map[string]float64) {
	m.recorder.record("metrics.batch")
}

func (m recordingMetrics) Health(string, map[string]any, *time.Duration) {
	m.recorder.record("metrics.health")
}

func (m recordingMetrics) Close(context.Context) error {
	m.recorder.record("metrics.close")
	return errNoIO
}

type recordingClock struct{ recorder *invocationRecorder }

func (c recordingClock) Now() time.Time {
	c.recorder.record("clock.now")
	return time.Unix(0, 0).UTC()
}

func (c recordingClock) After(time.Duration) <-chan time.Time {
	c.recorder.record("clock.after")
	return nil
}

func (c recordingClock) Sleep(context.Context, time.Duration) error {
	c.recorder.record("clock.sleep")
	return errNoIO
}

func recorderEnv(recorder *invocationRecorder) *platform.Env {
	return &platform.Env{
		Name:    "domain-events",
		Prefix:  "domain_events",
		Vars:    platform.MapVars{},
		Log:     recordingLogger{recorder: recorder},
		Metrics: recordingMetrics{recorder: recorder},
		Clock:   recordingClock{recorder: recorder},
		Mongo:   recordingMongo{recorder: recorder},
		Cache:   recordingCache{recorder: recorder},
		HTTP:    recordingDoer{recorder: recorder},
		Twitch:  recordingTwitch{recorder: recorder},
		Polar:   recordingPolar{recorder: recorder},
		Growth:  recordingGrowth{recorder: recorder},
	}
}
