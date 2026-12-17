package wire

import (
	"math"
	"testing"
)

func TestFormatNumberMatchesJavaScriptBoundaries(t *testing.T) {
	cases := []struct {
		name  string
		value float64
		want  string
	}{
		{name: "zero", value: 0, want: "0"},
		{name: "negative zero", value: math.Copysign(0, -1), want: "0"},
		{name: "integer", value: 123456789, want: "123456789"},
		{name: "decimal", value: -1.5, want: "-1.5"},
		{name: "smallest decimal boundary", value: 1e-6, want: "0.000001"},
		{name: "decimal just above boundary", value: 1.23e-6, want: "0.00000123"},
		{name: "exponent boundary", value: 1e-7, want: "1e-7"},
		{name: "negative exponent boundary", value: -1.5e-7, want: "-1.5e-7"},
		{name: "largest decimal boundary", value: 9.99e-7, want: "9.99e-7"},
		{name: "large decimal", value: 1e20, want: "100000000000000000000"},
		{name: "large decimal fractional digits", value: 1.23e20, want: "123000000000000000000"},
		{name: "positive exponent boundary", value: 1e21, want: "1e+21"},
		{name: "positive exponent sign", value: 1.23e21, want: "1.23e+21"},
		{name: "negative huge", value: -1e21, want: "-1e+21"},
		{name: "max float", value: math.MaxFloat64, want: "1.7976931348623157e+308"},
		{name: "smallest subnormal", value: 5e-324, want: "5e-324"},
		{name: "NaN", value: math.NaN(), want: "NaN"},
		{name: "positive infinity", value: math.Inf(1), want: "Infinity"},
		{name: "negative infinity", value: math.Inf(-1), want: "-Infinity"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatNumber(tc.value); got != tc.want {
				t.Fatalf("FormatNumber(%v) = %q, want %q", tc.value, got, tc.want)
			}
		})
	}
}
