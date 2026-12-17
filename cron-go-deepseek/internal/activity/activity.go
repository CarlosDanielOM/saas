// Package activity holds the shared dashboard activity, dashboard insights and
// stream activity projection logic ported from dimabot/src/utils. It contains
// no process entry points; workers inject their Mongo and provider adapters.
package activity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

// Durations and collection literals shared by both activity workers. The
// collection names are Mongoose's pluralized defaults for the TS models.
const (
	DayMs       int64 = 86_400_000
	HourMs      int64 = 3_600_000
	RetentionMs int64 = 90 * DayMs

	DashboardStateID = "dashboard-daily-v1"
	StreamStateID    = "projector-v1"

	DashboardActivityLease = 60 * time.Second
	DashboardInsightsLease = 60 * time.Second
	StreamActivityLease    = 60 * time.Second

	DashboardBatchDefault = 500
	DashboardBatchMax     = 500
	StreamBatchDefault    = 500
	StreamBatchMax        = 1000

	DashboardRefreshDelay = 5 * time.Minute
	DashboardFailureDelay = 30 * time.Second
	InsightsRefreshDelay  = 5 * time.Minute
	InsightsFailureDelay  = 30 * time.Second
	InsightsQueueTTL      = 24 * time.Hour
	InsightsQueueExtendAt = 5 * time.Minute

	StreamActivityCollection    = "stream_activities"
	StreamAggregateCollection   = "stream_activity_aggregates"
	StreamStateCollection       = "stream_activity_states"
	DashboardDailyCollection    = "dashboard_activity_dailies"
	DashboardSummaryCollection  = "dashboard_activity_summaries"
	DashboardInsightsCollection = "dashboard_insights"
	StreamSessionsCollection    = "streamsessions"
	StreamSnapshotsCollection   = "streamviewersnapshots"
	DomainEventsCollection      = "domain_events"

	BotAccountID = "698614112"
)

var (
	// ErrDashboardActivityLeaseLost mirrors the TS projection error.
	ErrDashboardActivityLeaseLost = errors.New("Dashboard activity lease lost")
	// ErrDashboardSummaryLeaseLost mirrors the TS summary publish error.
	ErrDashboardSummaryLeaseLost = errors.New("Dashboard activity summary lease lost")
	// ErrDashboardInsightsLeaseLost mirrors the TS insights publish error.
	ErrDashboardInsightsLeaseLost = errors.New("Dashboard insights lease lost")
	// ErrStreamActivityLeaseLost mirrors the TS timeline projection error.
	ErrStreamActivityLeaseLost = errors.New("Timeline projection lease lost")
)

// Clock is the subset of platform.Clock used by the activity logic.
type Clock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

// Epoch is the JS `new Date(0)` lease release value.
func Epoch() time.Time { return time.UnixMilli(0).UTC() }

// Now reads the injected clock, falling back to wall time when unset.
func Now(clock Clock) time.Time {
	if clock != nil {
		return clock.Now()
	}
	return time.Now()
}

// After waits on the injected clock, falling back to wall time when unset.
func After(clock Clock, d time.Duration) <-chan time.Time {
	if clock != nil {
		return clock.After(d)
	}
	return time.After(d)
}

// CleanupContext detaches a cleanup write from a canceled pass while bounding
// how long lease release or failure recording can wait.
func CleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
}

// MaxTimeContext bounds one query the way the TS `.maxTimeMS(...)` calls do.
func MaxTimeContext(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

// NewUUID returns a random UUID v4 formatted like crypto.randomUUID().
func NewUUID() string {
	return wire.UUIDv4()
}

// IDString converts a BSON or Go identifier to the JS String(value) form used
// in hash keys and response fields. ObjectIds use their 24-char hex form.
func IDString(v any) string {
	switch id := v.(type) {
	case bson.ObjectID:
		return id.Hex()
	case *bson.ObjectID:
		if id != nil {
			return id.Hex()
		}
		return ""
	case string:
		return id
	case []byte:
		var oid bson.ObjectID
		if len(id) == 12 {
			copy(oid[:], id)
			return oid.Hex()
		}
		return string(id)
	case nil:
		return ""
	case fmt.Stringer:
		return id.String()
	default:
		return fmt.Sprint(id)
	}
}

// AsObjectID converts a decoded BSON value into an ObjectID when possible.
func AsObjectID(v any) bson.ObjectID {
	switch id := v.(type) {
	case bson.ObjectID:
		return id
	case *bson.ObjectID:
		if id != nil {
			return *id
		}
	case string:
		if oid, err := bson.ObjectIDFromHex(id); err == nil {
			return oid
		}
	case []byte:
		if len(id) == 12 {
			var oid bson.ObjectID
			copy(oid[:], id)
			return oid
		}
	}
	return bson.NilObjectID
}

// JSISOString formats a Date the way Date.prototype.toISOString does for the
// common four-digit-year UTC range required by the hashes and summaries.
func JSISOString(t time.Time) string {
	return wire.FormatISO(t)
}

// JSNumberString formats a float64 with JSON.stringify's number form for the
// numeric values we hash or serialize; non-finite values become null.
func JSNumberString(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "null"
	}
	return wire.FormatNumber(v)
}

func appendJSONString(b *strings.Builder, s string) {
	const hexDigits = "0123456789abcdef"
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < 0x80 {
			switch c {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if c < 0x20 {
					b.WriteString(`\u00`)
					b.WriteByte(hexDigits[c>>4])
					b.WriteByte(hexDigits[c&0x0f])
				} else {
					b.WriteByte(c)
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			// Native UTF-8: malformed bytes become one replacement rune rather
			// than splitting a rune.
			b.WriteRune(utf8.RuneError)
			i++
			continue
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	b.WriteByte('"')
}

// JSStringifyParts reproduces JSON.stringify([...parts]) for the string and
// integer arrays used by the TS SHA-256 receipt and aggregate keys.
func JSStringifyParts(parts ...any) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, part := range parts {
		if i > 0 {
			b.WriteByte(',')
		}
		switch v := part.(type) {
		case string:
			appendJSONString(&b, v)
		case int:
			b.WriteString(strconv.FormatInt(int64(v), 10))
		case int64:
			b.WriteString(strconv.FormatInt(v, 10))
		case float64:
			b.WriteString(JSNumberString(v))
		case bool:
			if v {
				b.WriteString("true")
			} else {
				b.WriteString("false")
			}
		case nil:
			b.WriteString("null")
		default:
			raw, _ := json.Marshal(v)
			b.Write(raw)
		}
	}
	b.WriteByte(']')
	return b.String()
}

// HashParts hashes JSON.stringify(parts) with SHA-256 hex like the TS helpers.
func HashParts(parts ...any) string {
	return wire.SHA256Hex([]byte(JSStringifyParts(parts...)))
}

// Bounded truncates on Unicode code points. The TS code used String.slice on
// code units; Go never splits a UTF-8 rune.
func Bounded(s string, length int) string {
	return doc.LimitRunes(s, length)
}

// Scalar mirrors Number.isFinite(value) ? Math.max(0, value) : 0.
func Scalar(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	return value
}

// Rounded mirrors Math.round(value * 100) / 100.
func Rounded(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return value
	}
	return math.Floor(value*100+0.5) / 100
}

// OptionalTime returns a pointer only when the path contains a date value,
// preserving the difference between a missing/null field and epoch.
func OptionalTime(v any, path ...string) *time.Time {
	switch t := doc.Get(v, path...).(type) {
	case time.Time:
		value := t
		return &value
	case *time.Time:
		if t != nil {
			value := *t
			return &value
		}
	case bson.DateTime:
		value := t.Time()
		return &value
	}
	return nil
}

// HasErrorCode reports whether a MongoDB error contains the given server code.
func HasErrorCode(err error, code int) bool {
	if err == nil {
		return false
	}
	var server mongo.ServerError
	if errors.As(err, &server) {
		for _, c := range server.ErrorCodes() {
			if c == code {
				return true
			}
		}
	}
	return false
}

// IsOnlyDuplicateKeyWriteErrors mirrors the TS bulkWrite catch: ignore only
// when the error exposes a non-empty writeErrors list whose codes are all 11000.
func IsOnlyDuplicateKeyWriteErrors(err error) bool {
	if err == nil {
		return false
	}
	var bwe mongo.BulkWriteException
	if errors.As(err, &bwe) {
		return onlyDuplicateBulkWriteErrors(bwe.WriteErrors)
	}
	var bwePtr *mongo.BulkWriteException
	if errors.As(err, &bwePtr) && bwePtr != nil {
		return onlyDuplicateBulkWriteErrors(bwePtr.WriteErrors)
	}
	var we mongo.WriteException
	if errors.As(err, &we) {
		return onlyDuplicateWriteErrors(we.WriteErrors)
	}
	var wePtr *mongo.WriteException
	if errors.As(err, &wePtr) && wePtr != nil {
		return onlyDuplicateWriteErrors(wePtr.WriteErrors)
	}
	return false
}

func onlyDuplicateBulkWriteErrors(writeErrors []mongo.BulkWriteError) bool {
	if len(writeErrors) == 0 {
		return false
	}
	for _, writeErr := range writeErrors {
		if writeErr.Code != 11000 {
			return false
		}
	}
	return true
}

func onlyDuplicateWriteErrors(writeErrors mongo.WriteErrors) bool {
	if len(writeErrors) == 0 {
		return false
	}
	for _, writeErr := range writeErrors {
		if writeErr.Code != 11000 {
			return false
		}
	}
	return true
}

// SafePositiveInteger mirrors Number.isSafeInteger(count) && count > 0.
func SafePositiveInteger(value float64) (int64, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value || value <= 0 {
		return 0, false
	}
	const maxSafeInteger = 9007199254740991.0
	if math.Abs(value) > maxSafeInteger {
		return 0, false
	}
	return int64(value), true
}

// ZeroIfNaN mirrors a JS `value || 0` for already-numeric values.
func ZeroIfNaN(value float64) float64 {
	if math.IsNaN(value) {
		return 0
	}
	return value
}
