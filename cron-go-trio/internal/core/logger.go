package core

import (
	"encoding/json"
	"io"
	"regexp"
	"sync"
)

// Retained journal fields can be malformed even when a delivery fails
// validation. Only canonical, bounded correlation fields reach the console.
var (
	consoleEventType = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,99}$`)
	consoleEventKey  = regexp.MustCompile(`^(twitch-eventsub(-test)?|polar-webhook|goals-custom):([a-zA-Z0-9_.~-]|%[0-9A-F]{2})+:[a-z][a-z0-9_.-]{0,99}$`)
)

type logger struct {
	mu      sync.Mutex
	out     *json.Encoder
	metrics *telemetry
}

func newLogger(w io.Writer, metrics *telemetry) *logger {
	return &logger{out: json.NewEncoder(w), metrics: metrics}
}

func (l *logger) Info(message string, fields Fields)  { l.write("info", message, fields) }
func (l *logger) Warn(message string, fields Fields)  { l.write("warn", message, fields) }
func (l *logger) Error(message string, fields Fields) { l.write("error", message, fields) }

// Only known labels, names, flags and counters reach the console. Do not
// serialize arbitrary errors: driver and provider errors can include secrets.
func (l *logger) write(level, message string, fields Fields) {
	if l.metrics != nil && l.metrics.env.Metrics == l.metrics {
		if fields["worker"] == "cron_supervisor" || message == "Starting cron supervisor" {
			l.metrics.start()
		}
		if level != "info" {
			l.metrics.recordLog(level, fields)
		}
	}
	data := Fields{"message": message}
	for k, v := range fields {
		switch k {
		case "worker", "name", "caller", "step", "code", "function", "operation", "provider", "errorCode",
			"status", "signal", "mode", "runtime", "enabledEnv", "consumer", "prefix", "phase", "type", "reason":
			if s, ok := v.(string); ok {
				data[k] = cleanLabel(s, 100)
				continue
			}
		case "eventKey":
			if s, ok := v.(string); ok && len(s) <= 256 && consoleEventKey.MatchString(s) {
				data[k] = s
			}
			continue
		case "eventType":
			if s, ok := v.(string); ok && consoleEventType.MatchString(s) {
				data[k] = s
			}
			continue
		case "prerequisiteKind":
			switch v {
			case "", "owner", "subject", "metric", "other":
				data[k] = v
			}
			continue
		case "workers":
			if names, ok := v.([]string); ok {
				data[k] = names
			}
			continue
		}
		switch v.(type) {
		case int, int32, int64, uint, uint32, uint64, float32, float64, bool, nil:
			data[k] = v
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.out.Encode(Fields{"level": level, "data": data})
}
