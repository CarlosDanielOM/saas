package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"dimacron/checks/lab"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// Billing fixture helpers shared by the five DeepSeek Go billing worker cases.
// All identifiers are prefixed billing to stay private in package main.

const (
	billingAICreditsMeterID = "5103e79b-fd74-4ba8-a287-f95574f9addf"
	billingGiftFreeProduct  = "f14a61f4-a572-4c05-bf4e-1b013d0dc77a"
	billingGiftPaidProduct  = "6e0c530d-affc-44be-a51b-e11453ef1fa7"
	billingFreeProductID    = "fccf0669-adab-447d-89c8-d77d8b83bea5"
	billingPremiumProductID = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	billingProProductID     = "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"
)

type billingCheckFailure struct {
	message string
}

func billingFailf(format string, args ...any) {
	panic(billingCheckFailure{message: fmt.Sprintf(format, args...)})
}

func billingISO(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

func billingRequire(ok bool, format string, args ...any) {
	if !ok {
		billingFailf(format, args...)
	}
}

func billingNoErr(err error, format string, args ...any) {
	if err != nil {
		billingFailf("%s: %v", fmt.Sprintf(format, args...), err)
	}
}

func billingGuard(test func(context.Context, *lab.Suite)) func(context.Context, *lab.Suite) error {
	return func(ctx context.Context, s *lab.Suite) (err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				if failure, ok := recovered.(billingCheckFailure); ok {
					err = fmt.Errorf("%s", failure.message)
					return
				}
				panic(recovered)
			}
		}()
		test(ctx, s)
		return nil
	}
}

func billingReset(ctx context.Context, s *lab.Suite) {
	billingNoErr(s.DB.Drop(ctx), "drop disposable fixture database")
	billingNoErr(s.Redis.FlushDB(ctx).Err(), "flush disposable fixture redis")
}

func billingRunOnce(ctx context.Context, s *lab.Suite, env map[string]string) lab.Result {
	res, err := s.RunOnce(ctx, env)
	billingNoErr(err, "run worker %s", s.Worker)
	billingRequire(!res.TimedOut, "worker %s timed out after %s", s.Worker, res.Duration)
	billingRequire(utf8.ValidString(res.Stdout), "worker %s stdout is not valid UTF-8", s.Worker)
	billingRequire(utf8.ValidString(res.Stderr), "worker %s stderr is not valid UTF-8", s.Worker)
	return res
}

func billingRunOK(ctx context.Context, s *lab.Suite, env map[string]string) lab.Result {
	res := billingRunOnce(ctx, s, env)
	billingRequire(res.OK() && res.ExitCode == 0, "worker %s exited %d, stdout=%q stderr=%q", s.Worker, res.ExitCode, res.Stdout, res.Stderr)
	return res
}

func billingRunDryRun(ctx context.Context, s *lab.Suite, env map[string]string) lab.Result {
	res, err := s.RunDryRun(ctx, env)
	billingNoErr(err, "dry-run worker %s", s.Worker)
	billingRequire(!res.TimedOut, "dry-run worker %s timed out", s.Worker)
	billingRequire(res.OK() && res.ExitCode == 0, "dry-run worker %s exited %d, stdout=%q stderr=%q", s.Worker, res.ExitCode, res.Stdout, res.Stderr)
	billingRequire(utf8.ValidString(res.Stdout), "dry-run %s stdout is not valid UTF-8", s.Worker)
	billingRequire(utf8.ValidString(res.Stderr), "dry-run %s stderr is not valid UTF-8", s.Worker)
	return res
}

func billingInsertOne(ctx context.Context, s *lab.Suite, collection string, document any) {
	_, err := s.DB.Collection(collection).InsertOne(ctx, document)
	billingNoErr(err, "seed %s", collection)
}

func billingInsertMany(ctx context.Context, s *lab.Suite, collection string, documents []any) {
	if len(documents) == 0 {
		return
	}
	_, err := s.DB.Collection(collection).InsertMany(ctx, documents)
	billingNoErr(err, "seed %s", collection)
}

func billingFindOne(ctx context.Context, s *lab.Suite, collection string, filter any) (bson.M, bool) {
	var raw bson.M
	err := s.DB.Collection(collection).FindOne(ctx, filter).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false
	}
	billingNoErr(err, "find %s", collection)
	return raw, true
}

func billingFindAll(ctx context.Context, s *lab.Suite, collection string, filter any) []bson.M {
	cursor, err := s.DB.Collection(collection).Find(ctx, filter)
	billingNoErr(err, "find %s", collection)
	defer func() { _ = cursor.Close(context.Background()) }()
	var docs []bson.M
	billingNoErr(cursor.All(ctx, &docs), "decode %s", collection)
	return docs
}

func billingCount(ctx context.Context, s *lab.Suite, collection string, filter any) int64 {
	if filter == nil {
		filter = bson.M{}
	}
	count, err := s.DB.Collection(collection).CountDocuments(ctx, filter)
	billingNoErr(err, "count %s", collection)
	return count
}

func billingUpdateOne(ctx context.Context, s *lab.Suite, collection string, filter, update any) {
	_, err := s.DB.Collection(collection).UpdateOne(ctx, filter, update)
	billingNoErr(err, "update %s", collection)
}

func billingRedisList(ctx context.Context, s *lab.Suite, key string) []string {
	items, err := s.Redis.LRange(ctx, key, 0, -1).Result()
	billingNoErr(err, "read redis list %s", key)
	return items
}

func billingAsMap(value any) map[string]any {
	switch typed := value.(type) {
	case map[string]any:
		return typed
	case bson.M:
		return map[string]any(typed)
	case bson.D:
		out := make(map[string]any, len(typed))
		for _, entry := range typed {
			out[entry.Key] = entry.Value
		}
		return out
	default:
		return nil
	}
}

func billingChild(doc map[string]any, key string) map[string]any {
	child := billingAsMap(doc[key])
	billingRequire(child != nil, "field %s is not a document: %#v", key, doc[key])
	return child
}

func billingSlice(value any) []any {
	switch typed := value.(type) {
	case []any:
		return typed
	case bson.A:
		return []any(typed)
	default:
		return nil
	}
}

func billingNumberValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int8:
		return float64(typed), true
	case int16:
		return float64(typed), true
	case int32:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case uint:
		return float64(typed), true
	case uint8:
		return float64(typed), true
	case uint16:
		return float64(typed), true
	case uint32:
		return float64(typed), true
	case uint64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	default:
		return 0, false
	}
}

func billingRequireString(doc map[string]any, key, want string) {
	raw, exists := doc[key]
	billingRequire(exists, "field %s is missing in %#v", key, doc)
	got, ok := raw.(string)
	billingRequire(ok, "field %s is not a string: %#v", key, raw)
	billingRequire(got == want, "field %s = %q, want %q", key, got, want)
}

func billingRequireBool(doc map[string]any, key string, want bool) {
	raw, exists := doc[key]
	billingRequire(exists, "field %s is missing in %#v", key, doc)
	got, ok := raw.(bool)
	billingRequire(ok, "field %s is not a bool: %#v", key, raw)
	billingRequire(got == want, "field %s = %v, want %v", key, got, want)
}

func billingRequireNumber(doc map[string]any, key string, want float64) {
	raw, exists := doc[key]
	billingRequire(exists, "field %s is missing in %#v", key, doc)
	got, ok := billingNumberValue(raw)
	billingRequire(ok, "field %s is not numeric: %#v", key, raw)
	billingRequire(got == want, "field %s = %v, want %v", key, got, want)
}

func billingRequireNumberNear(doc map[string]any, key string, want, tolerance float64) {
	raw, exists := doc[key]
	billingRequire(exists, "field %s is missing", key)
	got, ok := billingNumberValue(raw)
	billingRequire(ok, "field %s is not numeric: %#v", key, raw)
	delta := got - want
	if delta < 0 {
		delta = -delta
	}
	billingRequire(delta <= tolerance, "field %s = %v, want near %v (±%v)", key, got, want, tolerance)
}

func billingRequireNil(doc map[string]any, key string) {
	value, exists := doc[key]
	billingRequire(exists && value == nil, "field %s = %#v, want null", key, value)
}

func billingRequireAbsent(doc map[string]any, key string) {
	_, exists := doc[key]
	billingRequire(!exists, "field %s must be absent, got %#v", key, doc[key])
}

func billingRequirePresentDate(doc map[string]any, key string) time.Time {
	raw, exists := doc[key]
	billingRequire(exists && raw != nil, "field %s must be a date, got %#v", key, raw)
	return billingRequirePanicFreeDate(raw, key)
}

func billingDateValue(value any) (time.Time, bool) {
	switch typed := value.(type) {
	case time.Time:
		return typed.UTC(), true
	case *time.Time:
		if typed == nil {
			return time.Time{}, false
		}
		return typed.UTC(), true
	case bson.DateTime:
		return typed.Time().UTC(), true
	case *bson.DateTime:
		if typed == nil {
			return time.Time{}, false
		}
		return typed.Time().UTC(), true
	default:
		return time.Time{}, false
	}
}

func billingRequireDate(doc map[string]any, key string) time.Time {
	raw, exists := doc[key]
	billingRequire(exists, "field %s is missing in %#v", key, doc)
	parsed, ok := billingDateValue(raw)
	billingRequire(ok, "field %s is not a date: %#v", key, raw)
	return parsed
}

func billingRequirePanicFreeDate(value any, label string) time.Time {
	parsed, ok := billingDateValue(value)
	billingRequire(ok, "%s is not a date: %#v", label, value)
	return parsed
}

func billingRequireTimeNear(actual, want time.Time, tolerance time.Duration, label string) {
	delta := actual.Sub(want)
	if delta < 0 {
		delta = -delta
	}
	billingRequire(delta <= tolerance, "%s = %s, want near %s (±%s)", label, actual.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano), tolerance)
}

func billingJSONMap(raw []byte) map[string]any {
	var value map[string]any
	billingNoErr(json.Unmarshal(raw, &value), "decode JSON body %q", string(raw))
	return value
}

func billingJSONLogs(output string) []map[string]any {
	entries := make([]map[string]any, 0)
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(trimmed), &entry); err != nil {
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

func billingFindLog(output, message string) (map[string]any, bool) {
	for _, entry := range billingJSONLogs(output) {
		data := billingAsMap(entry["data"])
		if data == nil {
			continue
		}
		if text, _ := data["message"].(string); text == message {
			return data, true
		}
	}
	return nil, false
}

func billingRequireLog(output, message string) map[string]any {
	data, ok := billingFindLog(output, message)
	billingRequire(ok, "log %q not found in output:\n%s", message, output)
	return data
}

type billingTelemetrySample struct {
	Kind    string
	Name    string
	Outcome string
	Count   float64
	Sum     float64
	Max     float64
}

func billingTelemetry(ctx context.Context, s *lab.Suite) []billingTelemetrySample {
	rawItems, err := s.Redis.LRange(ctx, "observability:v1:inbox", 0, -1).Result()
	billingNoErr(err, "read observability inbox")
	samples := make([]billingTelemetrySample, 0)
	for _, raw := range rawItems {
		var envelope map[string]any
		if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
			continue
		}
		for _, metricRaw := range billingSlice(envelope["metrics"]) {
			metric := billingAsMap(metricRaw)
			if metric == nil {
				continue
			}
			kind, _ := metric["kind"].(string)
			name, _ := metric["name"].(string)
			outcome, _ := metric["outcome"].(string)
			count, _ := billingNumberValue(metric["count"])
			sum, _ := billingNumberValue(metric["sum"])
			max, _ := billingNumberValue(metric["max"])
			samples = append(samples, billingTelemetrySample{
				Kind: kind, Name: name, Outcome: outcome, Count: count, Sum: sum, Max: max,
			})
		}
	}
	return samples
}

func billingRequireMetric(ctx context.Context, s *lab.Suite, kind, name, outcome string) billingTelemetrySample {
	for _, sample := range billingTelemetry(ctx, s) {
		if sample.Kind == kind && sample.Name == name && sample.Outcome == outcome {
			return sample
		}
	}
	billingFailf("telemetry metric %s/%s outcome %q not found; have %#v", kind, name, outcome, billingTelemetry(ctx, s))
	return billingTelemetrySample{}
}

type billingPhase struct {
	value atomic.Int32
}

func (p *billingPhase) Set(value int32) {
	p.value.Store(value)
}

func (p *billingPhase) Get() int32 {
	return p.value.Load()
}

type billingRecordedRequest struct {
	Method   string
	Path     string
	RawPath  string
	RawQuery string
	Query    url.Values
	Header   http.Header
	Body     []byte
}

type billingHTTPResponse struct {
	Status      int
	ContentType string
	Body        any
}

type billingHTTPServer struct {
	mu       sync.Mutex
	handler  func(billingRecordedRequest) billingHTTPResponse
	requests []billingRecordedRequest
	server   *httptest.Server
}

func billingNewHTTPServer(handler func(billingRecordedRequest) billingHTTPResponse) *billingHTTPServer {
	server := &billingHTTPServer{handler: handler}
	server.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if readErr != nil {
			http.Error(w, "read request body", http.StatusBadRequest)
			return
		}
		record := billingRecordedRequest{
			Method: r.Method, Path: r.URL.Path, RawPath: r.URL.EscapedPath(),
			RawQuery: r.URL.RawQuery, Query: r.URL.Query(), Header: r.Header.Clone(), Body: body,
		}
		server.mu.Lock()
		server.requests = append(server.requests, record)
		handler := server.handler
		server.mu.Unlock()
		response := handler(record)
		status := response.Status
		if status == 0 {
			status = http.StatusOK
		}
		contentType := response.ContentType
		if contentType == "" {
			contentType = "application/json"
		}
		w.Header().Set("Content-Type", contentType)
		var payload []byte
		switch typed := response.Body.(type) {
		case nil:
		case string:
			payload = []byte(typed)
		case []byte:
			payload = typed
		default:
			encoded, err := json.Marshal(typed)
			if err != nil {
				http.Error(w, "encode response", http.StatusInternalServerError)
				return
			}
			payload = encoded
		}
		w.WriteHeader(status)
		if len(payload) > 0 {
			_, _ = w.Write(payload)
		}
	}))
	return server
}

func (s *billingHTTPServer) URL() string {
	return s.server.URL
}

func (s *billingHTTPServer) Close() {
	if s != nil && s.server != nil {
		s.server.Close()
	}
}

func (s *billingHTTPServer) Requests() []billingRecordedRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]billingRecordedRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

func (s *billingHTTPServer) CountRequests(method, path string) int {
	count := 0
	for _, request := range s.Requests() {
		if request.Method == method && request.Path == path {
			count++
		}
	}
	return count
}
