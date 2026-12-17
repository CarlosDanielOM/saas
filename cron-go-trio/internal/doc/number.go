package doc

import (
	"math"
	"strconv"
	"strings"
)

// FormatNumber is JavaScript Number.prototype.toString() (radix 10): the
// shortest round-trip digits, no exponent between 1e-7 and 1e21, "NaN",
// "Infinity", "-Infinity", and -0 as "0".
func FormatNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	sign := ""
	if f < 0 {
		sign = "-"
		f = -f
	}
	// Shortest round-trip digits as d.ddddde±x.
	formatted := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exponentText, _ := strings.Cut(formatted, "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	exponent, _ := strconv.Atoi(exponentText)
	k := len(digits)
	n := exponent + 1
	var b strings.Builder
	b.WriteString(sign)
	switch {
	case k <= n && n <= 21:
		b.WriteString(digits)
		b.WriteString(strings.Repeat("0", n-k))
	case 0 < n && n <= 21:
		b.WriteString(digits[:n])
		b.WriteByte('.')
		b.WriteString(digits[n:])
	case -6 < n && n <= 0:
		b.WriteString("0.")
		b.WriteString(strings.Repeat("0", -n))
		b.WriteString(digits)
	default:
		b.WriteByte(digits[0])
		if k > 1 {
			b.WriteByte('.')
			b.WriteString(digits[1:])
		}
		b.WriteByte('e')
		if n-1 >= 0 {
			b.WriteByte('+')
		} else {
			b.WriteByte('-')
		}
		b.WriteString(strconv.Itoa(abs(n - 1)))
	}
	return b.String()
}

// FormatInt formats an integer the way JavaScript prints the Number it
// becomes: exact up to 2^53, rounded to the nearest double beyond.
func FormatInt(i int64) string {
	const safe = 1 << 53
	if i <= safe && i >= -safe {
		return strconv.FormatInt(i, 10)
	}
	return FormatNumber(float64(i))
}

// FormatUint is FormatInt for unsigned integers.
func FormatUint(u uint64) string {
	if u <= 1<<53 {
		return strconv.FormatUint(u, 10)
	}
	return FormatNumber(float64(u))
}

func abs(i int) int {
	if i < 0 {
		return -i
	}
	return i
}
