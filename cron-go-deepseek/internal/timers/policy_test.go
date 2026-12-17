package timers

import (
	"math"
	"testing"
)

func floatPointer(value float64) *float64 {
	return &value
}

func TestParseTimerFrequencyInput(t *testing.T) {
	cases := []struct {
		raw  string
		want *float64
	}{
		{"7", floatPointer(7)},
		{"7m", floatPointer(7)},
		{"2h", floatPointer(120)},
		{" \uFEFF7M ", floatPointer(7)},
		{"0", nil},
		{"1.5h", nil},
		{"abc", nil},
		{"-5", nil},
		{"²", nil},
	}
	for _, tc := range cases {
		got := ParseTimerFrequencyInput(tc.raw)
		if tc.want == nil {
			if got != nil {
				t.Fatalf("ParseTimerFrequencyInput(%q) = %v, want nil", tc.raw, *got)
			}
			continue
		}
		if got == nil || *got != *tc.want {
			t.Fatalf("ParseTimerFrequencyInput(%q) = %v, want %v", tc.raw, got, *tc.want)
		}
	}
}

func TestValidateTimerIntervalTiers(t *testing.T) {
	for _, minutes := range []float64{10, 20, 30, 40, 50, 60} {
		if result := ValidateTimerInterval(minutes, "free"); !result.Valid {
			t.Fatalf("free %v invalid: %+v", minutes, result)
		}
	}
	for _, minutes := range []float64{0, 5, 15, 25, 45, 55, 61, 70, 10.5, math.NaN()} {
		if result := ValidateTimerInterval(minutes, "free"); result.Valid {
			t.Fatalf("free %v unexpectedly valid", minutes)
		}
	}
	for _, minutes := range []float64{5, 175, 180} {
		if result := ValidateTimerInterval(minutes, "premium"); !result.Valid {
			t.Fatalf("premium %v invalid: %+v", minutes, result)
		}
	}
	for _, minutes := range []float64{1, 7, 185} {
		if result := ValidateTimerInterval(minutes, "premium"); result.Valid {
			t.Fatalf("premium %v unexpectedly valid", minutes)
		}
	}
	for _, minutes := range []float64{1, 7, 180} {
		if result := ValidateTimerInterval(minutes, "pro"); !result.Valid {
			t.Fatalf("pro %v invalid: %+v", minutes, result)
		}
	}
	for _, minutes := range []float64{0, 181, 7.5} {
		if result := ValidateTimerInterval(minutes, "pro"); result.Valid {
			t.Fatalf("pro %v unexpectedly valid", minutes)
		}
	}
	if result := ValidateTimerInterval(30, "unknown"); !result.Valid {
		t.Fatalf("unknown tier should fall back to free: %+v", result)
	}
	if result := ValidateTimerInterval(10, "free"); result.Error != "" {
		t.Fatalf("valid result carried error %q", result.Error)
	}
	if result := ValidateTimerInterval(5, "free"); result.Error != "Free timers must use 10, 20, 30, 40, 50, or 60 minutes" {
		t.Fatalf("free error = %q", result.Error)
	}
}

func TestTimerFrequencyAndHeartbeatMigration(t *testing.T) {
	if got := GetTimerIntervalMinutes(TimerFrequencyValue{Frequency: 7}); got != 35 {
		t.Fatalf("legacy interval = %v, want 35", got)
	}
	if got := GetTimerIntervalMinutes(TimerFrequencyValue{Frequency: 7, FrequencyUnit: TimerFrequencyUnit}); got != 7 {
		t.Fatalf("minute interval = %v, want 7", got)
	}
	if got := GetTimerHeartbeatMinutes(TimerFrequencyValue{Frequency: 12}, 2, ""); got != 10 {
		t.Fatalf("legacy heartbeat = %v, want 10", got)
	}
	if got := GetTimerHeartbeatMinutes(TimerFrequencyValue{Frequency: 12}, 2, TimerFrequencyUnit); got != 2 {
		t.Fatalf("minute heartbeat = %v, want 2", got)
	}
	if got := GetTimerHeartbeatMinutes(TimerFrequencyValue{Frequency: 60, FrequencyUnit: TimerFrequencyUnit}, 2, ""); got != 2 {
		t.Fatalf("timer-unit heartbeat = %v, want 2", got)
	}
	if got := GetTimerHeartbeatMinutes(TimerFrequencyValue{Frequency: 60, FrequencyUnit: TimerFrequencyUnit}, math.NaN(), ""); got != 0 {
		t.Fatalf("NaN heartbeat = %v, want 0", got)
	}
	if got := GetTimerHeartbeatMinutes(TimerFrequencyValue{Frequency: 60}, -3, ""); got != 0 {
		t.Fatalf("negative heartbeat = %v, want 0", got)
	}
}

func TestConvertLegacyTimerFrequency(t *testing.T) {
	if got, ok := ConvertLegacyTimerFrequency(1); !ok || got != 5 {
		t.Fatalf("1 = %v, %v", got, ok)
	}
	if got, ok := ConvertLegacyTimerFrequency(288); !ok || got != 1440 {
		t.Fatalf("288 = %v, %v", got, ok)
	}
	for _, value := range []any{0, 289, 1.5, "12", true, nil} {
		if got, ok := ConvertLegacyTimerFrequency(value); ok {
			t.Fatalf("%v unexpectedly converted to %v", value, got)
		}
	}
}

func TestValidateTimerEditInterval(t *testing.T) {
	legacy := TimerFrequencyValue{Frequency: 1}
	if result := ValidateTimerEditInterval(legacy, nil, "free"); result.Valid {
		t.Fatalf("legacy 5-minute timer should require edit: %+v", result)
	} else if result.Minutes != 5 {
		t.Fatalf("legacy minutes = %v, want 5", result.Minutes)
	}
	if result := ValidateTimerEditInterval(legacy, floatPointer(10), "free"); !result.Valid || result.Minutes != 10 {
		t.Fatalf("edited legacy timer = %+v", result)
	}
	validLegacy := TimerFrequencyValue{Frequency: 2}
	if result := ValidateTimerEditInterval(validLegacy, nil, "free"); !result.Valid || result.Minutes != 10 {
		t.Fatalf("valid legacy timer = %+v", result)
	}
	downgraded := TimerFrequencyValue{Frequency: 7, FrequencyUnit: TimerFrequencyUnit}
	if result := ValidateTimerEditInterval(downgraded, nil, "free"); result.Valid {
		t.Fatalf("downgraded timer unexpectedly valid: %+v", result)
	}
	if result := ValidateTimerEditInterval(downgraded, floatPointer(30), "free"); !result.Valid || result.Minutes != 30 {
		t.Fatalf("downgraded edit = %+v", result)
	}
}

func TestJSNumericHelpers(t *testing.T) {
	if got := TrimJSWhitespace("\uFEFF  ñandú😀 \u00A0"); got != "ñandú😀" {
		t.Fatalf("TrimJSWhitespace = %q", got)
	}
	if got := TrimJSWhitespace("\u0085ñandú\u0085"); got != "\u0085ñandú\u0085" {
		t.Fatalf("TrimJSWhitespace NEL = %q", got)
	}
	numberCases := []struct {
		raw  string
		want float64
		nan  bool
		inf  int
	}{
		{"", 0, false, 0},
		{"   ", 0, false, 0},
		{"0x10", 16, false, 0},
		{"1e999", 0, false, 1},
		{"-Infinity", 0, false, -1},
		{"12abc", 0, true, 0},
		{"1_000", 0, true, 0},
		{"1.5", 1.5, false, 0},
	}
	for _, tc := range numberCases {
		got := ParseJSNumberString(tc.raw)
		switch {
		case tc.nan:
			if !math.IsNaN(got) {
				t.Fatalf("ParseJSNumberString(%q) = %v, want NaN", tc.raw, got)
			}
		case tc.inf > 0:
			if !math.IsInf(got, 1) {
				t.Fatalf("ParseJSNumberString(%q) = %v, want +Inf", tc.raw, got)
			}
		case tc.inf < 0:
			if !math.IsInf(got, -1) {
				t.Fatalf("ParseJSNumberString(%q) = %v, want -Inf", tc.raw, got)
			}
		default:
			if got != tc.want {
				t.Fatalf("ParseJSNumberString(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		}
	}
	if got := ParseIntPrefix(" \uFEFF12abc"); got != 12 {
		t.Fatalf("ParseIntPrefix = %v", got)
	}
	if got := ParseIntPrefix("-3"); got != -3 {
		t.Fatalf("ParseIntPrefix(-3) = %v", got)
	}
	if got := ParseIntPrefix("1.5"); got != 1 {
		t.Fatalf("ParseIntPrefix(1.5) = %v", got)
	}
	if got := ParseIntPrefix("0x10"); got != 0 {
		t.Fatalf("ParseIntPrefix(0x10) = %v", got)
	}
	if got := ParseIntPrefix("abc"); !math.IsNaN(got) {
		t.Fatalf("ParseIntPrefix(abc) = %v, want NaN", got)
	}
	formatCases := []struct {
		value float64
		want  string
	}{
		{120, "120"},
		{1e-6, "0.000001"},
		{1e-7, "1e-7"},
		{1e20, "100000000000000000000"},
		{1e21, "1e+21"},
	}
	for _, tc := range formatCases {
		if got := FormatJSNumber(tc.value); got != tc.want {
			t.Fatalf("FormatJSNumber(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	if got := StringifyValue(nil, false); got != "undefined" {
		t.Fatalf("missing stringify = %q", got)
	}
	if got := StringifyValue(nil, true); got != "null" {
		t.Fatalf("null stringify = %q", got)
	}
	if got := StringifyValue([]any{1.0, nil, "ñ"}, true); got != "1,,ñ" {
		t.Fatalf("array stringify = %q", got)
	}
	if got := StringifyValue("ñ😀", true); got != "ñ😀" {
		t.Fatalf("multibyte stringify = %q", got)
	}
	if !Truthy("false") || Truthy("") || Truthy(0.0) || Truthy(nil) {
		t.Fatal("Truthy mismatch")
	}
	if ToJSNumber("5") != 5 || ToJSNumber(true) != 1 || ToJSNumber(nil) != 0 {
		t.Fatal("ToJSNumber mismatch")
	}
}
