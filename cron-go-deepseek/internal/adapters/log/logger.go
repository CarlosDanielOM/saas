package log

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"dimacron/internal/platform"
)

const (
	defaultTTL         = 7 * 24 * time.Hour
	defaultPlatform    = "twitch"
	defaultDestination = "both"
	loggerCaller       = "logger"
)

var (
	errCacheSink   = errors.New("logger cache sink failed")
	errConsoleSink = errors.New("logger console sink failed")
)

type cacheWriter interface {
	Store(ctx context.Context, key, value string, ttl time.Duration) error
}

type cacheWriterFunc func(ctx context.Context, key, value string, ttl time.Duration) error

func (f cacheWriterFunc) Store(ctx context.Context, key, value string, ttl time.Duration) error {
	return f(ctx, key, value, ttl)
}

type telemetryRecorder interface {
	RecordLog(level string, data map[string]any, channel string)
}

type logger struct {
	env       *platform.Env
	stdout    io.Writer
	stderr    io.Writer
	loadCache func(ctx context.Context) (cacheWriter, error)
}

// New returns the structured logger adapter. Construction performs no clock or
// cache I/O; the cache client is resolved only when a cache destination is used.
func New(env *platform.Env) platform.Logger {
	l := &logger{
		env:    env,
		stdout: os.Stdout,
		stderr: os.Stderr,
	}
	// Resolve env.Cache lazily on each cache destination so adapters constructed
	// before the process-wide cache client is attached still write cache logs.
	l.loadCache = func(ctx context.Context) (cacheWriter, error) {
		if env == nil || env.Cache == nil {
			return nil, errCacheSink
		}
		client, err := env.Cache.Client(ctx, loggerCaller)
		if err != nil {
			return nil, err
		}
		if client == nil {
			return nil, errCacheSink
		}
		return cacheWriterFunc(func(ctx context.Context, key, value string, ttl time.Duration) error {
			return client.Set(ctx, key, value, ttl).Err()
		}), nil
	}
	return l
}

func (l *logger) now() time.Time {
	if l.env != nil && l.env.Clock != nil {
		return l.env.Clock.Now()
	}
	return time.Now()
}

// Log preserves the logger.ts cache key/envelope shape and console streams.
// Structured fields are bounded and obviously sensitive keys are redacted
// before reaching either sink; telemetry additionally keeps only its allowlist.
func (l *logger) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	destination := opt.Destination
	if destination == "" {
		destination = defaultDestination
	}
	platformName := opt.Platform
	if platformName == "" {
		platformName = defaultPlatform
	}
	channelID := opt.ChannelID
	now := l.now()
	timestamp := formatTimestamp(now)

	rawData := make(map[string]any, len(fields)+2)
	for key, value := range fields {
		rawData[key] = value
	}
	rawData["worker"] = worker
	rawData["message"] = message

	data := sanitizeMap(rawData, 0)
	l.recordTelemetry(ctx, level, data, channelID)

	entry := cacheEntry{Data: data, Timestamp: timestamp, Level: level, Platform: platformName}
	console := consoleEntry{Level: level, Timestamp: timestamp, Platform: platformName, Data: data}
	if channelID != "" {
		entry.ChannelID = stringPointer(channelID)
		console.ChannelID = stringPointer(channelID)
	}

	var errs []error
	if destination == "cache" || destination == "both" {
		payload, err := marshalLogJSON(entry)
		if err != nil {
			errs = append(errs, errCacheSink)
		} else {
			writer, loadErr := l.loadCache(ctx)
			if loadErr != nil {
				errs = append(errs, errCacheSink)
			} else {
				key := loggerKey(platformName, channelID, level, newLogID(now))
				if storeErr := writer.Store(ctx, key, string(payload), defaultTTL); storeErr != nil {
					errs = append(errs, errCacheSink)
				}
			}
		}
	}
	if destination == "console" || destination == "both" {
		payload, err := marshalLogJSON(console)
		if err != nil {
			errs = append(errs, errConsoleSink)
		} else {
			writer := l.stdout
			if level == "warn" || level == "error" || level == "fatal" {
				writer = l.stderr
			}
			if writer == nil {
				writer = io.Discard
			}
			if _, writeErr := writer.Write(append(payload, '\n')); writeErr != nil {
				errs = append(errs, errConsoleSink)
			}
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	return nil
}

// recordTelemetry prefers the context-aware optional capability so exported
// logs carry the caller's traceId and context channel. Sinks that only expose
// the older RecordLog hook still receive the sanitized payload exactly once.
func (l *logger) recordTelemetry(ctx context.Context, level string, data map[string]any, channelID string) {
	if l.env == nil || l.env.Metrics == nil {
		return
	}
	metrics := l.env.Metrics
	if recorder, ok := metrics.(platform.ContextLogRecorder); ok {
		recorder.RecordLogContext(ctx, level, data, channelID)
		return
	}
	if recorder, ok := metrics.(telemetryRecorder); ok {
		recorder.RecordLog(level, data, channelID)
	}
}
