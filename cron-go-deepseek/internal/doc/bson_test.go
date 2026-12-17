package doc

import (
	"math"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type namedString string

func mustDecimal(t *testing.T, s string) bson.Decimal128 {
	t.Helper()
	d, err := bson.ParseDecimal128(s)
	if err != nil {
		t.Fatalf("ParseDecimal128(%q): %v", s, err)
	}
	return d
}

func TestGetTraversal(t *testing.T) {
	oid := bson.ObjectID{0x65, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b}
	when := time.Date(2026, 12, 17, 1, 2, 3, 456000000, time.UTC)
	dt := bson.NewDateTimeFromTime(when)
	dec := mustDecimal(t, "12.5")
	doc := bson.D{
		{Key: "id", Value: oid},
		{Key: "when", Value: when},
		{Key: "dt", Value: dt},
		{Key: "amount", Value: dec},
		{Key: "channel", Value: bson.D{
			{Key: "id", Value: "ch-1"},
			{Key: "meta", Value: bson.M{
				"tags":   bson.A{"alpha", bson.D{{Key: "name", Value: "beta"}}},
				"counts": []int{3, 4, 5},
				"nested": map[string]any{"ok": true},
				"typed":  map[string]int{"x": 7},
			}},
		}},
		{Key: "items", Value: []bson.M{{"id": "a"}, {"id": "b"}}},
		{Key: "arr", Value: [2]string{"x", "y"}},
		{Key: "ptr", Value: &bson.M{"k": "v"}},
		{Key: "nilMap", Value: bson.M(nil)},
		{Key: "nilSlice", Value: bson.A(nil)},
		{Key: "empty", Value: bson.Null{}},
	}

	tests := []struct {
		name string
		path []string
		want any
	}{
		{"variadic path", []string{"channel", "id"}, "ch-1"},
		{"dotted bson.D/M path", []string{"channel.meta.tags.0"}, "alpha"},
		{"array of documents", []string{"channel.meta.tags.1.name"}, "beta"},
		{"typed slice index", []string{"channel.meta.counts.2"}, 5},
		{"plain map nested", []string{"channel.meta.nested.ok"}, true},
		{"typed map value", []string{"channel.meta.typed.x"}, 7},
		{"slice of bson.M", []string{"items.1.id"}, "b"},
		{"fixed array index", []string{"arr.1"}, "y"},
		{"pointer map", []string{"ptr.k"}, "v"},
		{"mixed dotted and variadic", []string{"channel.meta.tags", "0"}, "alpha"},
		{"concrete ObjectID", []string{"id"}, oid},
		{"concrete time", []string{"when"}, when},
		{"concrete DateTime", []string{"dt"}, dt},
		{"concrete Decimal128", []string{"amount"}, dec},
		{"missing root key", []string{"missing"}, nil},
		{"missing nested", []string{"channel.missing.deep"}, nil},
		{"missing through nil map", []string{"nilMap.x"}, nil},
		{"missing through nil slice", []string{"nilSlice.0"}, nil},
		{"scalar intermediate", []string{"channel.id.deep"}, nil},
		{"null marker is not traversable", []string{"empty.x"}, nil},
		{"array out of range", []string{"channel.meta.tags.9"}, nil},
		{"array negative index", []string{"channel.meta.tags.-1"}, nil},
		{"array nonnumeric index", []string{"channel.meta.tags.foo"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Get(doc, tt.path...); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Get(doc, %q) = %#v, want %#v", tt.path, got, tt.want)
			}
		})
	}
}

func TestGetPreservesConcreteValues(t *testing.T) {
	oid := bson.ObjectID{0x65, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b}
	when := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	dt := bson.NewDateTimeFromTime(when)
	dec := mustDecimal(t, "12.5")
	doc := bson.M{
		"id":   oid,
		"dt":   dt,
		"when": when,
		"dec":  dec,
		"d":    bson.D{{Key: "x", Value: 1}},
		"a":    bson.A{1, "x"},
	}

	checks := []struct {
		path string
		want any
	}{
		{"id", oid},
		{"dt", dt},
		{"when", when},
		{"dec", dec},
		{"d", bson.D{{Key: "x", Value: 1}}},
		{"a", bson.A{1, "x"}},
	}
	for _, tt := range checks {
		got := Get(doc, tt.path)
		if reflect.TypeOf(got) != reflect.TypeOf(tt.want) {
			t.Fatalf("Get(%q) type = %T, want %T", tt.path, got, tt.want)
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Fatalf("Get(%q) = %#v, want %#v", tt.path, got, tt.want)
		}
	}
}

func TestGetRootAndEdgeCases(t *testing.T) {
	doc := bson.M{"a": "b", "nil": nil}
	if got := Get(doc); !reflect.DeepEqual(got, doc) {
		t.Fatalf("Get(doc) = %#v, want %#v", got, doc)
	}
	if got := Get("root"); got != "root" {
		t.Fatalf("Get(\"root\") = %#v, want root", got)
	}
	if got := Get(nil); got != nil {
		t.Fatalf("Get(nil) = %#v, want nil", got)
	}
	if got := Get(doc, "nil"); got != nil {
		t.Fatalf("Get(doc, nil key) = %#v, want nil", got)
	}
	if got := Get(nil, "a"); got != nil {
		t.Fatalf("Get(nil, a) = %#v, want nil", got)
	}
	if got := Get(bson.M(nil), "a"); got != nil {
		t.Fatalf("Get(nil bson.M, a) = %#v, want nil", got)
	}
	if got := Get(bson.A(nil), "0"); got != nil {
		t.Fatalf("Get(nil bson.A, 0) = %#v, want nil", got)
	}
	if got := Get(bson.D(nil), "a"); got != nil {
		t.Fatalf("Get(nil bson.D, a) = %#v, want nil", got)
	}
	var nilDoc *bson.M
	if got := Get(nilDoc, "a"); got != nil {
		t.Fatalf("Get(nil *bson.M, a) = %#v, want nil", got)
	}
	if got := Get(map[int]string{1: "x"}, "1"); got != nil {
		t.Fatalf("Get(int map, 1) = %#v, want nil", got)
	}
	ptrMap := bson.M{"a": "b"}
	if got := Get(&ptrMap, "a"); got != "b" {
		t.Fatalf("Get(*bson.M, a) = %#v, want b", got)
	}
	ptrD := bson.D{{Key: "a", Value: "b"}}
	if got := Get(&ptrD, "a"); got != "b" {
		t.Fatalf("Get(*bson.D, a) = %#v, want b", got)
	}
}

func TestStringAccessor(t *testing.T) {
	oid := bson.ObjectID{0x65, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b}
	when := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	doc := bson.M{
		"s":      "hello 😀",
		"named":  namedString("named"),
		"n":      int32(42),
		"f":      3.5,
		"b":      true,
		"id":     oid,
		"dt":     bson.NewDateTimeFromTime(when),
		"t":      when,
		"dec":    mustDecimal(t, "12.5"),
		"m":      bson.M{"x": "y"},
		"d":      bson.D{{Key: "x", Value: "y"}},
		"a":      bson.A{"x"},
		"nil":    nil,
		"nested": bson.M{"s": "deep"},
	}
	tests := []struct {
		name string
		path []string
		want string
	}{
		{"string", []string{"s"}, "hello 😀"},
		{"named string", []string{"named"}, "named"},
		{"number is not text", []string{"n"}, ""},
		{"float is not text", []string{"f"}, ""},
		{"bool is not text", []string{"b"}, ""},
		{"ObjectID is not text", []string{"id"}, ""},
		{"DateTime is not text", []string{"dt"}, ""},
		{"time is not text", []string{"t"}, ""},
		{"Decimal128 is not text", []string{"dec"}, ""},
		{"map is not text", []string{"m"}, ""},
		{"bson.D is not text", []string{"d"}, ""},
		{"array is not text", []string{"a"}, ""},
		{"nil", []string{"nil"}, ""},
		{"missing", []string{"missing"}, ""},
		{"dotted nested", []string{"nested.s"}, "deep"},
		{"variadic nested", []string{"nested", "s"}, "deep"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := String(doc, tt.path...); got != tt.want {
				t.Fatalf("String(doc, %q) = %q, want %q", tt.path, got, tt.want)
			}
		})
	}
	if got := String("root"); got != "root" {
		t.Fatalf("String(root) = %q, want root", got)
	}
	if got := String(nil); got != "" {
		t.Fatalf("String(nil) = %q, want empty", got)
	}
}

func TestFloatAccessor(t *testing.T) {
	oid := bson.ObjectID{0x65, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b}
	when := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	doc := bson.M{
		"f64":    1.5,
		"f32":    float32(2.5),
		"i":      int(-3),
		"i8":     int8(-8),
		"i16":    int16(-16),
		"i32":    int32(-32),
		"i64":    int64(-64),
		"u":      uint(7),
		"u8":     uint8(8),
		"u16":    uint16(16),
		"u32":    uint32(32),
		"u64":    uint64(64),
		"dec":    mustDecimal(t, "12.5"),
		"decNaN": mustDecimal(t, "NaN"),
		"decInf": mustDecimal(t, "Infinity"),
		"s":      "1.5",
		"b":      true,
		"id":     oid,
		"dt":     bson.NewDateTimeFromTime(when),
		"t":      when,
		"m":      bson.M{"x": 1.0},
		"a":      bson.A{1.0},
		"nil":    nil,
		"nested": bson.M{"n": 9.25},
	}
	tests := []struct {
		name string
		path []string
		want float64
	}{
		{"float64", []string{"f64"}, 1.5},
		{"float32", []string{"f32"}, 2.5},
		{"int", []string{"i"}, -3},
		{"int8", []string{"i8"}, -8},
		{"int16", []string{"i16"}, -16},
		{"int32", []string{"i32"}, -32},
		{"int64", []string{"i64"}, -64},
		{"uint", []string{"u"}, 7},
		{"uint8", []string{"u8"}, 8},
		{"uint16", []string{"u16"}, 16},
		{"uint32", []string{"u32"}, 32},
		{"uint64", []string{"u64"}, 64},
		{"Decimal128", []string{"dec"}, 12.5},
		{"Decimal128 NaN", []string{"decNaN"}, math.NaN()},
		{"Decimal128 Infinity", []string{"decInf"}, math.Inf(1)},
		{"string is not numeric", []string{"s"}, 0},
		{"bool is not numeric", []string{"b"}, 0},
		{"ObjectID is not numeric", []string{"id"}, 0},
		{"DateTime is not numeric", []string{"dt"}, 0},
		{"time is not numeric", []string{"t"}, 0},
		{"map is not numeric", []string{"m"}, 0},
		{"array is not numeric", []string{"a"}, 0},
		{"nil", []string{"nil"}, 0},
		{"missing", []string{"missing"}, 0},
		{"nested", []string{"nested.n"}, 9.25},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Float(doc, tt.path...)
			if math.IsNaN(tt.want) {
				if !math.IsNaN(got) {
					t.Fatalf("Float(doc, %q) = %v, want NaN", tt.path, got)
				}
				return
			}
			if got != tt.want {
				t.Fatalf("Float(doc, %q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
	if got := Float(nil); got != 0 {
		t.Fatalf("Float(nil) = %v, want 0", got)
	}
}

func TestIntAccessor(t *testing.T) {
	when := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	doc := bson.M{
		"i":           int(5),
		"i8":          int8(-8),
		"i16":         int16(-16),
		"i32":         int32(-32),
		"i64":         int64(-64),
		"u":           uint(7),
		"u8":          uint8(8),
		"u16":         uint16(16),
		"u32":         uint32(32),
		"u64":         uint64(64),
		"u64Overflow": uint64(math.MaxInt64) + 1,
		"fInt":        float64(42),
		"f32Int":      float32(8),
		"fNeg":        float64(-7),
		"fMin":        float64(math.MinInt64),
		"fMaxEdge":    float64(9223372036854775808.0),
		"fFraction":   1.5,
		"fNaN":        math.NaN(),
		"fInf":        math.Inf(1),
		"dec":         mustDecimal(t, "42"),
		"decDotZero":  mustDecimal(t, "42.0"),
		"decFrac":     mustDecimal(t, "42.5"),
		"decNeg":      mustDecimal(t, "-17"),
		"decExp":      mustDecimal(t, "1E+3"),
		"decNaN":      mustDecimal(t, "NaN"),
		"s":           "42",
		"b":           true,
		"dt":          bson.NewDateTimeFromTime(when),
		"t":           when,
		"m":           bson.M{"x": 1},
		"a":           bson.A{1},
		"nil":         nil,
		"nested":      bson.M{"n": int32(11)},
	}
	tests := []struct {
		name string
		path []string
		want int64
	}{
		{"int", []string{"i"}, 5},
		{"int8", []string{"i8"}, -8},
		{"int16", []string{"i16"}, -16},
		{"int32", []string{"i32"}, -32},
		{"int64", []string{"i64"}, -64},
		{"uint", []string{"u"}, 7},
		{"uint8", []string{"u8"}, 8},
		{"uint16", []string{"u16"}, 16},
		{"uint32", []string{"u32"}, 32},
		{"uint64", []string{"u64"}, 64},
		{"uint64 overflow", []string{"u64Overflow"}, 0},
		{"integral float64", []string{"fInt"}, 42},
		{"integral float32", []string{"f32Int"}, 8},
		{"negative integral float", []string{"fNeg"}, -7},
		{"min int64 float", []string{"fMin"}, math.MinInt64},
		{"max int64 edge float", []string{"fMaxEdge"}, 0},
		{"fractional float is not truncated", []string{"fFraction"}, 0},
		{"NaN float", []string{"fNaN"}, 0},
		{"Inf float", []string{"fInf"}, 0},
		{"Decimal128 integer", []string{"dec"}, 42},
		{"Decimal128 integral with exponent", []string{"decDotZero"}, 42},
		{"Decimal128 fraction", []string{"decFrac"}, 0},
		{"Decimal128 negative", []string{"decNeg"}, -17},
		{"Decimal128 exponent", []string{"decExp"}, 1000},
		{"Decimal128 NaN", []string{"decNaN"}, 0},
		{"string is not numeric", []string{"s"}, 0},
		{"bool is not numeric", []string{"b"}, 0},
		{"DateTime is not numeric", []string{"dt"}, 0},
		{"time is not numeric", []string{"t"}, 0},
		{"map is not numeric", []string{"m"}, 0},
		{"array is not numeric", []string{"a"}, 0},
		{"nil", []string{"nil"}, 0},
		{"missing", []string{"missing"}, 0},
		{"nested", []string{"nested.n"}, 11},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Int(doc, tt.path...); got != tt.want {
				t.Fatalf("Int(doc, %q) = %d, want %d", tt.path, got, tt.want)
			}
		})
	}
	if got := Int(nil); got != 0 {
		t.Fatalf("Int(nil) = %d, want 0", got)
	}
}

func TestBoolAccessor(t *testing.T) {
	doc := bson.M{
		"true":    true,
		"false":   false,
		"s":       "true",
		"n":       int32(1),
		"nil":     nil,
		"m":       bson.M{},
		"nested":  bson.M{"ok": true},
		"missing": nil,
	}
	tests := []struct {
		name string
		path []string
		want bool
	}{
		{"true", []string{"true"}, true},
		{"false", []string{"false"}, false},
		{"string is not bool", []string{"s"}, false},
		{"number is not bool", []string{"n"}, false},
		{"nil", []string{"nil"}, false},
		{"map is not bool", []string{"m"}, false},
		{"missing", []string{"missing"}, false},
		{"nested", []string{"nested.ok"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Bool(doc, tt.path...); got != tt.want {
				t.Fatalf("Bool(doc, %q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
	if got := Bool(nil); got != false {
		t.Fatalf("Bool(nil) = %v, want false", got)
	}
}

func TestTimeAccessor(t *testing.T) {
	when := time.Date(2026, 12, 17, 1, 2, 3, 456000000, time.UTC)
	dt := bson.NewDateTimeFromTime(when)
	doc := bson.M{
		"t":       when,
		"ptr":     &when,
		"dt":      dt,
		"s":       when.Format(time.RFC3339Nano),
		"n":       when.Unix(),
		"nil":     nil,
		"m":       bson.M{},
		"nested":  bson.M{"at": when},
		"missing": nil,
	}
	tests := []struct {
		name string
		path []string
		want time.Time
	}{
		{"time.Time", []string{"t"}, when},
		{"pointer time.Time", []string{"ptr"}, when},
		{"bson.DateTime", []string{"dt"}, when},
		{"string is not time", []string{"s"}, time.Time{}},
		{"number is not time", []string{"n"}, time.Time{}},
		{"nil", []string{"nil"}, time.Time{}},
		{"map is not time", []string{"m"}, time.Time{}},
		{"missing", []string{"missing"}, time.Time{}},
		{"nested", []string{"nested.at"}, when},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Time(doc, tt.path...)
			if tt.want.IsZero() {
				if !got.IsZero() {
					t.Fatalf("Time(doc, %q) = %v, want zero time", tt.path, got)
				}
				return
			}
			if !got.Equal(tt.want) {
				t.Fatalf("Time(doc, %q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
	if got := Time(doc, "t"); got.Location() != when.Location() {
		t.Fatalf("Time(doc, t) location = %v, want %v", got.Location(), when.Location())
	}
	if got := Time(nil); !got.IsZero() {
		t.Fatalf("Time(nil) = %v, want zero time", got)
	}
}

func TestMapAccessor(t *testing.T) {
	oid := bson.ObjectID{0x65, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b}
	m := bson.M{"a": 1}
	ptrMap := bson.M{"a": 1}
	doc := bson.M{
		"m":       m,
		"d":       bson.D{{Key: "a", Value: 1}, {Key: "id", Value: oid}},
		"nilD":    bson.D(nil),
		"plain":   map[string]any{"a": 1},
		"typed":   map[string]int{"a": 1},
		"nilMap":  bson.M(nil),
		"nilFlat": map[string]any(nil),
		"ptr":     &ptrMap,
		"str":     "x",
		"arr":     bson.A{1},
		"bytes":   []byte{1, 2},
		"nested":  bson.M{"inner": bson.M{"a": 2}},
	}
	tests := []struct {
		name string
		path []string
		want bson.M
	}{
		{"bson.M", []string{"m"}, bson.M{"a": 1}},
		{"bson.D conversion", []string{"d"}, bson.M{"a": 1, "id": oid}},
		{"nil bson.D", []string{"nilD"}, nil},
		{"map[string]any", []string{"plain"}, bson.M{"a": 1}},
		{"map[string]int", []string{"typed"}, bson.M{"a": 1}},
		{"nil bson.M", []string{"nilMap"}, nil},
		{"nil map[string]any", []string{"nilFlat"}, nil},
		{"pointer map", []string{"ptr"}, bson.M{"a": 1}},
		{"string is not map", []string{"str"}, nil},
		{"array is not map", []string{"arr"}, nil},
		{"bytes are not map", []string{"bytes"}, nil},
		{"missing", []string{"missing"}, nil},
		{"nested", []string{"nested.inner"}, bson.M{"a": 2}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Map(doc, tt.path...); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Map(doc, %q) = %#v, want %#v", tt.path, got, tt.want)
			}
		})
	}
	if got := Map(doc, "m"); !reflect.DeepEqual(got, m) {
		t.Fatalf("Map(doc, m) = %#v, want %#v", got, m)
	}
	if got := Map(nil); got != nil {
		t.Fatalf("Map(nil) = %#v, want nil", got)
	}
}

func TestArrayAccessor(t *testing.T) {
	oid := bson.ObjectID{0x65, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b}
	ptrArr := bson.A{9}
	doc := bson.M{
		"a":         bson.A{1, "x", oid},
		"plain":     []any{1, 2},
		"typedMs":   []bson.M{{"a": 1}},
		"fixed":     [2]string{"a", "b"},
		"nilA":      bson.A(nil),
		"nilPlain":  []any(nil),
		"nilTyped":  []int(nil),
		"bytes":     []byte{1, 2},
		"byteArray": [2]byte{1, 2},
		"d":         bson.D{{Key: "a", Value: 1}},
		"m":         bson.M{},
		"str":       "abc",
		"ptr":       &ptrArr,
		"nested":    bson.M{"list": bson.A{"z"}},
	}
	tests := []struct {
		name string
		path []string
		want bson.A
	}{
		{"bson.A", []string{"a"}, bson.A{1, "x", oid}},
		{"[]any", []string{"plain"}, bson.A{1, 2}},
		{"typed slice", []string{"typedMs"}, bson.A{bson.M{"a": 1}}},
		{"fixed array", []string{"fixed"}, bson.A{"a", "b"}},
		{"nil bson.A", []string{"nilA"}, nil},
		{"nil []any", []string{"nilPlain"}, nil},
		{"nil typed slice", []string{"nilTyped"}, nil},
		{"bytes are not array", []string{"bytes"}, nil},
		{"byte array is not array", []string{"byteArray"}, nil},
		{"bson.D is not array", []string{"d"}, nil},
		{"map is not array", []string{"m"}, nil},
		{"string is not array", []string{"str"}, nil},
		{"pointer array", []string{"ptr"}, bson.A{9}},
		{"missing", []string{"missing"}, nil},
		{"nested", []string{"nested.list"}, bson.A{"z"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Array(doc, tt.path...); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Array(doc, %q) = %#v, want %#v", tt.path, got, tt.want)
			}
		})
	}
	if got := Array(nil); got != nil {
		t.Fatalf("Array(nil) = %#v, want nil", got)
	}
}
