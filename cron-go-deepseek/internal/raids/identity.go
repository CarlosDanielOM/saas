package raids

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

// RaidRangeStart mirrors raidRangeStart: UTC midnight of now minus days-1.
func RaidRangeStart(days int, now time.Time) time.Time {
	ms := RaidRangeStartMs(days, now.UnixMilli())
	return time.UnixMilli(ms).UTC()
}

// RaidRangeStartMs returns UTC inclusive range start in Unix milliseconds.
func RaidRangeStartMs(days int, nowMs int64) int64 {
	u := time.UnixMilli(nowMs).UTC()
	start := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).UnixMilli()
	return start - int64(days-1)*DayMs
}

func earliestDate(dates ...*time.Time) *time.Time {
	var best *time.Time
	var bestMs int64
	for _, d := range dates {
		if d == nil {
			continue
		}
		ms := d.UnixMilli()
		if best == nil || ms < bestMs {
			copy := time.UnixMilli(ms).UTC()
			best = &copy
			bestMs = ms
		}
	}
	return best
}

func sameDate(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.UnixMilli() == b.UnixMilli()
}

func epochTime() time.Time {
	return time.UnixMilli(0).UTC()
}

// RaidFollowWindow mirrors raidFollowWindow(raid, next, now).
func RaidFollowWindow(raid time.Time, next *time.Time, now time.Time) FollowWindowResult {
	raidMs := raid.UnixMilli()
	nowMs := now.UnixMilli()
	endMs := raidMs + WindowMs
	if endMs > nowMs {
		endMs = nowMs
	}
	if next != nil && next.UnixMilli() < endMs {
		endMs = next.UnixMilli()
	}
	end := time.UnixMilli(endMs).UTC()
	computed := epochTime()
	if endMs >= raidMs+WindowMs || (next != nil && endMs >= next.UnixMilli()) {
		computed = time.UnixMilli(nowMs).UTC()
	}
	return FollowWindowResult{End: end, Computed: computed}
}

// RaidFollowValues mirrors raidFollowValues(row, count, end, computed).
func RaidFollowValues(row FollowDueRow, count int64, end, computed time.Time) FollowValuesResult {
	countChanged := row.FollowsAfter == nil || *row.FollowsAfter != float64(count)
	computedMs := computed.UnixMilli()
	endChanged := (countChanged || computedMs != 0) && !sameDate(row.FollowWindowEnd, &end)
	values := map[string]any{}
	if countChanged {
		values["followsAfter"] = float64(count)
	}
	if endChanged {
		values["followWindowEnd"] = end
	}
	if !sameDate(row.FollowsComputedAt, &computed) {
		values["followsComputedAt"] = computed
	}
	return FollowValuesResult{Values: values, Changed: countChanged || endChanged}
}

// RaidNextRefreshAt mirrors raidNextRefreshAt(refresh, pending, now).
func RaidNextRefreshAt(refresh RefreshState, pending bool, now time.Time) *time.Time {
	if pending {
		t := now
		return &t
	}
	return earliestDate(refresh.NextSourceAt, refresh.NextRepairAt, refresh.NextOpenAt)
}

// RaidSourceFingerprint incrementally fingerprints projected history rows in
// the same length-prefixed BSON encoding as the Rust baseline.
type RaidSourceFingerprint struct {
	hash             hash.Hash
	nowMs            int64
	nextSourceAt     *time.Time
	hasFollowWindows bool
	hasPeriodRows    bool
}

// CreateRaidSourceFingerprint mirrors createRaidSourceFingerprint(now).
func CreateRaidSourceFingerprint(now time.Time) *RaidSourceFingerprint {
	return &RaidSourceFingerprint{
		hash:  sha256.New(),
		nowMs: now.UnixMilli(),
	}
}

// Add processes one raw projected raid_analytics_history row.
func (f *RaidSourceFingerprint) Add(row bson.Raw) error {
	occurredVal := row.Lookup("occurredAt")
	expiresVal := row.Lookup("expiresAt")
	if occurredVal.Type != bson.TypeDateTime || expiresVal.Type != bson.TypeDateTime {
		return invalidProjection()
	}
	occurredMs := occurredVal.DateTime()
	expiresMs := expiresVal.DateTime()
	if expiresMs <= f.nowMs {
		return nil
	}
	if occurredMs > f.nowMs {
		occurred := time.UnixMilli(occurredMs).UTC()
		expires := time.UnixMilli(expiresMs).UTC()
		f.nextSourceAt = earliestDate(f.nextSourceAt, &occurred, &expires)
		return nil
	}
	directionVal := row.Lookup("direction")
	if directionVal.Type != bson.TypeString {
		return invalidProjection()
	}
	direction := directionVal.StringValue()
	inPeriod := occurredMs >= RaidRangeStartMs(30, f.nowMs)
	outgoing := direction == "outgoing"
	if !inPeriod && !outgoing {
		return nil
	}
	expires := time.UnixMilli(expiresMs).UTC()
	f.nextSourceAt = earliestDate(f.nextSourceAt, &expires)
	if inPeriod {
		f.hasPeriodRows = true
		if !outgoing {
			f.hasFollowWindows = true
		}
	}
	var fields []string
	if inPeriod {
		fields = []string{"_id", "direction", "peerID", "peerLogin", "peerName", "viewers", "occurredAt", "followsAfter", "followWindowEnd"}
	} else {
		fields = []string{"_id", "direction", "peerID", "occurredAt"}
	}
	docBytes := make([]byte, 4, 128)
	for _, field := range fields {
		rv := row.Lookup(field)
		if rv.IsZero() {
			continue
		}
		docBytes = append(docBytes, byte(rv.Type))
		docBytes = append(docBytes, field...)
		docBytes = append(docBytes, 0)
		docBytes = append(docBytes, rv.Value...)
	}
	docBytes = append(docBytes, 0)
	binary.LittleEndian.PutUint32(docBytes[:4], uint32(len(docBytes)))
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], uint64(len(docBytes)))
	_, _ = f.hash.Write(length[:])
	_, _ = f.hash.Write(docBytes)
	return nil
}

// Finish returns the lower-case hex SHA-256 fingerprint, next source deadline
// and follow-window marker.
func (f *RaidSourceFingerprint) Finish() (fingerprint string, nextSourceAt *time.Time, hasFollowWindows bool) {
	if f.hasPeriodRows {
		var buf [8]byte
		for _, days := range []int{7, 30} {
			binary.LittleEndian.PutUint64(buf[:], uint64(RaidRangeStartMs(days, f.nowMs)))
			_, _ = f.hash.Write(buf[:])
		}
		dayIndex := f.nowMs / DayMs
		if f.nowMs < 0 && f.nowMs%DayMs != 0 {
			dayIndex--
		}
		midnight := time.UnixMilli((dayIndex + 1) * DayMs).UTC()
		f.nextSourceAt = earliestDate(f.nextSourceAt, &midnight)
	}
	return hex.EncodeToString(f.hash.Sum(nil)), f.nextSourceAt, f.hasFollowWindows
}

func normalizeValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case bson.M:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeValue(val)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeValue(val)
		}
		return out
	case bson.D:
		return normalizeValue(doc.Map(x))
	case bson.A:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = normalizeValue(val)
		}
		return out
	case bson.DateTime:
		return time.UnixMilli(x.Time().UnixMilli()).UTC()
	case time.Time:
		return time.UnixMilli(x.UnixMilli()).UTC()
	case *time.Time:
		if x == nil {
			return nil
		}
		return time.UnixMilli(x.UnixMilli()).UTC()
	case int:
		return float64(x)
	case int8:
		return float64(x)
	case int16:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case uint:
		return float64(x)
	case uint8:
		return float64(x)
	case uint16:
		return float64(x)
	case uint32:
		return float64(x)
	case uint64:
		return float64(x)
	case float32:
		return float64(x)
	default:
		return v
	}
}

func stablePayload(value any) any {
	period, ok := value.(map[string]any)
	if !ok {
		if m := doc.Map(value); m != nil {
			period = map[string]any(m)
		} else {
			return normalizeValue(value)
		}
	}
	out := make(map[string]any, len(period))
	for k, v := range period {
		if k == "to" {
			continue
		}
		out[k] = v
	}
	if totalsRaw, has := out["totals"]; has {
		if totals := doc.Array(totalsRaw); totals != nil {
			sorted := append(bson.A(nil), totals...)
			sort.SliceStable(sorted, func(i, j int) bool {
				left := ""
				right := ""
				if m := doc.Map(sorted[i]); m != nil {
					if s, ok := m["_id"].(string); ok {
						left = s
					}
				}
				if m := doc.Map(sorted[j]); m != nil {
					if s, ok := m["_id"].(string); ok {
						right = s
					}
				}
				return left < right
			})
			out["totals"] = sorted
		}
	}
	return normalizeValue(out)
}

// SameRaidPayload mirrors sameRaidPayload(old, candidate): ignore only each
// period's `to` field and totals array ordering, preserving the inputs.
func SameRaidPayload(oldPayload, candidate map[string]any) bool {
	stable := func(payload map[string]any) map[string]any {
		out := make(map[string]any, len(payload))
		for key, value := range payload {
			if key != "7" && key != "30" {
				out[key] = normalizeValue(value)
				continue
			}
			if value == nil {
				out[key] = nil
				continue
			}
			if isDocValue(value) {
				out[key] = stablePayload(value)
			} else {
				out[key] = normalizeValue(value)
			}
		}
		return out
	}
	return reflect.DeepEqual(stable(oldPayload), stable(candidate))
}

func isDocValue(v any) bool {
	switch v.(type) {
	case bson.M, bson.D, map[string]any:
		return true
	default:
		return doc.Map(v) != nil
	}
}

// RaidIdentity mirrors raidIdentity(...parts): sha256 over JSON.stringify of a
// string array. Strings are valid UTF-8 and are not UTF-16 escaped.
func RaidIdentity(parts ...string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, part := range parts {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSONString(&b, part)
	}
	b.WriteByte(']')
	return wire.SHA256Hex([]byte(b.String()))
}

func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			// Preserve malformed bytes deterministically as the replacement
			// rune JSON would carry; inputs are normally valid UTF-8.
			b.WriteString("\xff")
			i++
			continue
		}
		switch r {
		case '"':
			b.WriteString("\\\"")
		case '\\':
			b.WriteString("\\\\")
		case '\b':
			b.WriteString("\\b")
		case '\f':
			b.WriteString("\\f")
		case '\n':
			b.WriteString("\\n")
		case '\r':
			b.WriteString("\\r")
		case '\t':
			b.WriteString("\\t")
		default:
			if r < 0x20 {
				b.WriteString("\\u")
				b.WriteString(strconv.FormatInt(int64(r)+0x10000, 16)[1:])
			} else {
				b.WriteString(s[i : i+size])
			}
		}
		i += size
	}
	b.WriteByte('"')
}

// jsToNumber implements the Number(value) conversion used on Twix/EventSub
// payloads. Callers check map presence to distinguish undefined from null.
func jsToNumber(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case string:
		s := wire.TrimSpace(x)
		if s == "" {
			return 0
		}
		lower := strings.ToLower(s)
		switch {
		case strings.HasPrefix(lower, "0x"):
			if n, err := strconv.ParseUint(s[2:], 16, 64); err == nil {
				return float64(n)
			}
			return math.NaN()
		case strings.HasPrefix(lower, "0b"):
			if n, err := strconv.ParseUint(s[2:], 2, 64); err == nil {
				return float64(n)
			}
			return math.NaN()
		case strings.HasPrefix(lower, "0o"):
			if n, err := strconv.ParseUint(s[2:], 8, 64); err == nil {
				return float64(n)
			}
			return math.NaN()
		}
		if lower == "infinity" || lower == "+infinity" {
			return math.Inf(1)
		}
		if lower == "-infinity" {
			return math.Inf(-1)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return math.NaN()
		}
		return f
	case int:
		return float64(x)
	case int8:
		return float64(x)
	case int16:
		return float64(x)
	case int32:
		return float64(x)
	case int64:
		return float64(x)
	case uint:
		return float64(x)
	case uint8:
		return float64(x)
	case uint16:
		return float64(x)
	case uint32:
		return float64(x)
	case uint64:
		return float64(x)
	case float32:
		return float64(x)
	case float64:
		return x
	case bson.DateTime:
		return float64(x.Time().UnixMilli())
	case time.Time:
		return float64(x.UnixMilli())
	case bson.Decimal128:
		f, err := strconv.ParseFloat(x.String(), 64)
		if err != nil {
			return math.NaN()
		}
		return f
	default:
		return math.NaN()
	}
}

func truncateRunes(s string, n int) string {
	return doc.LimitRunes(s, n)
}
