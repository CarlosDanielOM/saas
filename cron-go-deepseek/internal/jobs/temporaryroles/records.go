package temporaryroles

import (
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

const (
	jsMinDateMillis = -8640000000000000
	jsMaxDateMillis = 8640000000000000
)

// vipExpireTimestamp ports getExpireTimestampFromLegacyVipDocument. It returns
// the explicit expireTimestamp when present, otherwise it reconstructs the
// legacy expireDate at 23:59:59.999 in UTC (the baseline constructs it with the
// process-local Date constructor; deployments pin TZ=UTC). Invalid legacy
// dates are reported as absent so the record is skipped.
func vipExpireTimestamp(raw map[string]any) (time.Time, bool) {
	if raw == nil {
		return time.Time{}, false
	}
	switch doc.Get(raw, "expireTimestamp").(type) {
	case time.Time, *time.Time, bson.DateTime:
		return doc.Time(raw, "expireTimestamp"), true
	}
	expireDate := doc.Map(raw, "expireDate")
	if expireDate == nil {
		return time.Time{}, false
	}
	year, okYear := jsIntegerField(expireDate, "year")
	month, okMonth := jsIntegerField(expireDate, "month")
	day, okDay := jsIntegerField(expireDate, "day")
	if !okYear || !okMonth || !okDay {
		return time.Time{}, false
	}
	// JavaScript's Date constructor maps years 0..99 to 1900..1999 and takes
	// a zero-based month.
	if year >= 0 && year <= 99 {
		year += 1900
	}
	if year < -300000 || year > 300000 || month < -1_000_000 || month > 1_000_000 || day < -1_000_000 || day > 1_000_000 {
		return time.Time{}, false
	}
	timestamp := time.Date(int(year), time.Month(int(month)+1), int(day), 23, 59, 59, 999_000_000, time.UTC)
	millis := timestamp.UnixMilli()
	if millis < jsMinDateMillis || millis > jsMaxDateMillis {
		return time.Time{}, false
	}
	return timestamp, true
}

func jsIntegerField(values map[string]any, key string) (int64, bool) {
	raw, exists := values[key]
	if !exists {
		return 0, false
	}
	number, ok := jsNumber(raw)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number {
		return 0, false
	}
	if number < -1e15 || number > 1e15 {
		return 0, false
	}
	return int64(number), true
}

func jsNumber(raw any) (float64, bool) {
	switch typed := raw.(type) {
	case nil:
		return 0, true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, true
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0, false
		}
		return parsed, true
	case float64, float32, int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, bson.Decimal128:
		return doc.Float(raw), true
	default:
		return 0, false
	}
}

func slimString(raw map[string]any, key string) string {
	if raw == nil {
		return ""
	}
	return doc.String(raw, key)
}
