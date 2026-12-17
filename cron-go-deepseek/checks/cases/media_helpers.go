package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

// mediaFailure is a black-box assertion failure raised by the media-prefixed
// case files. It is recovered by mediaRunCase so lab reports one worker error.
type mediaFailure string

func (f mediaFailure) Error() string { return string(f) }

type mediaCase struct {
	ctx context.Context
	s   *lab.Suite
}

func (m *mediaCase) fail(format string, args ...any) {
	panic(mediaFailure(fmt.Sprintf(format, args...)))
}

func (m *mediaCase) require(condition bool, format string, args ...any) {
	if !condition {
		m.fail(format, args...)
	}
}

func (m *mediaCase) noErr(err error, format string, args ...any) {
	if err != nil {
		m.fail("%s: %v", fmt.Sprintf(format, args...), err)
	}
}

func mediaRunCase(ctx context.Context, s *lab.Suite, fn func(*mediaCase)) (err error) {
	m := &mediaCase{ctx: ctx, s: s}
	defer func() {
		if recovered := recover(); recovered != nil {
			if failure, ok := recovered.(mediaFailure); ok {
				err = failure
				return
			}
			panic(recovered)
		}
	}()
	fn(m)
	return nil
}

func (m *mediaCase) runOnce(env map[string]string) lab.Result {
	res, err := m.s.RunOnce(m.ctx, env)
	m.noErr(err, "worker %s framework error", m.s.Worker)
	m.require(!res.TimedOut, "worker %s timed out after %s stdout=%s stderr=%s", m.s.Worker, res.Duration, res.Stdout, res.Stderr)
	m.require(utf8.ValidString(res.Stdout), "worker %s stdout is not valid UTF-8", m.s.Worker)
	m.require(utf8.ValidString(res.Stderr), "worker %s stderr is not valid UTF-8", m.s.Worker)
	return res
}

func (m *mediaCase) runOnceTimeout(env map[string]string, timeout time.Duration) lab.Result {
	res, err := m.s.RunOnceWithTimeout(m.ctx, env, timeout)
	m.noErr(err, "worker %s framework error", m.s.Worker)
	m.require(!res.TimedOut, "worker %s timed out after %s stdout=%s stderr=%s", m.s.Worker, res.Duration, res.Stdout, res.Stderr)
	m.require(utf8.ValidString(res.Stdout), "worker %s stdout is not valid UTF-8", m.s.Worker)
	m.require(utf8.ValidString(res.Stderr), "worker %s stderr is not valid UTF-8", m.s.Worker)
	return res
}

func (m *mediaCase) runOK(env map[string]string) lab.Result {
	res := m.runOnce(env)
	m.require(res.OK() && res.ExitCode == 0, "worker %s exit=%d timedOut=%v stdout=%s stderr=%s", m.s.Worker, res.ExitCode, res.TimedOut, res.Stdout, res.Stderr)
	return res
}

func (m *mediaCase) runOKTimeout(env map[string]string, timeout time.Duration) lab.Result {
	res := m.runOnceTimeout(env, timeout)
	m.require(res.OK() && res.ExitCode == 0, "worker %s exit=%d timedOut=%v stdout=%s stderr=%s", m.s.Worker, res.ExitCode, res.TimedOut, res.Stdout, res.Stderr)
	return res
}

func (m *mediaCase) runFail(env map[string]string) lab.Result {
	res := m.runOnce(env)
	m.require(!res.OK() && !res.TimedOut && res.ExitCode != 0, "worker %s unexpectedly succeeded stdout=%s stderr=%s", m.s.Worker, res.Stdout, res.Stderr)
	return res
}

func (m *mediaCase) runDryRun(env map[string]string) lab.Result {
	res, err := m.s.RunDryRun(m.ctx, env)
	m.noErr(err, "worker %s dry-run framework error", m.s.Worker)
	m.require(!res.TimedOut, "worker %s dry-run timed out after %s", m.s.Worker, res.Duration)
	m.require(utf8.ValidString(res.Stdout), "worker %s dry-run stdout is not valid UTF-8", m.s.Worker)
	m.require(utf8.ValidString(res.Stderr), "worker %s dry-run stderr is not valid UTF-8", m.s.Worker)
	m.require(res.OK() && res.ExitCode == 0, "worker %s dry-run exit=%d stdout=%s stderr=%s", m.s.Worker, res.ExitCode, res.Stdout, res.Stderr)
	return res
}

type mediaLogEntry struct {
	Level     string         `json:"level"`
	Timestamp string         `json:"timestamp"`
	Platform  string         `json:"platform"`
	Data      map[string]any `json:"data"`
}

func mediaParseLogs(text string) []mediaLogEntry {
	out := make([]mediaLogEntry, 0)
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var entry mediaLogEntry
		if err := json.Unmarshal([]byte(trimmed), &entry); err != nil {
			continue
		}
		if entry.Data == nil {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func mediaAllLogs(res lab.Result) []mediaLogEntry {
	out := mediaParseLogs(res.Stdout)
	out = append(out, mediaParseLogs(res.Stderr)...)
	return out
}

func mediaFindLog(logs []mediaLogEntry, message string) (mediaLogEntry, bool) {
	for _, entry := range logs {
		if got, _ := entry.Data["message"].(string); got == message {
			return entry, true
		}
	}
	return mediaLogEntry{}, false
}

func mediaFindLogFor(logs []mediaLogEntry, message, worker string) (mediaLogEntry, bool) {
	for _, entry := range logs {
		if got, _ := entry.Data["message"].(string); got != message {
			continue
		}
		if worker == "" {
			return entry, true
		}
		if gotWorker, _ := entry.Data["worker"].(string); gotWorker == worker {
			return entry, true
		}
	}
	return mediaLogEntry{}, false
}

func mediaRequireLog(m *mediaCase, logs []mediaLogEntry, message string) mediaLogEntry {
	entry, ok := mediaFindLog(logs, message)
	m.require(ok, "missing log %q; logs=%+v", message, logs)
	return entry
}

func mediaRequireLogFor(m *mediaCase, logs []mediaLogEntry, message, worker string) mediaLogEntry {
	entry, ok := mediaFindLogFor(logs, message, worker)
	m.require(ok, "missing log %q for worker %q; logs=%+v", message, worker, logs)
	return entry
}

func mediaNumber(v any) (float64, bool) {
	switch typed := v.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case json.Number:
		value, err := typed.Float64()
		return value, err == nil
	default:
		return 0, false
	}
}

func (m *mediaCase) number(v any, what string) float64 {
	number, ok := mediaNumber(v)
	m.require(ok, "%s is not numeric: %#v", what, v)
	return number
}

func mediaString(v any) string {
	text, _ := v.(string)
	return text
}

func (m *mediaCase) stringValue(v any, what string) string {
	text, ok := v.(string)
	m.require(ok, "%s is not a string: %#v", what, v)
	return text
}

func mediaAsMap(v any) map[string]any {
	switch typed := v.(type) {
	case bson.M:
		return map[string]any(typed)
	case map[string]any:
		return typed
	case bson.D:
		out := make(map[string]any, len(typed))
		for _, element := range typed {
			out[element.Key] = element.Value
		}
		return out
	default:
		return nil
	}
}

func mediaAsArray(v any) []any {
	switch typed := v.(type) {
	case bson.A:
		return []any(typed)
	case []any:
		return typed
	default:
		return nil
	}
}

func mediaAsTime(v any) (time.Time, bool) {
	switch typed := v.(type) {
	case time.Time:
		return typed, true
	case *time.Time:
		if typed != nil {
			return *typed, true
		}
		return time.Time{}, false
	case bson.DateTime:
		return typed.Time(), true
	default:
		return time.Time{}, false
	}
}

func (m *mediaCase) timeValue(v any, what string) time.Time {
	stamp, ok := mediaAsTime(v)
	m.require(ok, "%s is not a BSON/Go date: %#v", what, v)
	return stamp
}

func (m *mediaCase) stringSlice(v any, what string) []string {
	items := mediaAsArray(v)
	m.require(items != nil, "%s is not an array: %#v", what, v)
	out := make([]string, 0, len(items))
	for index, item := range items {
		text, ok := item.(string)
		m.require(ok, "%s[%d] is not a string: %#v", what, index, item)
		out = append(out, text)
	}
	return out
}

func mediaSortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func mediaEqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func (m *mediaCase) findOne(collection string, filter any) bson.M {
	var doc bson.M
	err := m.s.DB.Collection(collection).FindOne(m.ctx, filter).Decode(&doc)
	if err != nil {
		return nil
	}
	return doc
}

func (m *mediaCase) requireDoc(collection string, filter any, what string) bson.M {
	var doc bson.M
	err := m.s.DB.Collection(collection).FindOne(m.ctx, filter).Decode(&doc)
	m.noErr(err, "%s document missing", what)
	return doc
}

func (m *mediaCase) count(collection string, filter any) int64 {
	count, err := m.s.DB.Collection(collection).CountDocuments(m.ctx, filter)
	m.noErr(err, "count %s", collection)
	return count
}

func (m *mediaCase) clearCollections(names ...string) {
	for _, name := range names {
		err := m.s.DB.Collection(name).Drop(m.ctx)
		if err != nil && !strings.Contains(strings.ToLower(err.Error()), "ns not found") {
			m.noErr(err, "drop collection %s", name)
		}
	}
}

func (m *mediaCase) clearRedis(keys ...string) {
	if len(keys) > 0 {
		m.noErr(m.s.Redis.Del(m.ctx, keys...).Err(), "delete redis keys")
	}
}

func mediaContainsFold(text, needle string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(needle))
}
