package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"dimacron/checks/lab"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	streamDomainEventsCollection          = "domain_events"
	streamDomainDeliveriesCollection      = "domain_event_deliveries"
	streamDomainCheckpointsCollection     = "domain_event_checkpoints"
	streamSessionsCollection              = "streamsessions"
	streamOpsReceiptsCollection           = "stream_operations_receipts"
	streamOpsReconciliationsCollection    = "stream_operations_reconciliations"
	streamGrowthOutboxCollection          = "growth_outbox"
	streamGrowthProductOutboxCollection   = "growth_product_outbox"
	streamGrowthCommercialStateCollection = "growth_commercial_state"
	streamGrowthHealthCollection          = "growth_health"
	streamGrowthPreferencesCollection     = "growth_delivery_preferences"
	streamUsersCollection                 = "users"
	streamAdminsCollection                = "admins"
	streamCustomTimersCollection          = "custom_timers"
	streamEventsubsCollection             = "eventsubs"
	streamLiveBoardCacheKey               = "site:analytics:live:channels"
	streamAnalyticsLockKey                = "worker:stream-analytics:lock"
	streamEventsubDefaultLockKey          = "worker:eventsub-reconciliation:lock"
)

func streamRequireOK(res lab.Result, err error, label string) error {
	if err != nil {
		return fmt.Errorf("%s: framework error: %w", label, err)
	}
	if res.TimedOut {
		return fmt.Errorf("%s: timed out after %s", label, res.Duration)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("%s: exit code %d; stdout=%q stderr=%q", label, res.ExitCode, streamClip(res.Stdout), streamClip(res.Stderr))
	}
	return nil
}

func streamRequireExit(res lab.Result, err error, code int, label string) error {
	if err != nil {
		return fmt.Errorf("%s: framework error: %w", label, err)
	}
	if res.TimedOut {
		return fmt.Errorf("%s: timed out after %s", label, res.Duration)
	}
	if res.ExitCode != code {
		return fmt.Errorf("%s: exit code = %d, want %d; stdout=%q stderr=%q", label, res.ExitCode, code, streamClip(res.Stdout), streamClip(res.Stderr))
	}
	return nil
}

func streamRequireUTF8(value, label string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("%s: value is not valid UTF-8", label)
	}
	return nil
}

func streamRequireContains(value, want, label string) error {
	if !strings.Contains(value, want) {
		return fmt.Errorf("%s: missing %q in %q", label, want, streamClip(value))
	}
	return nil
}

func streamClip(value string) string {
	runes := []rune(value)
	if len(runes) <= 600 {
		return value
	}
	return string(runes[:600]) + "…"
}

func streamParseJSONObject(raw string) (map[string]any, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return nil, errors.New("empty JSON output")
	}
	var out map[string]any
	decoder := json.NewDecoder(strings.NewReader(text))
	if err := decoder.Decode(&out); err != nil {
		return nil, fmt.Errorf("decode JSON: %w in %q", err, streamClip(raw))
	}
	if out == nil {
		return nil, errors.New("JSON output is not an object")
	}
	return out, nil
}

func streamMap(value any) map[string]any {
	switch typed := value.(type) {
	case bson.M:
		return map[string]any(typed)
	case map[string]any:
		return typed
	case bson.D:
		out := make(map[string]any, len(typed))
		for _, item := range typed {
			out[item.Key] = item.Value
		}
		return out
	default:
		rv := reflect.ValueOf(value)
		for depth := 0; rv.IsValid() && depth < 8 && (rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface); depth++ {
			if rv.IsNil() {
				return nil
			}
			rv = rv.Elem()
		}
		if !rv.IsValid() || rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String || rv.IsNil() {
			return nil
		}
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out[iter.Key().String()] = iter.Value().Interface()
		}
		return out
	}
}

func streamGet(value any, key string) any {
	m := streamMap(value)
	if m == nil {
		return nil
	}
	return m[key]
}

func streamGetPath(value any, path ...string) any {
	current := value
	for _, segment := range path {
		current = streamGet(current, segment)
		if current == nil {
			return nil
		}
	}
	return current
}

func streamString(value any) (string, bool) {
	text, ok := value.(string)
	return text, ok
}

func streamStringValue(value any) string {
	text, _ := streamString(value)
	return text
}

func streamBool(value any) (bool, bool) {
	flag, ok := value.(bool)
	return flag, ok
}

func streamInt(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int8:
		return int64(typed), true
	case int16:
		return int64(typed), true
	case int32:
		return int64(typed), true
	case int64:
		return typed, true
	case uint:
		return int64(typed), true
	case uint8:
		return int64(typed), true
	case uint16:
		return int64(typed), true
	case uint32:
		return int64(typed), true
	case uint64:
		return int64(typed), true
	case float32:
		v := float64(typed)
		if v == float64(int64(v)) {
			return int64(v), true
		}
	case float64:
		if typed == float64(int64(typed)) {
			return int64(typed), true
		}
	}
	return 0, false
}

func streamFloat(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	}
	return 0, false
}

func streamTime(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		return typed, true
	case bson.DateTime:
		return typed.Time(), true
	case *time.Time:
		if typed == nil {
			return time.Time{}, false
		}
		return *typed, true
	}
	return time.Time{}, false
}

func streamArray(value any) []any {
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case bson.A:
		return []any(typed)
	case []any:
		return typed
	case []string:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = item
		}
		return out
	}
	rv := reflect.ValueOf(value)
	for rv.IsValid() && (rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
		return nil
	}
	if rv.Type().Elem().Kind() == reflect.Uint8 {
		return nil
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}

func streamObjectID(value any) (bson.ObjectID, bool) {
	switch typed := value.(type) {
	case bson.ObjectID:
		return typed, true
	case *bson.ObjectID:
		if typed == nil {
			return bson.NilObjectID, false
		}
		return *typed, true
	case string:
		id, err := bson.ObjectIDFromHex(typed)
		if err == nil {
			return id, true
		}
	}
	return bson.NilObjectID, false
}

func streamHex(value string, length int) bool {
	if len(value) != length || !utf8.ValidString(value) {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func streamInsert(ctx context.Context, s *lab.Suite, collection string, document any, label string) error {
	if _, err := s.DB.Collection(collection).InsertOne(ctx, document); err != nil {
		return fmt.Errorf("%s: insert %s: %w", label, collection, err)
	}
	return nil
}

func streamFindOneMap(ctx context.Context, s *lab.Suite, collection string, filter any) (map[string]any, error) {
	var raw bson.M
	err := s.DB.Collection(collection).FindOne(ctx, filter).Decode(&raw)
	if err != nil {
		return nil, err
	}
	return streamMap(raw), nil
}

func streamRequireFound(ctx context.Context, s *lab.Suite, collection string, filter any, label string) (map[string]any, error) {
	doc, err := streamFindOneMap(ctx, s, collection, filter)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, fmt.Errorf("%s: missing %s document matching %#v", label, collection, filter)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: read %s: %w", label, collection, err)
	}
	if doc == nil {
		return nil, fmt.Errorf("%s: decoded nil %s document", label, collection)
	}
	return doc, nil
}

func streamCount(ctx context.Context, s *lab.Suite, collection string, filter any) (int64, error) {
	count, err := s.DB.Collection(collection).CountDocuments(ctx, filter)
	if err != nil {
		return 0, fmt.Errorf("count %s: %w", collection, err)
	}
	return count, nil
}

func streamRequireCount(ctx context.Context, s *lab.Suite, collection string, filter any, want int64, label string) error {
	got, err := streamCount(ctx, s, collection, filter)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if got != want {
		return fmt.Errorf("%s: %s count = %d, want %d (filter %#v)", label, collection, got, want, filter)
	}
	return nil
}

func streamRequireStringField(doc map[string]any, key, want, label string) error {
	got, ok := streamString(doc[key])
	if !ok {
		return fmt.Errorf("%s: %s is not a string (%#v)", label, key, doc[key])
	}
	if got != want {
		return fmt.Errorf("%s: %s = %q, want %q", label, key, got, want)
	}
	return nil
}

func streamRequireIntField(doc map[string]any, key string, want int64, label string) error {
	got, ok := streamInt(doc[key])
	if !ok {
		return fmt.Errorf("%s: %s is not numeric (%#v)", label, key, doc[key])
	}
	if got != want {
		return fmt.Errorf("%s: %s = %d, want %d", label, key, got, want)
	}
	return nil
}

func streamRequireBoolField(doc map[string]any, key string, want bool, label string) error {
	got, ok := streamBool(doc[key])
	if !ok {
		return fmt.Errorf("%s: %s is not boolean (%#v)", label, key, doc[key])
	}
	if got != want {
		return fmt.Errorf("%s: %s = %v, want %v", label, key, got, want)
	}
	return nil
}

func streamRequireNilField(doc map[string]any, key, label string) error {
	if value, exists := doc[key]; exists && value != nil {
		return fmt.Errorf("%s: %s = %#v, want null/absent", label, key, value)
	}
	return nil
}

func streamRequireTimeNear(value any, center time.Time, tolerance time.Duration, label string) error {
	got, ok := streamTime(value)
	if !ok {
		return fmt.Errorf("%s: value is not a BSON date (%#v)", label, value)
	}
	diff := got.Sub(center)
	if diff < 0 {
		diff = -diff
	}
	if diff > tolerance {
		return fmt.Errorf("%s: time %s differs from %s by %s (tolerance %s)", label, got.UTC().Format(time.RFC3339Nano), center.UTC().Format(time.RFC3339Nano), diff, tolerance)
	}
	return nil
}

func streamRequireTimeEqual(value any, want time.Time, label string) error {
	got, ok := streamTime(value)
	if !ok {
		return fmt.Errorf("%s: value is not a BSON date (%#v)", label, value)
	}
	if !got.Equal(want) {
		return fmt.Errorf("%s: time = %s, want %s", label, got.UTC().Format(time.RFC3339Nano), want.UTC().Format(time.RFC3339Nano))
	}
	return nil
}

func streamErrorCode(value any) string {
	switch typed := value.(type) {
	case int:
		return fmt.Sprintf("%d", typed)
	case int32:
		return fmt.Sprintf("%d", typed)
	case int64:
		return fmt.Sprintf("%d", typed)
	case string:
		return typed
	default:
		return ""
	}
}
