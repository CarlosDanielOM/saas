package queue

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestParseAndSerializeRoundTripMultibyte(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	payload := `{"job":"  stream-memory-summary  ","channelID":"  channel-日本  ","requestedBy":"  監視  ","data":{"source":"stream_offline","sessionID":"🔴-café","nested":{"ключ":"значение"},"list":["é","🎬"]}}`
	job, ok := parseJob(payload, func() time.Time { return now }, func() string { return "uuid-fixed" })
	if !ok {
		t.Fatal("expected payload to parse")
	}
	if job.ID != "uuid-fixed" {
		t.Fatalf("ID = %q", job.ID)
	}
	if job.Job != "stream-memory-summary" {
		t.Fatalf("Job = %q", job.Job)
	}
	if job.RequestedAt != "2026-11-02T00:00:00.000Z" {
		t.Fatalf("RequestedAt = %q", job.RequestedAt)
	}
	if job.RequestedBy != "監視" || job.ChannelID != "channel-日本" {
		t.Fatalf("trimmed fields = %q %q", job.RequestedBy, job.ChannelID)
	}
	if job.Data["sessionID"] != "🔴-café" {
		t.Fatalf("sessionID = %#v", job.Data["sessionID"])
	}
	nested, ok := job.Data["nested"].(map[string]any)
	if !ok || nested["ключ"] != "значение" {
		t.Fatalf("nested = %#v", job.Data["nested"])
	}

	serialized, err := Serialize(job)
	if err != nil {
		t.Fatalf("Serialize error: %v", err)
	}
	want := `{"id":"uuid-fixed","job":"stream-memory-summary","requestedAt":"2026-11-02T00:00:00.000Z","requestedBy":"監視","channelID":"channel-日本","data":{"list":["é","🎬"],"nested":{"ключ":"значение"},"sessionID":"🔴-café","source":"stream_offline"}}`
	if serialized != want {
		t.Fatalf("serialized mismatch\n got: %s\nwant: %s", serialized, want)
	}
	if strings.Contains(serialized, `\u`) {
		t.Fatalf("UTF-8 was escaped: %s", serialized)
	}

	reparsed, ok := Parse(serialized)
	if !ok {
		t.Fatal("reparse failed")
	}
	if reparsed.ID != job.ID || reparsed.RequestedBy != job.RequestedBy || reparsed.ChannelID != job.ChannelID {
		t.Fatalf("reparsed fields mismatch: %#v", reparsed)
	}
	if reparsed.Data["sessionID"] != "🔴-café" {
		t.Fatalf("reparsed data = %#v", reparsed.Data)
	}
}

func TestParseRejectionsAndDefaults(t *testing.T) {
	for _, payload := range []string{"", "not json", "{}", `{"job":"   "}`, `{"job":123}`, `{"job":"ok"`, `[]`, `null`} {
		if _, ok := Parse(payload); ok {
			t.Fatalf("expected parse failure for %q", payload)
		}
	}

	now := time.Date(2026, 11, 2, 1, 2, 3, 456_789_000, time.UTC)
	job, ok := parseJob(`{"job":"ok","id":123,"requestedAt":456,"channelID":789,"data":null}`, func() time.Time { return now }, func() string { return "generated" })
	if !ok {
		t.Fatal("expected non-string optional fields to fall back")
	}
	if job.ID != "generated" || job.RequestedAt != "2026-11-02T01:02:03.456Z" {
		t.Fatalf("defaults = %q %q", job.ID, job.RequestedAt)
	}
	// Defaults use the injected clock and truncate sub-millisecond precision,
	// matching Date#toISOString's millisecond format.
	subMillis := time.Date(2026, 11, 2, 1, 2, 3, 456_789_123, time.UTC)
	if got := formatISO(subMillis); got != "2026-11-02T01:02:03.456Z" {
		t.Fatalf("formatISO sub-millisecond truncation = %q", got)
	}
	if got := formatISO(time.Date(2026, 11, 2, 1, 2, 3, 456_789, time.UTC)); got != "2026-11-02T01:02:03.000Z" {
		t.Fatalf("formatISO nanosecond truncation = %q", got)
	}
	if job.ChannelID != "" || job.Data != nil {
		t.Fatalf("unexpected fields: %#v", job)
	}

	empty, ok := parseJob(`{"job":"ok","data":{}}`, func() time.Time { return now }, func() string { return "generated" })
	if !ok {
		t.Fatal("expected empty data object to parse")
	}
	if empty.Data == nil || len(empty.Data) != 0 {
		t.Fatalf("empty data must stay a non-nil map: %#v", empty.Data)
	}
	serialized, err := Serialize(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(serialized, `"data":{}`) {
		t.Fatalf("empty data omitted: %s", serialized)
	}
}

func TestParseUsesJavaScriptWhitespaceTrim(t *testing.T) {
	job, ok := parseJob("{\"job\":\" \ufeff summary\u00a0 \",\"requestedBy\":\" \ufeff監視\u00a0 \"}", func() time.Time {
		return time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	}, func() string { return "id" })
	if !ok {
		t.Fatal("expected BOM/NBSP-padded job to parse")
	}
	if job.Job != "summary" || job.RequestedBy != "監視" {
		t.Fatalf("JS whitespace trim = %q %q", job.Job, job.RequestedBy)
	}
	// JavaScript trim keeps U+0085 NEL (unlike Go strings.TrimSpace).
	nel := "\u0085summary\u0085"
	job, ok = parseJob("{\"job\":\""+nel+"\"}", func() time.Time {
		return time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	}, func() string { return "id" })
	if !ok || job.Job != nel {
		t.Fatalf("NEL must not be trimmed: job=%q ok=%v", job.Job, ok)
	}
}

func TestSerializeKeepsLineSeparatorsLiteralLikeJSONStringify(t *testing.T) {
	job := Job{ID: "i", Job: "j", RequestedAt: "t", RequestedBy: "a\u2028b\u2029c"}
	serialized, err := Serialize(job)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\"id\":\"i\",\"job\":\"j\",\"requestedAt\":\"t\",\"requestedBy\":\"a\u2028b\u2029c\"}"
	if serialized != want {
		t.Fatalf("line separators escaped\n got: %q\nwant: %q", serialized, want)
	}
	reparsed, ok := Parse(serialized)
	if !ok || reparsed.RequestedBy != job.RequestedBy {
		t.Fatalf("reparse = %#v ok=%v", reparsed, ok)
	}
	literal := Job{ID: "i", Job: "j", RequestedAt: "t", RequestedBy: `x\u2028y\u2029z`}
	encoded, err := Serialize(literal)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(encoded, `"requestedBy":"x\\u2028y\\u2029z"`) {
		t.Fatalf("literal backslash escape text changed: %s", encoded)
	}
}

func TestSerializeOmitsEmptyFieldsAndDoesNotHtmlEscape(t *testing.T) {
	job := Job{ID: "i", Job: "j", RequestedAt: "t", RequestedBy: "a<b>&c"}
	serialized, err := Serialize(job)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"i","job":"j","requestedAt":"t","requestedBy":"a<b>&c"}`
	if serialized != want {
		t.Fatalf("got %s want %s", serialized, want)
	}
	if strings.Contains(serialized, `"data"`) || strings.Contains(serialized, `"dedupeKey"`) {
		t.Fatalf("empty optional fields were emitted: %s", serialized)
	}
}

func TestSerializationFailureIsReported(t *testing.T) {
	job := Job{ID: "i", Job: "j", RequestedAt: "t", Data: map[string]any{"bad": func() {}}}
	if _, err := Serialize(job); err == nil {
		t.Fatal("expected serialization error for unsupported value")
	}
}

func TestKeysAndAutomaticAcceptanceIdentity(t *testing.T) {
	if got := CronJobDedupeKey("  セッション:🔴  "); got != "cron:jobs:dedupe:セッション:🔴" {
		t.Fatalf("dedupe key = %q", got)
	}
	if got := buildDefaultDedupeToken(" job ", " ch ", "", " acc "); got != "job:ch:acc" {
		t.Fatalf("default token = %q", got)
	}
	job := testJob("id", func(j *Job) {
		j.Job = "stream-memory-summary"
		j.ChannelID = "  チャンネル  "
		j.Data = map[string]any{"source": "stream_offline", "sessionID": "  sess-🎬  "}
	})
	if got := AutomaticAcceptanceKey(job); got != "cron:jobs:accepted:stream-memory-summary:チャンネル:sess-🎬" {
		t.Fatalf("automatic key = %q", got)
	}
	job.Data["source"] = "manual"
	if got := AutomaticAcceptanceKey(job); got != "" {
		t.Fatalf("manual key should be empty: %q", got)
	}
	job.Data["source"] = "stream_offline"
	job.ChannelID = "   "
	if got := AutomaticAcceptanceKey(job); got != "" {
		t.Fatalf("empty channel key should be empty: %q", got)
	}
	if got := activeKey(Job{ID: "only"}, "q"); got != "q\x00job:only" {
		t.Fatalf("active key = %q", got)
	}
}

func TestDueAtAndRetryRequestedAtComparison(t *testing.T) {
	now := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if got := dueAt(Job{Data: map[string]any{"notBeforeUnix": int64(0)}}, now); !got.Equal(now) {
		t.Fatalf("dueAt zero = %v", got)
	}
	if got := dueAt(Job{Data: map[string]any{"notBeforeUnix": int64(now.Unix() + 60)}}, now); !got.Equal(now.Add(time.Minute)) {
		t.Fatalf("dueAt future = %v", got)
	}
	if got := dueAt(Job{Data: map[string]any{"notBeforeUnix": int64(now.Unix() - 60)}}, now); !got.Equal(now) {
		t.Fatalf("dueAt past = %v", got)
	}
	if got := dueAt(Job{Data: map[string]any{"notBeforeUnix": float64(now.Unix()) + 60.25}}, now); !got.Equal(now.Add(60*time.Second + 250*time.Millisecond)) {
		t.Fatalf("dueAt fractional = %v", got)
	}
	if got := dueAt(Job{Data: map[string]any{"notBeforeUnix": "60.5"}}, now); !got.Equal(now) {
		t.Fatalf("dueAt numeric string in the past = %v", got)
	}
	futureString := dueAt(Job{Data: map[string]any{"notBeforeUnix": "1793577660.75"}}, now)
	wantString := time.UnixMilli(1793577660750).UTC()
	if !futureString.Equal(wantString) {
		t.Fatalf("dueAt numeric string = %v, want %v", futureString, wantString)
	}
	for _, invalid := range []any{nil, "", "nope", math.Inf(1), math.NaN(), float64(-1)} {
		if got := dueAt(Job{Data: map[string]any{"notBeforeUnix": invalid}}, now); !got.Equal(now) {
			t.Fatalf("dueAt invalid %#v = %v, want now", invalid, got)
		}
	}
	until := time.Date(2026, 11, 2, 0, 1, 0, 0, time.UTC)
	if !requestedAtReached("2026-11-02T00:01:00+00:00", until) {
		t.Fatal("equal requestedAt should be accepted")
	}
	if !requestedAtReached("2026-11-02T00:01:00.000Z", until) {
		t.Fatal("equal millisecond requestedAt should be accepted")
	}
	if !requestedAtReached("2026-11-02T00:01:00", until) {
		t.Fatal("naive ISO requestedAt should be treated as UTC")
	}
	if !requestedAtReached("2026-11-02 00:01:00Z", until) {
		t.Fatal("space-separated ISO requestedAt should be accepted")
	}
	if requestedAtReached("2026-11-02T00:00:59.999Z", until) {
		t.Fatal("older requestedAt must not qualify")
	}
	if requestedAtReached("not a date", until) {
		t.Fatal("invalid requestedAt must not qualify")
	}
}

func TestDedupeDurationDefaultsAndLegacyEnvironment(t *testing.T) {
	t.Setenv("CRON_JOBS_DEDUPE_SECONDS", "")
	if got, err := defaultDedupeSeconds(); err != nil || got != 900 {
		t.Fatalf("default dedupe = %d, %v", got, err)
	}
	t.Setenv("CRON_JOBS_DEDUPE_SECONDS", "30")
	if got, err := defaultDedupeSeconds(); err != nil || got != 60 {
		t.Fatalf("minimum dedupe = %d, %v", got, err)
	}
	t.Setenv("CRON_JOBS_DEDUPE_SECONDS", "0x80")
	if got, err := defaultDedupeSeconds(); err != nil || got != 128 {
		t.Fatalf("hex radix env = %d, %v", got, err)
	}
	for _, invalid := range []string{"nope", "Infinity", "NaN", "0x"} {
		t.Setenv("CRON_JOBS_DEDUPE_SECONDS", invalid)
		if _, err := defaultDedupeSeconds(); err == nil {
			t.Fatalf("invalid env %q must fail honestly", invalid)
		}
	}
	t.Setenv("CRON_JOBS_DEDUPE_SECONDS", "nope")

	t.Setenv("STREAM_MEMORY_SUMMARY_DEDUPE_SECONDS", "30")
	if got := legacyDedupeSeconds(Job{Job: "stream-memory-summary"}); got != 60 {
		t.Fatalf("legacy min = %d", got)
	}
	t.Setenv("STREAM_MEMORY_WEEKLY_DEDUPE_SECONDS", "nan")
	if got := legacyDedupeSeconds(Job{Job: "memory-maintenance-weekly"}); got != 60 {
		t.Fatalf("legacy invalid = %d", got)
	}
	if got := legacyDedupeSeconds(Job{Job: "clip-recommendation-analysis", Data: map[string]any{"source": "recovery"}}); got != 3600 {
		t.Fatalf("legacy recovery = %d", got)
	}
	t.Setenv("CLIP_RECOMMENDATIONS_DEDUPE_SECONDS", "7200")
	if got := legacyDedupeSeconds(Job{Job: "unknown"}); got != 7200 {
		t.Fatalf("legacy clip default = %d", got)
	}
}
