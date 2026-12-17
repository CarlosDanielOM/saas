package ast

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"regexp"
	"strings"
	"time"

	"dimacron/internal/collections"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// ActivityInput is one owner activity-log row input.
type ActivityInput struct {
	Kind       string
	Name       string
	ChannelID  string
	Outcome    string
	Reason     string
	Actor      Actor
	Text       string
	Ref        string
	DurationMs int64
	Data       map[string]any
	At         time.Time
	DedupeKey  string
	Service    string
}

// ActivityRecorder records owner debug activity rows. Recording is best
// effort and must never change delivery outcomes.
type ActivityRecorder interface {
	Record(ctx context.Context, input ActivityInput) error
}

// MongoActivityRecorder writes activity_logs rows through platform.Mongo.
type MongoActivityRecorder struct {
	Env *platform.Env
}

// NewMongoActivityRecorder creates the default activity recorder.
func NewMongoActivityRecorder(env *platform.Env) *MongoActivityRecorder {
	return &MongoActivityRecorder{Env: env}
}

const (
	activityRetentionDays = 30
	activityTextMax       = 300
	activityMaxDataKeys   = 12
)

var activityKinds = map[string]bool{
	"command": true, "bot_message": true, "twitch_event": true, "alert": true,
	"voice": true, "system": true, "account": true,
}

var activityOutcomes = map[string]bool{
	"ok": true, "skipped": true, "blocked": true, "failed": true,
}

// scrubSensitive mirrors the critical patterns from scrub_text.ts using RE2
// compatible expressions (no lookbehind).
func scrubSensitive(text string) string {
	if text == "" {
		return text
	}
	out := text
	for _, rule := range sensitiveScrubRules {
		out = rule.pattern.ReplaceAllString(out, rule.replacement)
	}
	out = sensitiveBareTwitchTokenPattern.ReplaceAllStringFunc(out, func(value string) string {
		hasDigit := false
		hasLetter := false
		for i := 0; i < len(value); i++ {
			if value[i] >= '0' && value[i] <= '9' {
				hasDigit = true
			} else if value[i] >= 'a' && value[i] <= 'z' {
				hasLetter = true
			}
		}
		if hasDigit && hasLetter {
			return "[redacted token]"
		}
		return value
	})
	return out
}

var sensitiveBareTwitchTokenPattern = regexp.MustCompile(`\b[a-z0-9]{30}\b`)

type scrubRule struct {
	pattern     *regexp.Regexp
	replacement string
}

var sensitiveScrubRules = []scrubRule{
	// RE2 caps repetition counts at 1000, so the baseline's {1,2000} bounded
	// character class is expressed as two greedy {1,1000} chunks.
	{regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|cookie|set-cookie)(["']?\s*[:=]\s*)("[^"\r\n]{1,1000}(?:[^"\r\n]{1,1000})?"|'[^'\r\n]{1,1000}(?:[^'\r\n]{1,1000})?'|[^\r\n"'}]{1,1000}(?:[^\r\n"'}]{1,1000})?)`), "$1$2[redacted]"},
	{regexp.MustCompile(`(?i)\b(bearer|oauth)\s+[A-Za-z0-9._~+/=-]{20,}`), "$1 [redacted]"},
	{regexp.MustCompile(`(?i)\boauth:[A-Za-z0-9]{8,}`), "oauth:[redacted]"},
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{0,20}://)[^\s/:@]{1,200}:[^\s/@]{1,200}@`), "$1[redacted]@"},
	{regexp.MustCompile(`(?i)(discord(?:app)?\.com/api/webhooks/\d{1,30}/)[A-Za-z0-9._-]{1,200}`), "$1[redacted]"},
	{regexp.MustCompile(`(?i)(hooks\.slack\.com/services/)[A-Za-z0-9/_-]{1,200}`), "$1[redacted]"},
	{regexp.MustCompile(`(?i)\b(password|passwd|pwd|client[_-]?secret|secret)(["']?\s*[:=]\s*)("[^"\r\n]{1,500}"|'[^'\r\n]{1,500}'|[^\s&"',;)}\]]{1,500})`), "$1$2[redacted]"},
	{regexp.MustCompile(`(?i)\b(access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|api[_-]?key|private[_-]?key|token|signature)(["']?\s*[:=]\s*["']?)[A-Za-z0-9._~+/=-]{8,}`), "$1$2[redacted]"},
	{regexp.MustCompile(`(?i)([?&](?:key|auth|sig|code)=)[%A-Za-z0-9._~+/=-]{8,}`), "$1[redacted]"},
	{regexp.MustCompile(`(^|[^A-Za-z0-9_-])(eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,})`), "$1[redacted token]"},
	{regexp.MustCompile(`(^|[^A-Za-z0-9])((?:sk|pk|rk)[-_][A-Za-z0-9_-]{16,})`), "$1[redacted key]"},
	{regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_]{20,}`), "[redacted key]"},
	{regexp.MustCompile(`\bdima_(?:at|rt)_[A-Za-z0-9_-]{20,}`), "[redacted token]"},
	{regexp.MustCompile(`(^|[^A-Za-z0-9])(xox[abprs]-[A-Za-z0-9-]{10,})`), "$1[redacted key]"},
	{regexp.MustCompile(`[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63}){1,8}`), "[email]"},
}

func safeActivityText(value string, max int) string {
	double := doc.LimitRunes(value, max*2)
	return doc.LimitRunes(scrubSensitive(double), max)
}

func normalizeActivityKey(key string) string {
	if !strings.ContainsAny(key, ".$") {
		return key
	}
	var builder strings.Builder
	builder.Grow(len(key))
	for i := 0; i < len(key); i++ {
		switch key[i] {
		case '.', '$':
			builder.WriteByte('_')
		default:
			builder.WriteByte(key[i])
		}
	}
	return builder.String()
}

func cleanActivityData(input map[string]any) map[string]any {
	out := make(map[string]any)
	if len(input) == 0 {
		return out
	}
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sortStrings(keys)
	kept := 0
	for _, key := range keys {
		if kept >= activityMaxDataKeys {
			break
		}
		value := input[key]
		name := normalizeActivityKey(doc.LimitRunes(key, 40))
		if name == "" || value == nil && !hasKey(input, key) {
			continue
		}
		if value == nil {
			out[name] = nil
			kept++
			continue
		}
		switch v := value.(type) {
		case bool:
			out[name] = v
			kept++
		case int:
			out[name] = v
			kept++
		case int32:
			out[name] = v
			kept++
		case int64:
			out[name] = v
			kept++
		case float64:
			if math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			out[name] = v
			kept++
		case string:
			out[name] = safeActivityText(v, 200)
			kept++
		default:
			continue
		}
	}
	return out
}

func hasKey(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// BuildActivityRow builds the activity_logs document shape or nil when the
// input is unusable.
func BuildActivityRow(input ActivityInput, now time.Time) map[string]any {
	if !activityKinds[input.Kind] {
		return nil
	}
	name := strings.TrimSpace(doc.LimitRunes(input.Name, 100))
	if name == "" {
		return nil
	}
	outcome := input.Outcome
	if !activityOutcomes[outcome] {
		outcome = "ok"
	}
	at := input.At
	if at.IsZero() || at.After(now.Add(60*time.Second)) || at.Before(now.Add(-activityRetentionDays*24*time.Hour)) {
		at = now
	}
	channelID := doc.LimitRunes(input.ChannelID, 32)
	dedupeKey := doc.LimitRunes(input.DedupeKey, 300)
	var rowID string
	if dedupeKey != "" {
		sum := sha256.Sum256([]byte(jsStringify([]string{channelID, input.Kind, dedupeKey})))
		rowID = hex.EncodeToString(sum[:])[:40]
	} else {
		rowID = newUUID()
	}
	reason := ""
	if outcome != "ok" {
		reason = doc.LimitRunes(input.Reason, 64)
	}
	duration := input.DurationMs
	if duration < 0 {
		duration = 0
	}
	service := input.Service
	if service == "" {
		service = "cron"
	}
	data := cleanActivityData(input.Data)
	if data == nil {
		data = map[string]any{}
	}
	return map[string]any{
		"_id":        rowID,
		"at":         at,
		"channelID":  channelID,
		"kind":       input.Kind,
		"name":       name,
		"outcome":    outcome,
		"reason":     reason,
		"actorID":    doc.LimitRunes(input.Actor.ID, 32),
		"actorLogin": strings.ToLower(doc.LimitRunes(input.Actor.Login, 64)),
		"actorName":  doc.LimitRunes(input.Actor.Name, 64),
		"text":       safeActivityText(input.Text, activityTextMax),
		"ref":        doc.LimitRunes(input.Ref, 300),
		"durationMs": duration,
		"data":       data,
		"service":    service,
		"expiresAt":  at.Add(activityRetentionDays * 24 * time.Hour),
	}
}

func (r *MongoActivityRecorder) Record(ctx context.Context, input ActivityInput) error {
	if r == nil || r.Env == nil || r.Env.Mongo == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := time.Now()
	if r.Env.Clock != nil {
		now = r.Env.Clock.Now()
	}
	row := BuildActivityRow(input, now)
	if row == nil {
		return nil
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 1500*time.Millisecond)
	defer cancel()
	database, err := r.Env.Mongo.Database(writeCtx, "ASTActivity")
	if err != nil {
		return err
	}
	_, err = database.Collection(collections.ActivityLogs).InsertOne(writeCtx, row)
	return err
}
