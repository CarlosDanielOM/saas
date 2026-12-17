package doc

import (
	"bytes"
	"math"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestGetTraversesDottedPathsAcrossDocumentKinds(t *testing.T) {
	value := bson.M{
		"data": bson.D{
			{Key: "sessionID", Value: "séance-🎬"},
			{Key: "items", Value: bson.A{bson.M{"name": "第一"}, map[string]any{"name": "второй"}}},
			{Key: "attempt", Value: int32(2)},
			{Key: "nested", Value: map[string]string{"k": "v"}},
		},
	}
	if got := String(value, "data.sessionID"); got != "séance-🎬" {
		t.Fatalf("dotted path = %q", got)
	}
	if got := String(value, "data", "sessionID"); got != "séance-🎬" {
		t.Fatalf("split path = %q", got)
	}
	if got := String(value, "data.items.1.name"); got != "второй" {
		t.Fatalf("array path = %q", got)
	}
	if got := String(value, "data.nested.k"); got != "v" {
		t.Fatalf("string map = %q", got)
	}
	if Get(value, "data.items.01") != nil || Get(value, "data.items.9") != nil || Get(value, "data.missing.deeper") != nil {
		t.Fatal("invalid steps must return nil")
	}
	if got := Int(value, "data.attempt"); got != 2 {
		t.Fatalf("int = %d", got)
	}
	if String(value, "data.attempt") != "" {
		t.Fatal("String must not convert numbers")
	}
	if found, ok := Lookup(bson.M{"x": nil}, "x"); !ok || found != nil {
		t.Fatal("Lookup must report explicit null as present")
	}
	if _, ok := Lookup(bson.M{}, "x"); ok {
		t.Fatal("Lookup must report missing")
	}
	type wrapper struct{ Data bson.M }
	if Get(&wrapper{Data: bson.M{"a": 1}}, "Data") != nil {
		t.Fatal("plain structs are not traversed")
	}
}

type fields map[string]any

func (f fields) GetField(key string) (any, bool) { v, ok := f[key]; return v, ok }

func TestGetterAndTypedAccessors(t *testing.T) {
	now := time.Date(2026, 11, 2, 3, 4, 5, 678_000_000, time.UTC)
	value := fields{
		"when":   bson.NewDateTimeFromTime(now),
		"iso":    "2026-11-02T03:04:05.678Z",
		"float":  2.9,
		"neg":    -2.9,
		"huge":   1e300,
		"nan":    math.NaN(),
		"yes":    true,
		"map":    bson.D{{Key: "b", Value: 1}, {Key: "a", Value: 2}},
		"arr":    []string{"x", "y"},
		"string": "12",
	}
	if !Time(value, "when").Equal(now) || !Time(value, "iso").Equal(now) {
		t.Fatal("Time must accept DateTime and ISO text")
	}
	if Int(value, "float") != 2 || Int(value, "neg") != -2 || Int(value, "huge") != math.MaxInt64 || Int(value, "nan") != 0 {
		t.Fatal("Int must truncate and saturate")
	}
	if Int(value, "string") != 0 || Float(value, "string") != 0 {
		t.Fatal("typed numeric accessors do not parse strings")
	}
	if Number(value, "string") != 12 || Number(value, "missing") != 0 || !math.IsNaN(Number(value, "map")) {
		t.Fatal("Number must coerce like JavaScript")
	}
	if !Bool(value, "yes") || Bool(value, "string") {
		t.Fatal("Bool")
	}
	if m := Map(value, "map"); len(m) != 2 || m["a"] != 2 {
		t.Fatalf("Map = %v", m)
	}
	if a := Array(value, "arr"); len(a) != 2 || a[1] != "y" {
		t.Fatalf("Array = %v", a)
	}
	if Map(value, "arr") != nil || Array(value, "map") != nil {
		t.Fatal("mistyped accessors must return nil")
	}
}

func TestStringToNumberFollowsJavaScript(t *testing.T) {
	cases := map[string]float64{
		"": 0, "  \u00a0\ufeff": 0, " 42 ": 42, "-1.5e3": -1500, ".5": 0.5, "5.": 5, "0x1F": 31, "0b101": 5,
		"0o17": 15, "Infinity": math.Inf(1), "-Infinity": math.Inf(-1), "1e400": math.Inf(1),
	}
	for input, want := range cases {
		if got := StringToNumber(input); got != want {
			t.Errorf("StringToNumber(%q) = %v, want %v", input, got, want)
		}
	}
	for _, input := range []string{"abc", "1e", "inf", "NaN", "1_000", "-0x10", "0x", "1.2.3", "\u0085 1"} {
		if got := StringToNumber(input); !math.IsNaN(got) {
			t.Errorf("StringToNumber(%q) = %v, want NaN", input, got)
		}
	}
}

func TestTruthyAndNumberValue(t *testing.T) {
	for _, falsy := range []any{nil, false, 0, 0.0, math.NaN(), "", int32(0)} {
		if Truthy(falsy) {
			t.Errorf("Truthy(%#v) should be false", falsy)
		}
	}
	for _, truthy := range []any{true, 1, "0", bson.D{}, []any{}, -1.5} {
		if !Truthy(truthy) {
			t.Errorf("Truthy(%#v) should be true", truthy)
		}
	}
	if NumberValue(3) != int32(3) || NumberValue(3.5) != 3.5 || NumberValue(1e10) != 1e10 {
		t.Fatal("NumberValue shapes")
	}
	if _, ok := NumberValue(math.Copysign(0, -1)).(float64); !ok {
		t.Fatal("-0 stays a double")
	}
}

func TestWithKeepsPositionAndDoesNotMutate(t *testing.T) {
	original := bson.D{{Key: "a", Value: 1}, {Key: "attempt", Value: 1}, {Key: "z", Value: "ü"}}
	next := With(original, "attempt", 2)
	if Int(original, "attempt") != 1 {
		t.Fatal("With mutated its input")
	}
	if next[1].Key != "attempt" || Int(next, "attempt") != 2 || len(next) != 3 {
		t.Fatalf("With = %v", next)
	}
	added := With(nil, "attempt", 2)
	if len(added) != 1 || added[0].Key != "attempt" {
		t.Fatalf("With on nil = %v", added)
	}
	nested := bson.D{{Key: "inner", Value: bson.D{{Key: "k", Value: "v"}}}}
	copied := CloneD(nested)
	copied[0].Value.(bson.D)[0].Value = "changed"
	if String(nested, "inner.k") != "v" {
		t.Fatal("CloneD must deep-copy")
	}
}

func TestTextLimitsUseCodePointsAndBytes(t *testing.T) {
	text := "a😀é漢"
	if got := LimitRunes(text, 2); got != "a😀" {
		t.Fatalf("LimitRunes = %q", got)
	}
	if got := LimitRunes(text, 99); got != text || LimitRunes(text, 0) != "" {
		t.Fatal("LimitRunes bounds")
	}
	// "a" is 1 byte, the emoji 4, é 2, 漢 3.
	for limit, want := range map[int]string{0: "", 1: "a", 4: "a", 5: "a😀", 6: "a😀", 7: "a😀é", 9: "a😀é", 10: "a😀é漢"} {
		if got := LimitBytes(text, limit); got != want {
			t.Errorf("LimitBytes(%d) = %q, want %q", limit, got, want)
		}
	}
	invalid := "ab\xffcd"
	if got := LimitBytes(invalid, 3); got != "ab\xff" {
		t.Fatalf("invalid byte counts as one unit: %q", got)
	}
	if RuneCount("😀😀") != 2 {
		t.Fatal("RuneCount counts code points, not UTF-16 units")
	}
	if got := TrimSpace("\ufeff\u3000 hola\u2028\u00a0"); got != "hola" {
		t.Fatalf("TrimSpace = %q", got)
	}
	if got := TrimSpace("\u0085x\u0085"); got != "\u0085x\u0085" {
		t.Fatal("U+0085 is not JavaScript whitespace")
	}
}

func TestFormatNumberMatchesJavaScript(t *testing.T) {
	cases := map[float64]string{
		0: "0", 1: "1", -1: "-1", 0.1: "0.1", 1.5: "1.5", 123456789: "123456789", 1e21: "1e+21", 1e20: "100000000000000000000",
		1.5e21: "1.5e+21", 0.000001: "0.000001", 1e-7: "1e-7", 1.25e-7: "1.25e-7",
		1782950400: "1782950400", 1782950400.5: "1782950400.5", -123.456: "-123.456", 5e-324: "5e-324",
		math.MaxFloat64: "1.7976931348623157e+308", 1 << 53: "9007199254740992",
	}
	for input, want := range cases {
		if got := FormatNumber(input); got != want {
			t.Errorf("FormatNumber(%v) = %q, want %q", input, got, want)
		}
	}
	tenth, fifth := 0.1, 0.2
	if got := FormatNumber(tenth + fifth); got != "0.30000000000000004" {
		t.Errorf("runtime sum = %q", got)
	}
	if FormatNumber(math.NaN()) != "NaN" || FormatNumber(math.Inf(-1)) != "-Infinity" || FormatNumber(math.Copysign(0, -1)) != "0" {
		t.Fatal("special values")
	}
	if FormatInt(9007199254740993) != "9007199254740992" || FormatInt(-42) != "-42" {
		t.Fatal("FormatInt must round beyond 2^53 like a JS number")
	}
}

func TestISOTimeAndParse(t *testing.T) {
	at := time.Date(2026, 11, 2, 0, 0, 0, 999_999_999, time.FixedZone("x", 3600))
	if got := ISOTime(at); got != "2026-11-01T23:00:00.999Z" {
		t.Fatalf("ISOTime = %q", got)
	}
	if got := ISOTime(time.Date(-1, 1, 1, 0, 0, 0, 0, time.UTC)); got != "-000001-01-01T00:00:00.000Z" {
		t.Fatalf("negative year = %q", got)
	}
	valid := map[string]time.Time{
		"2026-11-02T00:00:00Z":          time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC),
		"2026-11-02T00:00:00.5Z":        time.Date(2026, 11, 2, 0, 0, 0, 500_000_000, time.UTC),
		"2026-11-02T00:00:00.123456Z":   time.Date(2026, 11, 2, 0, 0, 0, 123_000_000, time.UTC),
		"2026-11-02":                    time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC),
		"2026-11":                       time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"2026-11-02T01:30+01:30":        time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC),
		"2026-11-02T24:00:00Z":          time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC),
		"+002026-11-02T00:00:00.000Z":   time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC),
		"2024-02-29T12:00:00.000-05:00": time.Date(2024, 2, 29, 17, 0, 0, 0, time.UTC),
	}
	for input, want := range valid {
		got, ok := ParseISO(input)
		if !ok || !got.Equal(want) {
			t.Errorf("ParseISO(%q) = %v %v, want %v", input, got, ok, want)
		}
	}
	for _, input := range []string{"", "2026-13-01", "2025-02-29", "2026-11-02T25:00Z", "2026-11-02 00:00", "-000000-01-01", "2026-11-02T00:00:00.Z", "yesterday"} {
		if _, ok := ParseISO(input); ok {
			t.Errorf("ParseISO(%q) should fail", input)
		}
	}
	if got := JSTime(at); got.Nanosecond() != 999_000_000 || got.Location() != time.UTC {
		t.Fatalf("JSTime = %v", got)
	}
}

func TestUUID(t *testing.T) {
	id, err := UUIDFrom(bytes.NewReader(bytes.Repeat([]byte{0xff}, 16)))
	if err != nil || id != "ffffffff-ffff-4fff-bfff-ffffffffffff" {
		t.Fatalf("UUIDFrom = %q %v", id, err)
	}
	random := NewUUID()
	if !IsUUID(random) || random[14] != '4' || random == NewUUID() {
		t.Fatalf("NewUUID = %q", random)
	}
	if _, err := UUIDFrom(bytes.NewReader([]byte{1})); err == nil {
		t.Fatal("short source must fail")
	}
}
