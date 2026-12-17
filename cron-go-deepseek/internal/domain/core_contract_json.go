package domain

import (
	"math"
	"reflect"
	"regexp"
	"strconv"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	// DomainEventMaxJSONBytes is the combined payload/metadata JSON budget.
	DomainEventMaxJSONBytes = 256 * 1024
	maxSafeJSONInteger      = int64(9007199254740991)
	maxContractJSONDepth    = 32
)

var contractDatePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|[+-][0-9]{2}:[0-9]{2})$`)

type contractChecker struct {
	err error
}

func (c *contractChecker) fail(reason string) {
	if c.err == nil {
		c.err = &ContractError{Reason: reason}
	}
}

func (c *contractChecker) require(condition bool, reason string) bool {
	if !condition {
		c.fail(reason)
	}
	return condition
}

func (c *contractChecker) text(value any, field string) (string, bool) {
	s, ok := value.(string)
	if !ok || !utf8.ValidString(s) || s == "" || trimSpaceString(s) != s {
		c.fail(field + " is required and must be a nonblank string")
		return "", false
	}
	return s, true
}

func (c *contractChecker) count(value any, field string, minimum int64) bool {
	n, ok := numericInt64(value)
	if !ok || n < minimum || n > maxSafeJSONInteger || n < -maxSafeJSONInteger {
		c.fail(field + " must be a safe integer >= " + strconv.FormatInt(minimum, 10))
		return false
	}
	return true
}

func (c *contractChecker) record(value any, field string) (map[string]any, bool) {
	record, ok := plainRecord(value)
	if !ok {
		c.fail(field + " must be a plain record")
		return nil, false
	}
	return record, true
}

func (c *contractChecker) date(value any, field string, allowTime bool) (time.Time, bool) {
	if allowTime {
		if t, ok := timeValue(value); ok {
			if t.IsZero() {
				c.fail(field + " must be a valid date")
				return time.Time{}, false
			}
			return t, true
		}
	}
	text, ok := value.(string)
	if !ok || !contractDatePattern.MatchString(text) {
		c.fail(field + " must be a valid date")
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		c.fail(field + " must be a valid date")
		return time.Time{}, false
	}
	year := parsed.Year()
	month := parsed.Month()
	day := parsed.Day()
	if year < 0 || month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) || parsed.Hour() >= 24 {
		c.fail(field + " must be a valid date")
		return time.Time{}, false
	}
	return parsed, true
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func timeValue(value any) (time.Time, bool) {
	switch t := value.(type) {
	case time.Time:
		return t, true
	case *time.Time:
		if t == nil {
			return time.Time{}, false
		}
		return *t, true
	case bson.DateTime:
		return t.Time(), true
	default:
		return time.Time{}, false
	}
}

func trimSpaceString(value string) string {
	start := 0
	for start < len(value) {
		r, size := utf8.DecodeRuneInString(value[start:])
		if !isUnicodeSpace(r) {
			break
		}
		start += size
	}
	end := len(value)
	for end > start {
		r, size := utf8.DecodeLastRuneInString(value[start:end])
		if !isUnicodeSpace(r) {
			break
		}
		end -= size
	}
	return value[start:end]
}

func isUnicodeSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680,
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
		0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return false
}

func lookupField(document any, key string) (any, bool) {
	if document == nil {
		return nil, false
	}
	switch typed := document.(type) {
	case bson.M:
		value, ok := typed[key]
		return value, ok
	case map[string]any:
		value, ok := typed[key]
		return value, ok
	case bson.D:
		for i := len(typed) - 1; i >= 0; i-- {
			if typed[i].Key == key {
				return typed[i].Value, true
			}
		}
		return nil, false
	}
	rv := reflect.ValueOf(document)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String {
		return nil, false
	}
	keyValue := reflect.ValueOf(key)
	if keyValue.Type() != rv.Type().Key() {
		keyValue = keyValue.Convert(rv.Type().Key())
	}
	found := rv.MapIndex(keyValue)
	if !found.IsValid() {
		return nil, false
	}
	return found.Interface(), true
}

func lookupPath(document any, path ...string) (any, bool) {
	current := document
	for _, key := range path {
		value, ok := lookupField(current, key)
		if !ok {
			return nil, false
		}
		current = value
	}
	return current, true
}

func plainRecord(value any) (map[string]any, bool) {
	if value == nil {
		return nil, false
	}
	switch typed := value.(type) {
	case bson.M:
		if typed == nil {
			return nil, false
		}
		return map[string]any(typed), true
	case map[string]any:
		if typed == nil {
			return nil, false
		}
		return typed, true
	case bson.D:
		if typed == nil {
			return nil, false
		}
		out := make(map[string]any, len(typed))
		for _, element := range typed {
			out[element.Key] = element.Value
		}
		return out, true
	}
	rv := reflect.ValueOf(value)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String || rv.IsNil() {
		return nil, false
	}
	out := make(map[string]any, rv.Len())
	iterator := rv.MapRange()
	for iterator.Next() {
		if !iterator.Value().CanInterface() {
			return nil, false
		}
		out[iterator.Key().String()] = iterator.Value().Interface()
	}
	return out, true
}

func arrayValues(value any) ([]any, bool) {
	if value == nil {
		return nil, false
	}
	if document, ok := value.(bson.D); ok && document != nil {
		return nil, false
	}
	switch typed := value.(type) {
	case bson.A:
		if typed == nil {
			return nil, false
		}
		return []any(typed), true
	case []any:
		if typed == nil {
			return nil, false
		}
		return typed, true
	}
	rv := reflect.ValueOf(value)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
		return nil, false
	}
	if rv.Kind() == reflect.Slice && rv.IsNil() {
		return nil, false
	}
	if rv.Type().Elem().Kind() == reflect.Uint8 {
		return nil, false
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		element := rv.Index(i)
		if !element.CanInterface() {
			return nil, false
		}
		out[i] = element.Interface()
	}
	return out, true
}

func numericInt64(value any) (int64, bool) {
	switch n := value.(type) {
	case int:
		return int64(n), true
	case int8:
		return int64(n), true
	case int16:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		if uint64(n) > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case uint8:
		return int64(n), true
	case uint16:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		if n > math.MaxInt64 {
			return 0, false
		}
		return int64(n), true
	case float32:
		return int64FromFloat(float64(n))
	case float64:
		return int64FromFloat(n)
	default:
		return 0, false
	}
}

func int64FromFloat(value float64) (int64, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
		return 0, false
	}
	if value < -9223372036854775808.0 || value >= 9223372036854775808.0 {
		return 0, false
	}
	return int64(value), true
}

func numericFloat64(value any) (float64, bool) {
	switch n := value.(type) {
	case int:
		return float64(n), true
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		f := float64(n)
		return f, !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	default:
		return 0, false
	}
}

// checkContractJSON implements the bounded JSON walk from the TypeScript
// contracts. Sizes are native UTF-8 bytes; invalid UTF-8 is rejected instead
// of being replaced or measured as UTF-16 code units.
func checkContractJSON(checker *contractChecker, value any, sdk bool) {
	bytes := 0
	ancestors := make(map[uintptr]bool)
	checkJSONValue(checker, value, 0, ancestors, &bytes, sdk)
}

func checkJSONValue(checker *contractChecker, value any, depth int, ancestors map[uintptr]bool, bytes *int, sdk bool) {
	if !checker.require(depth <= maxContractJSONDepth, "JSON nesting exceeds 32 levels") {
		return
	}
	if value == nil {
		*bytes += 5
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		return
	}
	switch typed := value.(type) {
	case bool:
		*bytes += 5
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		return
	case string:
		if !checker.require(utf8.ValidString(typed), "payload and metadata must be JSON-safe") {
			return
		}
		checker.require(len(typed) <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		*bytes += jsonStringBytes(typed)
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		return
	case time.Time:
		if !checker.require(sdk, "payload and metadata must be JSON-safe") {
			return
		}
		*bytes += 26
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		return
	case *time.Time:
		if typed == nil || !sdk {
			checker.fail("payload and metadata must be JSON-safe")
			return
		}
		*bytes += 26
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		return
	case bson.DateTime:
		if !checker.require(sdk, "payload and metadata must be JSON-safe") {
			return
		}
		*bytes += 26
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		return
	}
	if number, ok := numericFloat64(value); ok {
		if !checker.require(jsNumberSafe(value, number), "JSON numbers must be finite and integers must be safe") {
			return
		}
		*bytes += len(formatJSONNumber(value, number))
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		return
	}
	if _, isNumber := value.(bson.Decimal128); isNumber {
		checker.fail("JSON numbers must be finite and integers must be safe")
		return
	}
	if keys, values, pointer, ok := typedRecordValue(value); ok {
		checkJSONObject(checker, keys, values, pointer, depth, ancestors, bytes, sdk)
		return
	}
	if array, ok := arrayValues(value); ok {
		pointer := containerPointer(value)
		if !checker.require(!ancestors[pointer] || pointer == 0, "JSON must not contain cycles") {
			return
		}
		if pointer != 0 {
			ancestors[pointer] = true
			defer delete(ancestors, pointer)
		}
		*bytes += 2
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		for _, item := range array {
			*bytes += 1
			checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
			checkJSONValue(checker, item, depth+1, ancestors, bytes, sdk)
			if checker.err != nil {
				return
			}
		}
		return
	}
	checker.fail("payload and metadata must be JSON-safe")
}

func typedRecordValue(value any) ([]string, []any, uintptr, bool) {
	switch typed := value.(type) {
	case bson.M:
		if typed == nil {
			return nil, nil, 0, false
		}
		keys, values := recordContents(typed)
		return keys, values, containerPointer(typed), true
	case map[string]any:
		if typed == nil {
			return nil, nil, 0, false
		}
		keys, values := recordContents(typed)
		return keys, values, containerPointer(typed), true
	case bson.D:
		if typed == nil {
			return nil, nil, 0, false
		}
		keys := make([]string, 0, len(typed))
		values := make([]any, 0, len(typed))
		for _, element := range typed {
			keys = append(keys, element.Key)
			values = append(values, element.Value)
		}
		return keys, values, containerPointer(typed), true
	}
	rv := reflect.ValueOf(value)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return nil, nil, 0, false
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() || rv.Kind() != reflect.Map || rv.Type().Key().Kind() != reflect.String || rv.IsNil() {
		return nil, nil, 0, false
	}
	keys := make([]string, 0, rv.Len())
	values := make([]any, 0, rv.Len())
	iterator := rv.MapRange()
	for iterator.Next() {
		if !iterator.Value().CanInterface() {
			return nil, nil, 0, false
		}
		keys = append(keys, iterator.Key().String())
		values = append(values, iterator.Value().Interface())
	}
	return keys, values, containerPointer(value), true
}

func recordContents(document map[string]any) ([]string, []any) {
	keys := make([]string, 0, len(document))
	values := make([]any, 0, len(document))
	for key, value := range document {
		keys = append(keys, key)
		values = append(values, value)
	}
	return keys, values
}

func checkJSONObject(checker *contractChecker, keys []string, values []any, pointer uintptr, depth int, ancestors map[uintptr]bool, bytes *int, sdk bool) {
	if pointer != 0 {
		if !checker.require(!ancestors[pointer], "JSON must not contain cycles") {
			return
		}
		ancestors[pointer] = true
		defer delete(ancestors, pointer)
	}
	*bytes += 2
	checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
	for index, key := range keys {
		if !checker.require(utf8.ValidString(key), "payload and metadata must be JSON-safe") {
			return
		}
		if !checker.require(key != "__proto__" && key != "prototype" && key != "constructor", "JSON contains an unsafe property") {
			return
		}
		checker.require(len(key) <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		*bytes += jsonStringBytes(key) + 2
		checker.require(*bytes <= DomainEventMaxJSONBytes, "JSON exceeds 256 KiB")
		checkJSONValue(checker, values[index], depth+1, ancestors, bytes, sdk)
		if checker.err != nil {
			return
		}
	}
}

func containerPointer(value any) uintptr {
	if value == nil {
		return 0
	}
	rv := reflect.ValueOf(value)
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return 0
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return 0
	}
	switch rv.Kind() {
	case reflect.Map, reflect.Slice, reflect.Chan, reflect.UnsafePointer, reflect.Pointer:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return 0
		}
		if rv.Kind() == reflect.Map && rv.IsNil() {
			return 0
		}
		return rv.Pointer()
	default:
		return 0
	}
}

func jsNumberSafe(value any, asFloat float64) bool {
	if math.IsNaN(asFloat) || math.IsInf(asFloat, 0) {
		return false
	}
	if math.Trunc(asFloat) == asFloat {
		if asFloat > float64(maxSafeJSONInteger) || asFloat < -float64(maxSafeJSONInteger) {
			return false
		}
	}
	if integer, ok := value.(int64); ok {
		if integer > maxSafeJSONInteger || integer < -maxSafeJSONInteger {
			return false
		}
	}
	if unsigned, ok := value.(uint64); ok && unsigned > uint64(maxSafeJSONInteger) {
		return false
	}
	if integer, ok := value.(int); ok {
		if int64(integer) > maxSafeJSONInteger || int64(integer) < -maxSafeJSONInteger {
			return false
		}
	}
	if unsigned, ok := value.(uint); ok && uint64(unsigned) > uint64(maxSafeJSONInteger) {
		return false
	}
	return true
}

func formatJSONNumber(value any, asFloat float64) string {
	if asFloat == 0 {
		return "0"
	}
	switch typed := value.(type) {
	case int:
		return strconv.FormatInt(int64(typed), 10)
	case int8:
		return strconv.FormatInt(int64(typed), 10)
	case int16:
		return strconv.FormatInt(int64(typed), 10)
	case int32:
		return strconv.FormatInt(int64(typed), 10)
	case int64:
		return strconv.FormatInt(typed, 10)
	case uint:
		return strconv.FormatUint(uint64(typed), 10)
	case uint8:
		return strconv.FormatUint(uint64(typed), 10)
	case uint16:
		return strconv.FormatUint(uint64(typed), 10)
	case uint32:
		return strconv.FormatUint(uint64(typed), 10)
	case uint64:
		return strconv.FormatUint(typed, 10)
	default:
		return strconv.FormatFloat(asFloat, 'g', -1, 64)
	}
}

func jsonStringBytes(value string) int {
	size := 2
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == '"' || c == '\\':
			size += 2
		case c == '\b' || c == '\f' || c == '\n' || c == '\r' || c == '\t':
			size += 2
		case c < 0x20:
			size += 6
		default:
			size++
		}
	}
	return size
}
