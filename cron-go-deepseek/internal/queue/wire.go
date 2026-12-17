package queue

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

func defaultNow() time.Time {
	return time.Now().UTC().Truncate(time.Millisecond)
}

func newUUID() string {
	return wire.UUIDv4()
}

func normalizeValue(value string) string {
	return wire.TrimSpace(value)
}

func formatISO(t time.Time) string {
	return wire.FormatISO(t)
}

func marshalJSON(v any) ([]byte, error) {
	return wire.MarshalJSON(v)
}

type wireJob struct {
	ID          string `json:"id"`
	Job         string `json:"job"`
	RequestedAt string `json:"requestedAt"`
	RequestedBy string `json:"requestedBy,omitempty"`
	UserID      string `json:"userID,omitempty"`
	AccountID   string `json:"accountID,omitempty"`
	ChannelID   string `json:"channelID,omitempty"`
	Data        any    `json:"data,omitempty"`
	DedupeKey   string `json:"dedupeKey,omitempty"`
}

var _ json.Marshaler = Job{}

func (j Job) MarshalJSON() ([]byte, error) {
	var data any
	if j.Data != nil {
		data = j.Data
	}
	return marshalJSON(wireJob{
		ID:          j.ID,
		Job:         j.Job,
		RequestedAt: j.RequestedAt,
		RequestedBy: j.RequestedBy,
		UserID:      j.UserID,
		AccountID:   j.AccountID,
		ChannelID:   j.ChannelID,
		Data:        data,
		DedupeKey:   j.DedupeKey,
	})
}

func (j *Job) UnmarshalJSON(data []byte) error {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw == nil {
		*j = Job{}
		return nil
	}
	out := Job{
		ID:          rawString(raw, "id"),
		Job:         rawString(raw, "job"),
		RequestedAt: rawString(raw, "requestedAt"),
		RequestedBy: rawString(raw, "requestedBy"),
		UserID:      rawString(raw, "userID"),
		AccountID:   rawString(raw, "accountID"),
		ChannelID:   rawString(raw, "channelID"),
		DedupeKey:   rawString(raw, "dedupeKey"),
	}
	if value, ok := raw["data"]; ok {
		// TypeScript keeps any non-null object, including arrays, because
		// typeof [] === 'object'. Typed Go consumers require a JSON object, so
		// array data is intentionally dropped here; no cron producer emits it.
		if m, ok := value.(map[string]any); ok && m != nil {
			out.Data = m
		}
	}
	*j = out
	return nil
}

func rawString(raw map[string]any, key string) string {
	value, ok := raw[key]
	if !ok {
		return ""
	}
	s, ok := value.(string)
	if !ok {
		return ""
	}
	return s
}

func parseJob(payload string, now func() time.Time, uuid func() string) (Job, bool) {
	var parsed Job
	if err := json.Unmarshal([]byte(payload), &parsed); err != nil {
		return Job{}, false
	}
	jobName := normalizeValue(parsed.Job)
	if jobName == "" {
		return Job{}, false
	}
	id := normalizeValue(parsed.ID)
	if id == "" {
		id = uuid()
	}
	requestedAt := normalizeValue(parsed.RequestedAt)
	if requestedAt == "" {
		requestedAt = formatISO(now())
	}
	return Job{
		ID:          id,
		Job:         jobName,
		RequestedAt: requestedAt,
		RequestedBy: normalizeValue(parsed.RequestedBy),
		UserID:      normalizeValue(parsed.UserID),
		AccountID:   normalizeValue(parsed.AccountID),
		ChannelID:   normalizeValue(parsed.ChannelID),
		Data:        parsed.Data,
		DedupeKey:   normalizeValue(parsed.DedupeKey),
	}, true
}

func cronJobDedupeKey(token string) string {
	return CronJobsDedupePrefix + ":" + normalizeValue(token)
}

func buildDefaultDedupeToken(job, channelID, userID, accountID string) string {
	values := []string{
		normalizeValue(job),
		normalizeValue(channelID),
		normalizeValue(userID),
		normalizeValue(accountID),
	}
	parts := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, ":")
}

func dataString(data map[string]any, key string) (string, bool) {
	if data == nil {
		return "", false
	}
	value, ok := data[key]
	if !ok || value == nil {
		return "", false
	}
	s, ok := value.(string)
	return s, ok
}

func durableAutomaticAcceptanceKey(job Job) string {
	session := ""
	if s, ok := dataString(job.Data, "sessionID"); ok {
		session = normalizeValue(s)
	}
	channel := normalizeValue(job.ChannelID)
	source, _ := dataString(job.Data, "source")
	if source != "stream_offline" || session == "" || channel == "" {
		return ""
	}
	return "cron:jobs:accepted:" + job.Job + ":" + channel + ":" + session
}

func enqueueAcceptanceKey(normalizedJob string, job Job) string {
	source, _ := dataString(job.Data, "source")
	if source != "stream_offline" {
		return ""
	}
	session, ok := dataString(job.Data, "sessionID")
	if !ok {
		return ""
	}
	session = normalizeValue(session)
	if session == "" {
		return ""
	}
	return "cron:jobs:accepted:" + normalizedJob + ":" + job.ChannelID + ":" + session
}

func activeKey(job Job, queueKey string) string {
	identity := job.DedupeKey
	if identity == "" {
		identity = "job:" + job.ID
	}
	return queueKey + "\x00" + identity
}

func dueAt(job Job, now time.Time) time.Time {
	unix := jsNumberValue(doc.Get(job.Data, "notBeforeUnix"))
	if math.IsNaN(unix) || math.IsInf(unix, 0) || unix <= 0 {
		return now
	}
	millis := math.Trunc(unix * 1000)
	// JavaScript Date is valid within ±8.64e15 ms; values outside cannot
	// become a usable future deadline, so treat them like an absent one.
	const maxJSDateMillis = 8.64e15
	if math.IsNaN(millis) || math.IsInf(millis, 0) || millis > maxJSDateMillis || millis < -maxJSDateMillis {
		return now
	}
	target := time.UnixMilli(int64(millis)).UTC()
	if target.After(now) {
		return target
	}
	return now
}

func jsNumberValue(value any) float64 {
	switch typed := value.(type) {
	case nil:
		return 0
	case string:
		return jsNumber(typed)
	case bool:
		if typed {
			return 1
		}
		return 0
	default:
		return doc.Float(value)
	}
}

func parseRequestedAtMillis(value string) (int64, bool) {
	text := jsTrimSpace(value)
	if text == "" {
		return 0, false
	}
	// ISO/RFC3339 forms produced by Date#toISOString plus the common
	// unzoned/space-separated ISO forms (the deployment pins TZ=UTC, matching
	// JavaScript's local-time parsing there). JS Date.parse also accepts
	// natural-language forms that are intentionally not approximated here.
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05Z0700",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, text); err == nil {
			return t.UTC().UnixMilli(), true
		}
	}
	return 0, false
}

func envNumberOrDefault(name string, fallback float64) float64 {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	return jsNumber(raw)
}

func defaultDedupeSeconds() (int, error) {
	configured := envNumberOrDefault("CRON_JOBS_DEDUPE_SECONDS", 900)
	if math.IsNaN(configured) || math.IsInf(configured, 0) {
		return 0, errors.New("queue: invalid CRON_JOBS_DEDUPE_SECONDS")
	}
	if configured < 60 {
		configured = 60
	}
	return int(configured), nil
}

func legacyDedupeSeconds(job Job) int {
	var configured float64
	switch {
	case job.Job == "stream-memory-summary":
		configured = envNumberOrDefault("STREAM_MEMORY_SUMMARY_DEDUPE_SECONDS", 12*3600)
	case job.Job == "memory-maintenance-weekly":
		configured = envNumberOrDefault("STREAM_MEMORY_WEEKLY_DEDUPE_SECONDS", 7*86400)
	case job.Job == "memory-maintenance-monthly":
		configured = envNumberOrDefault("STREAM_MEMORY_MONTHLY_DEDUPE_SECONDS", 31*86400)
	case job.Job == "clip-recommendation-analysis":
		source, _ := dataString(job.Data, "source")
		if source == "recovery" {
			configured = 3600
		} else {
			configured = envNumberOrDefault("CLIP_RECOMMENDATIONS_DEDUPE_SECONDS", 6*3600)
		}
	default:
		configured = envNumberOrDefault("CLIP_RECOMMENDATIONS_DEDUPE_SECONDS", 6*3600)
	}
	if math.IsNaN(configured) || math.IsInf(configured, 0) {
		return 60
	}
	if configured < 60 {
		configured = 60
	}
	return int(configured)
}
