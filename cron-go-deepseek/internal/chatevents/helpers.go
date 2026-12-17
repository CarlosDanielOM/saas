package chatevents

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/platform"
)

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (c *Client) database(ctx context.Context, caller string) (*mongo.Database, error) {
	if c == nil || c.env == nil || c.env.Mongo == nil {
		return nil, errors.New("chat announcements: Mongo client is not configured")
	}
	database, err := c.env.Mongo.Database(normalizeContext(ctx), caller)
	if err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("chat announcements: Mongo database is nil")
	}
	return database, nil
}

func (c *Client) cacheClient(ctx context.Context, caller string) (redis.UniversalClient, error) {
	if c == nil || c.env == nil || c.env.Cache == nil {
		return nil, errors.New("chat announcements: cache client is not configured")
	}
	client, err := c.env.Cache.Client(normalizeContext(ctx), caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("chat announcements: cache client is nil")
	}
	return client, nil
}

func jsTrim(value string) string {
	return strings.TrimFunc(value, func(r rune) bool {
		switch r {
		case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680,
			0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
			0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
			return true
		default:
			return false
		}
	})
}

func jsTruthy(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != ""
	case []byte:
		return len(typed) > 0
	case float32:
		return typed != 0 && !math.IsNaN(float64(typed))
	case float64:
		return typed != 0 && !math.IsNaN(typed)
	default:
		if number, ok := numericValue(value); ok {
			return number != 0 && !math.IsNaN(number)
		}
		return true
	}
}

func numericValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case float32:
		return float64(typed), true
	case float64:
		return typed, true
	case bson.Decimal128:
		if typed.IsNaN() || typed.IsInf() != 0 {
			return math.NaN(), true
		}
		parsed, err := strconv.ParseFloat(typed.String(), 64)
		if err != nil {
			return math.NaN(), true
		}
		return parsed, true
	default:
		return 0, false
	}
}

func jsNumber(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return math.NaN()
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		text := jsTrim(typed)
		if text == "" {
			return 0
		}
		switch text {
		case "Infinity", "+Infinity":
			return math.Inf(1)
		case "-Infinity":
			return math.Inf(-1)
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return math.NaN()
		}
		return parsed
	default:
		if number, ok := numericValue(value); ok {
			return number
		}
		return math.NaN()
	}
}

func isFiniteNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func jsNumberString(value float64) string {
	if math.IsNaN(value) {
		return "NaN"
	}
	if math.IsInf(value, 1) {
		return "Infinity"
	}
	if math.IsInf(value, -1) {
		return "-Infinity"
	}
	if value == 0 {
		return "0"
	}
	if math.Trunc(value) == value && math.Abs(value) < 1e21 {
		return strconv.FormatFloat(value, 'f', 0, 64)
	}
	return strconv.FormatFloat(value, 'g', -1, 64)
}

func jsString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case bson.ObjectID:
		return typed.Hex()
	case bson.DateTime:
		return typed.Time().UTC().Format("2006-01-02T15:04:05.000Z")
	case time.Time:
		return typed.UTC().Format("2006-01-02T15:04:05.000Z")
	case bson.Decimal128:
		if typed.IsNaN() {
			return "NaN"
		}
		if sign := typed.IsInf(); sign != 0 {
			if sign < 0 {
				return "-Infinity"
			}
			return "Infinity"
		}
		return typed.String()
	default:
		if number, ok := numericValue(value); ok {
			return jsNumberString(number)
		}
		return ""
	}
}

func jsTruthyString(value any) string {
	if !jsTruthy(value) {
		return ""
	}
	return jsString(value)
}

// parseDateMillis mirrors new Date(String(value || ”)).getTime() for the
// ISO-8601 timestamps stored on EventSub documents.
func parseDateMillis(value any) (int64, bool) {
	switch typed := value.(type) {
	case time.Time:
		if typed.IsZero() {
			return 0, false
		}
		return typed.UnixMilli(), true
	case *time.Time:
		if typed == nil || typed.IsZero() {
			return 0, false
		}
		return typed.UnixMilli(), true
	case bson.DateTime:
		parsed := typed.Time()
		if parsed.IsZero() {
			return 0, false
		}
		return parsed.UnixMilli(), true
	}
	text := jsTrim(jsString(value))
	if text == "" {
		return 0, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000Z0700",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed.UnixMilli(), true
		}
	}
	return 0, false
}

func int64FromNumber(value float64) int64 {
	if !isFiniteNumber(value) {
		return 0
	}
	if value >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if value <= float64(math.MinInt64) {
		return math.MinInt64
	}
	return int64(math.Trunc(value))
}

// jsCaller wraps platform env access without changing production behavior.
func (c *Client) log(ctx context.Context, level, message string, fields map[string]any, opt platform.LogOptions) {
	if c == nil || c.env == nil || c.env.Log == nil {
		return
	}
	_ = c.env.Log.Log(normalizeContext(ctx), level, "chat_announcements", message, fields, opt)
}
