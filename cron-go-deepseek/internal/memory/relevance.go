package memory

import (
	"math"
	"regexp"
	"strings"
	"time"
)

// Passive recall relevance thresholds from memory_relevance.ts.
const (
	PassiveStrongScore    = 0.72
	PassiveCandidateScore = 0.45
)

// IsPassiveMemoryRelevant keeps a memory when its cosine score is at least
// 0.72, or at least 0.45 when it also matched by keyword.
func IsPassiveMemoryRelevant(score float64, keywordMatch bool) bool {
	if score >= PassiveStrongScore {
		return true
	}
	return score >= PassiveCandidateScore && keywordMatch
}

// MemoryUnixSeconds mirrors memory_time.ts: use the date when present, else
// the ObjectID's embedded timestamp.
func MemoryUnixSeconds(date *time.Time, objectIDTime *time.Time, fallback time.Time) int64 {
	if date != nil && !date.IsZero() {
		return date.Unix()
	}
	if objectIDTime != nil && !objectIDTime.IsZero() {
		return objectIDTime.Unix()
	}
	if !fallback.IsZero() {
		return fallback.Unix()
	}
	return 0
}

func normalizeLower(value string) string {
	return strings.ToLower(value)
}

func clampConfidenceMax(value float64) float64 {
	return clampFloat(value, 0, 0.99)
}

func timeNowUnixSeconds() int64 {
	return time.Now().Unix()
}

func splitWhitespaceFields(value string) []string {
	return strings.FieldsFunc(value, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' || r == '\v' || r == '\uFEFF'
	})
}

func joinWithSpace(fields []string) string {
	return strings.Join(fields, " ")
}

func containsHTTPPrefix(value string) bool {
	lower := strings.ToLower(value)
	return strings.Contains(lower, "http://") || strings.Contains(lower, "https://")
}

func startsAtOrHashWord(value string) bool {
	if len(value) < 2 || (value[0] != '@' && value[0] != '#') {
		return false
	}
	for _, r := range value[1:] {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			return true
		}
		return false
	}
	return false
}

var (
	preferencePattern    = regexp.MustCompile(`(?i)(my favorite|i love|i like|i prefer|me encanta|me gusta|prefiero|mi favorito|odio|i hate)`)
	favoritePattern      = regexp.MustCompile(`(?i)(my favorite|mi favorito)`)
	boundaryPattern      = regexp.MustCompile(`(?i)(don'?t|do not|stop|never|no quiero|no me gusta|no hables|no menciones|prohibido)`)
	channelLorePattern   = regexp.MustCompile(`(?i)(in this channel|en este canal|aqui siempre|here we always|as we always|como siempre)`)
	runningJokePattern   = regexp.MustCompile(`(?i)(jaj+a+|lol+|lmao+|xd+|inside joke|meme del canal|joke of the day)`)
	knownUserFactPattern = regexp.MustCompile(`(?i)^(i am|i'm|soy|me llamo|my name is)\s+`)
)

func matchAnyPattern(pattern *regexp.Regexp, value string) bool {
	return pattern.MatchString(value)
}

func isNaNOrInf(value float64) bool {
	return math.IsNaN(value) || math.IsInf(value, 0)
}
