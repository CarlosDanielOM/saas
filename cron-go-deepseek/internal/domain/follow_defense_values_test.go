package domain

import (
	"encoding/json"
	"math"
	"testing"

	"dimacron/internal/wire"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestFollowDefenseStringOrEmptyMatchesJSCoercion(t *testing.T) {
	sampleID, err := bson.ObjectIDFromHex("000000000000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		value any
		want  string
	}{
		{"Canal Ñandú 😀", "Canal Ñandú 😀"},
		{"", ""},
		{nil, ""},
		{false, ""},
		{true, "true"},
		{0, ""},
		{int64(42), "42"},
		{float64(0), ""},
		{float64(20.5), "20.5"},
		{math.NaN(), ""},
		{math.Inf(1), "Infinity"},
		{math.Inf(-1), "-Infinity"},
		{float64(1e21), "1e+21"},
		{float64(1e-7), "1e-7"},
		{json.Number("0"), ""},
		{json.Number("12.5"), "12.5"},
		{sampleID, `ObjectID("000000000000000000000001")`},
	}
	for _, tc := range cases {
		if got := followDefenseStringOrEmpty(tc.value); got != tc.want {
			t.Fatalf("followDefenseStringOrEmpty(%#v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestFollowDefenseNumberAndViewerCount(t *testing.T) {
	cases := []struct {
		value any
		want  int64
	}{
		{20, 20},
		{int64(20), 20},
		{float64(20.9), 20},
		{"20", 20},
		{" 20 ", 20},
		{"0x10", 16},
		{"0b101", 5},
		{"0o17", 15},
		{true, 1},
		{false, 0},
		{"", 0},
		{nil, 0},
		{"not-a-number", 0},
		{math.NaN(), 0},
		{math.Inf(1), 0},
		{json.Number("0"), 0},
		{json.Number("7"), 7},
	}
	for _, tc := range cases {
		if got := followDefenseViewerCount(tc.value); got != tc.want {
			t.Fatalf("followDefenseViewerCount(%#v) = %d, want %d", tc.value, got, tc.want)
		}
	}
	if got := followDefenseNumber("  "); got != 0 {
		t.Fatalf("blank number = %v", got)
	}
	if got := followDefenseNumber(map[string]any{}); !math.IsNaN(got) {
		t.Fatalf("object number = %v, want NaN", got)
	}
}

func TestFollowDefenseFormatNumberThresholds(t *testing.T) {
	cases := []struct {
		value float64
		want  string
	}{
		{0, "0"},
		{1e-6, "0.000001"},
		{1e-7, "1e-7"},
		{1e20, "100000000000000000000"},
		{1e21, "1e+21"},
		{-1.5, "-1.5"},
		{math.Inf(1), "Infinity"},
		{math.Inf(-1), "-Infinity"},
		{math.NaN(), "NaN"},
	}
	for _, tc := range cases {
		if got := wire.FormatNumber(tc.value); got != tc.want {
			t.Fatalf("wire.FormatNumber(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
}
