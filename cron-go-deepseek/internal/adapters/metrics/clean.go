package metrics

var latencyBounds = [...]float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, 30000, 60000, 300000, 1e12}

// cleanString mirrors telemetry.ts clean() but truncates by runes, not UTF-16
// code units, so multibyte text is never split or double-counted.
func cleanString(value string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) > maxRunes {
		runes = runes[:maxRunes]
	}
	for i, r := range runes {
		if allowedTelemetryRune(r) {
			continue
		}
		runes[i] = '_'
	}
	return string(runes)
}

func allowedTelemetryRune(r rune) bool {
	if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
		return true
	}
	switch r {
	case '_', '.', ':', '/', ' ', '-':
		return true
	default:
		return false
	}
}

func allowedChannel(value string) string {
	if len(value) < 1 || len(value) > 80 {
		return ""
	}
	for i := 0; i < len(value); i++ {
		b := value[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-' {
			continue
		}
		return ""
	}
	return value
}

// floorBucket aligns a millisecond timestamp to a 10-second bucket using
// mathematical floor semantics for negative pre-epoch clocks too.
func floorBucket(at int64) int64 {
	const width int64 = 10000
	q := at / width
	if at%width < 0 {
		q--
	}
	return q * width
}

func joinMetric(prefix, name string) string {
	return prefix + "." + name
}
