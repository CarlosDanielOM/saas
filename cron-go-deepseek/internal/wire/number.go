package wire

import (
	"math"
	"strconv"
	"strings"
)

// FormatNumber mirrors ECMAScript Number::toString for a float64. Finite
// values in [1e-6, 1e21) use decimal notation; outside that range they use
// the shortest exponent form with no leading exponent zero and an explicit
// positive sign (`1e+21`, `1e-7`). Non-finite values use JavaScript's
// `NaN`/`Infinity` names.
func FormatNumber(value float64) string {
	if math.IsNaN(value) {
		return "NaN"
	}
	if math.IsInf(value, 1) {
		return "Infinity"
	}
	if math.IsInf(value, -1) {
		return "-Infinity"
	}
	if value == 0 {
		return "0"
	}
	absolute := math.Abs(value)
	if absolute >= 1e-6 && absolute < 1e21 {
		return strconv.FormatFloat(value, 'f', -1, 64)
	}
	encoded := strconv.FormatFloat(value, 'e', -1, 64)
	index := strings.IndexByte(encoded, 'e')
	if index < 0 {
		return encoded
	}
	mantissa, exponent := encoded[:index], encoded[index+1:]
	sign := ""
	if strings.HasPrefix(exponent, "+") || strings.HasPrefix(exponent, "-") {
		sign, exponent = exponent[:1], exponent[1:]
	}
	exponent = strings.TrimLeft(exponent, "0")
	if exponent == "" {
		exponent = "0"
	}
	return mantissa + "e" + sign + exponent
}
