package metrics

import (
	"context"
	"errors"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	telemetryInbox    = "observability:v1:inbox"
	telemetryOverflow = "observability:v1:overflow"
	telemetryCaller   = "observability"
	telemetryService  = "cron"
	maxMetrics        = 2000
	maxSpans          = 300
	maxLogs           = 100
	maxPayloadBytes   = 256000
	sampleInterval    = 10 * time.Second
	flushTimeout      = 1800 * time.Millisecond
	connectTimeout    = time.Second
	enqueueScript     = `local n=redis.call('LPUSH',KEYS[1],ARGV[1]); local dropped=math.max(0,n-100); redis.call('LTRIM',KEYS[1],0,99); if dropped>0 then redis.call('INCRBY',KEYS[2],dropped) end; redis.call('EXPIRE',KEYS[1],3600); return dropped`
)

var errNoCache = errors.New("telemetry cache unavailable")

type metricKey struct {
	at      int64
	kind    string
	name    string
	channel string
	outcome string
}

type metricRow struct {
	At        int64     `json:"at"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Channel   string    `json:"channel"`
	Outcome   string    `json:"outcome"`
	Count     int64     `json:"count"`
	Sum       float64   `json:"sum"`
	Max       float64   `json:"max"`
	Histogram [16]int64 `json:"histogram"`
}

type telemetryEnvelope struct {
	Version  int             `json:"version"`
	ID       string          `json:"id"`
	Service  string          `json:"service"`
	Instance string          `json:"instance"`
	At       int64           `json:"at"`
	Metrics  []metricRow     `json:"metrics"`
	Spans    []telemetrySpan `json:"spans"`
	Logs     []telemetryLog  `json:"logs"`
}

type telemetryCache interface {
	Eval(ctx context.Context, script string, keys []string, args ...any) error
}

type telemetryCacheFunc func(ctx context.Context, script string, keys []string, args ...any) error

func (f telemetryCacheFunc) Eval(ctx context.Context, script string, keys []string, args ...any) error {
	return f(ctx, script, keys, args...)
}

type telemetry struct {
	env          *platform.Env
	enabled      bool
	processName  string
	instance     string
	loadClient   func(context.Context) (telemetryCache, error)
	runtimeStats runtimeStatsSource

	mu        sync.Mutex
	metrics   map[metricKey]*metricRow
	spans     []telemetrySpan
	logs      []telemetryLog
	dropped   atomic.Uint64
	flushing  bool
	flushDone chan struct{}

	closing       atomic.Bool
	closedCh      chan struct{}
	closeOnce     sync.Once
	closeFinal    sync.Once
	closeErr      error
	loopOnce      sync.Once
	loopMu        sync.Mutex
	wg            sync.WaitGroup
	flushDuration time.Duration
	interval      time.Duration

	runtimeMu      sync.Mutex
	hasCPU         bool
	lastCPUAt      time.Time
	lastCPUSeconds float64
}

// New returns the bounded telemetry sink for one process. No cache connection
// or clock call happens here; the first observed record or close starts work.
func New(env *platform.Env) platform.Metrics {
	return newTelemetry(env)
}

func newTelemetry(env *platform.Env) *telemetry {
	t := &telemetry{
		env:           env,
		enabled:       telemetryEnabled(env),
		processName:   processName(env),
		instance:      newUUID(),
		metrics:       make(map[metricKey]*metricRow),
		closedCh:      make(chan struct{}),
		runtimeStats:  osRuntimeStats{},
		flushDuration: flushTimeout,
		interval:      sampleInterval,
	}
	// Resolve env.Cache lazily on each flush so adapters constructed before the
	// process-wide cache client is attached still emit telemetry.
	t.loadClient = func(ctx context.Context) (telemetryCache, error) {
		if env == nil || env.Cache == nil {
			return nil, errNoCache
		}
		client, err := env.Cache.Client(ctx, telemetryCaller)
		if err != nil {
			return nil, err
		}
		if client == nil {
			return nil, errNoCache
		}
		return telemetryCacheFunc(func(ctx context.Context, script string, keys []string, args ...any) error {
			return client.Eval(ctx, script, keys, args...).Err()
		}), nil
	}
	return t
}

func telemetryEnabled(env *platform.Env) bool {
	if env == nil {
		return false
	}
	vars := platform.VarsOf(env)
	if platform.HasArg(env.Args, "--dry-run") {
		return false
	}
	if vars.Get("OBSERVABILITY_DISABLED") == "true" {
		return false
	}
	host := vars.Get("DRAGONFLY_HOST")
	return wire.TrimSpace(host) != ""
}

func (t *telemetry) now() time.Time {
	if t.env != nil && t.env.Clock != nil {
		return t.env.Clock.Now()
	}
	return time.Now()
}

func (t *telemetry) nowMillis() int64 {
	return t.now().UnixMilli()
}

// Observe records one bounded metric sample.
func (t *telemetry) Observe(kind, name string, value float64, outcome, channel string) {
	if t == nil || !t.enabled || t.closing.Load() {
		return
	}
	t.startLoop()
	t.observeAt(kind, name, value, outcome, channel, t.nowMillis())
}

func (t *telemetry) observeAt(kind, name string, value float64, outcome, channel string, at int64) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	key := metricKey{
		at:      floorBucket(at),
		kind:    cleanString(kind, 30),
		name:    cleanString(name, 100),
		channel: allowedChannel(channel),
		outcome: cleanString(outcome, 30),
	}
	t.mu.Lock()
	metric := t.metrics[key]
	if metric == nil {
		if len(t.metrics) >= maxMetrics {
			t.mu.Unlock()
			t.dropped.Add(1)
			return
		}
		metric = &metricRow{
			At:      key.at,
			Kind:    key.kind,
			Name:    key.name,
			Channel: key.channel,
			Outcome: key.outcome,
		}
		t.metrics[key] = metric
	}
	metric.Count++
	metric.Sum += math.Max(0, value)
	if value > metric.Max {
		metric.Max = value
	}
	bucket := len(latencyBounds) - 1
	for i, bound := range latencyBounds {
		if value <= bound {
			bucket = i
			break
		}
	}
	metric.Histogram[bucket]++
	t.mu.Unlock()
}

// RecordLog accepts the structured log payload from the logger adapter and
// keeps only the allowlisted, bounded metadata fields.
func (t *telemetry) RecordLog(level string, data map[string]any, channel string) {
	if t == nil || !t.enabled || t.closing.Load() {
		return
	}
	t.RecordLogContext(context.Background(), level, data, channel)
}

// RecordLogContext is the context-aware optional logging capability: it keeps
// the same allowlisted fields as RecordLog and attaches the active traceId
// when ctx carries a valid trace. A nil traceId stays null.
func (t *telemetry) RecordLogContext(ctx context.Context, level string, data map[string]any, channel string) {
	if t == nil || !t.enabled || t.closing.Load() {
		return
	}
	t.startLoop()
	if level != "warn" && level != "error" && level != "fatal" {
		return
	}
	traceID := logTraceID(ctx)
	logChannel := channel
	if logChannel == "" && ctx != nil {
		logChannel = platform.ChannelFromContext(ctx)
	}
	t.mu.Lock()
	if len(t.logs) >= maxLogs {
		t.mu.Unlock()
		t.dropped.Add(1)
		return
	}
	t.logs = append(t.logs, telemetryLog{
		At:      t.nowMillis(),
		Level:   level,
		Name:    recordLogName(data),
		Channel: allowedChannel(logChannel),
		TraceID: traceID,
		Fields:  recordLogFields(data),
	})
	t.mu.Unlock()
}

func (t *telemetry) startLoop() {
	t.loopOnce.Do(func() {
		t.loopMu.Lock()
		if !t.enabled || t.closing.Load() {
			t.loopMu.Unlock()
			return
		}
		t.wg.Add(1)
		t.loopMu.Unlock()
		go t.runLoop()
	})
}

func (t *telemetry) runLoop() {
	defer t.wg.Done()
	interval := t.interval
	if interval <= 0 {
		interval = sampleInterval
	}
	for {
		if t.closing.Load() {
			return
		}
		if t.env != nil && t.env.Clock != nil {
			select {
			case <-t.closedCh:
				return
			case <-t.env.Clock.After(interval):
			}
		} else {
			timer := time.NewTimer(interval)
			select {
			case <-t.closedCh:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		if t.closing.Load() {
			return
		}
		t.sampleRuntimeAt(t.now())
		_ = t.flushOnce(context.Background())
	}
}

func (t *telemetry) swapLocked() (map[metricKey]*metricRow, []telemetrySpan, []telemetryLog) {
	metrics := t.metrics
	t.metrics = make(map[metricKey]*metricRow)
	spans := t.spans
	t.spans = nil
	logs := t.logs
	t.logs = nil
	return metrics, spans, logs
}

func collectBuffered(metrics map[metricKey]*metricRow, spans []telemetrySpan, logs []telemetryLog) ([]metricRow, []telemetrySpan, []telemetryLog) {
	keys := make([]metricKey, 0, len(metrics))
	for key := range metrics {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.at != b.at {
			return a.at < b.at
		}
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.name != b.name {
			return a.name < b.name
		}
		if a.channel != b.channel {
			return a.channel < b.channel
		}
		return a.outcome < b.outcome
	})
	rows := make([]metricRow, 0, len(keys))
	for _, key := range keys {
		rows = append(rows, *metrics[key])
	}
	outSpans := make([]telemetrySpan, len(spans))
	copy(outSpans, spans)
	outLogs := make([]telemetryLog, len(logs))
	copy(outLogs, logs)
	return rows, outSpans, outLogs
}

func lostCount(rows []metricRow, spans []telemetrySpan, logs []telemetryLog) uint64 {
	var lost uint64
	for _, row := range rows {
		if row.Count > 0 {
			lost += uint64(row.Count)
		}
	}
	return lost + uint64(len(spans)) + uint64(len(logs))
}

func (t *telemetry) flushOnce(parent context.Context) error {
	if t == nil || !t.enabled {
		return nil
	}
	t.mu.Lock()
	if t.flushing {
		t.mu.Unlock()
		return nil
	}
	metrics, spanRows, logRows := t.swapLocked()
	rows, spanRows, logs := collectBuffered(metrics, spanRows, logRows)
	done := make(chan struct{})
	t.flushing = true
	t.flushDone = done
	t.mu.Unlock()
	err := t.send(parent, rows, spanRows, logs)
	t.mu.Lock()
	t.flushing = false
	close(done)
	t.mu.Unlock()
	if err != nil {
		t.dropped.Add(lostCount(rows, spanRows, logs))
	}
	return err
}

func batchCount(metricRows, spanRows, logRows int) int {
	batches := 1
	if n := (metricRows + 99) / 100; n > batches {
		batches = n
	}
	if n := (spanRows + 49) / 50; n > batches {
		batches = n
	}
	if n := (logRows + 24) / 25; n > batches {
		batches = n
	}
	return batches
}

func (t *telemetry) send(parent context.Context, rows []metricRow, spanRows []telemetrySpan, logs []telemetryLog) error {
	if parent == nil {
		parent = context.Background()
	}
	timeout := t.flushDuration
	if timeout <= 0 {
		timeout = flushTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	// Mark only this flush's cache operations as telemetry-origin so the cache
	// adapter skips its own instrumentation for them (no recursive observations)
	// while unrelated observations and logs remain buffered.
	ctx = platform.WithTelemetryOrigin(ctx)

	connect := connectTimeout
	if timeout < connect {
		connect = timeout
	}
	connectCtx, connectCancel := context.WithTimeout(ctx, connect)
	client, err := t.loadClient(connectCtx)
	connectCancel()
	if err != nil {
		return err
	}
	if client == nil {
		return errNoCache
	}
	for i := 0; i < batchCount(len(rows), len(spanRows), len(logs)); i++ {
		mStart := min(i*100, len(rows))
		mEnd := min((i+1)*100, len(rows))
		sStart := min(i*50, len(spanRows))
		sEnd := min((i+1)*50, len(spanRows))
		lStart := min(i*25, len(logs))
		lEnd := min((i+1)*25, len(logs))
		envelope := telemetryEnvelope{
			Version:  1,
			ID:       newUUID(),
			Service:  telemetryService,
			Instance: t.instance,
			At:       t.nowMillis(),
			Metrics:  rows[mStart:mEnd],
			Spans:    spanRows[sStart:sEnd],
			Logs:     logs[lStart:lEnd],
		}
		payload, err := marshalTelemetryJSON(envelope)
		if err != nil {
			return err
		}
		if len(payload) > maxPayloadBytes {
			t.dropped.Add(1)
			continue
		}
		if err := client.Eval(ctx, enqueueScript, []string{telemetryInbox, telemetryOverflow}, string(payload)); err != nil {
			return err
		}
	}
	return nil
}

func marshalTelemetryJSON(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}

// Close stops the sampler and drains buffered rows once, bounded by ctx and
// the per-flush deadline. Send failures are observed as dropped telemetry and
// never fail the caller.
func (t *telemetry) Close(ctx context.Context) error {
	if t == nil || !t.enabled {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	t.closeOnce.Do(func() {
		t.closing.Store(true)
		close(t.closedCh)
	})
	t.loopMu.Lock()
	t.loopMu.Unlock()
	done := make(chan struct{})
	go func() {
		t.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	t.closeFinal.Do(func() {
		t.closeErr = t.drain(ctx)
	})
	return t.closeErr
}

func (t *telemetry) drain(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		t.mu.Lock()
		if t.flushing {
			done := t.flushDone
			t.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		metrics, spanRows, logRows := t.swapLocked()
		rows, spanRows, logs := collectBuffered(metrics, spanRows, logRows)
		done := make(chan struct{})
		t.flushing = true
		t.flushDone = done
		t.mu.Unlock()
		err := t.send(ctx, rows, spanRows, logs)
		t.mu.Lock()
		t.flushing = false
		close(done)
		t.mu.Unlock()
		if err != nil {
			t.dropped.Add(lostCount(rows, spanRows, logs))
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return nil
	}
}
