package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	replayTestPrefsKey = "replay-preferences-key-0123456789abcdefghij"
	replayTestSession  = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

func replayBoxJSON(role string, x, y, w, h int) string {
	return fmt.Sprintf(`{"role":%q,"x":%d,"y":%d,"w":%d,"h":%d}`, role, x, y, w, h)
}

func replayFrameJSON(seq, ms int, kind string, boxes ...string) string {
	return fmt.Sprintf(`{"seq":%d,"ms":%d,"page":"commands","kind":%q,"width":390,"height":844,"x":500,"y":400,"scroll":10,"boxes":[%s]}`,
		seq, ms, kind, strings.Join(boxes, ","))
}

func replayBatchJSON(session string, version int, frames ...string) []byte {
	return []byte(fmt.Sprintf(`{"session":%q,"version":%d,"frames":[%s]}`, session, version, strings.Join(frames, ",")))
}

func TestReplayParseBatch(t *testing.T) {
	b, err := parseReplayBatch(replayBatchJSON(replayTestSession, 3,
		replayFrameJSON(4, 100, "click", replayBoxJSON("button", 10, 20, 100, 40), replayBoxJSON("nav", 0, 0, 1000, 60)),
		replayFrameJSON(5, 100, "move")))
	if err != nil {
		t.Fatal(err)
	}
	want := replayFrame{Seq: 4, MS: 100, Page: "commands", Kind: "click", Width: 390, Height: 844, X: 500, Y: 400, Scroll: 10,
		Boxes: []replayBox{{"button", 10, 20, 100, 40}, {"nav", 0, 0, 1000, 60}}}
	if b.Session != replayTestSession || b.Version != 3 || len(b.Frames) != 2 || !b.Frames[0].equal(want) ||
		b.Frames[1].Boxes == nil || len(b.Frames[1].Boxes) != 0 {
		t.Fatalf("parsed %+v", b)
	}
	// Equal elapsed times are allowed; the maximum batch and box counts fit.
	var frames []string
	for i := range replayBatchFrames {
		var boxes []string
		for range replayMaxBoxes {
			boxes = append(boxes, replayBoxJSON("panel", 0, 0, 1000, 1000))
		}
		frames = append(frames, replayFrameJSON(i, 1800000, "scroll", boxes...))
	}
	if body := replayBatchJSON(replayTestSession, 1, frames...); len(body) > replayBatchBytes {
		t.Fatalf("largest batch is %d bytes", len(body))
	} else if _, err := parseReplayBatch(body); err != nil {
		t.Fatal(err)
	}
}

func TestReplayParseRejects(t *testing.T) {
	frame := replayFrameJSON(0, 0, "click", replayBoxJSON("button", 10, 20, 100, 40))
	mutations := [][2]string{
		{`"seq":0`, `"seq":600`}, {`"seq":0`, `"seq":-1`}, {`"seq":0`, `"seq":0.0`}, {`"seq":0`, `"seq":0e0`},
		{`"seq":0`, `"seq":"0"`}, {`"seq":0`, `"seq":null`}, {`"ms":0`, `"ms":1800001`},
		{`"page":"commands"`, `"page":"settings"`}, {`"page":"commands"`, `"page":"Commands"`},
		{`"kind":"click"`, `"kind":"keydown"`}, {`"width":390`, `"width":0`}, {`"height":844`, `"height":10001`},
		{`"x":500`, `"x":1001`}, {`"y":400`, `"y":-1`}, {`"scroll":10`, `"scroll":101`},
		{`"scroll":10`, `"scroll":10,"text":"hi"`}, {`"scroll":10`, `"scroll":10,"scroll":10`}, {`"scroll":10,`, ``},
		{`"role":"button"`, `"role":"text"`}, {`"w":100`, `"w":0`}, {`"x":10`, `"x":901`}, {`"h":40`, `"h":981`},
		{`"h":40}`, `"h":40,"label":"Save"}`}, {`"role":"button",`, ``}, {`"boxes":[`, `"boxes":null,"b":[`},
	}
	var bodies [][]byte
	for _, m := range mutations {
		changed := strings.Replace(frame, m[0], m[1], 1)
		if changed == frame {
			t.Fatalf("mutation %q did not apply", m[0])
		}
		bodies = append(bodies, replayBatchJSON(replayTestSession, 1, changed))
	}
	thirteen := make([]string, replayBatchFrames+1)
	for i := range thirteen {
		thirteen[i] = replayFrameJSON(i, i, "move")
	}
	boxes := make([]string, replayMaxBoxes+1)
	for i := range boxes {
		boxes[i] = replayBoxJSON("panel", 0, 0, 10, 10)
	}
	bodies = append(bodies,
		replayBatchJSON(strings.ToUpper(replayTestSession), 1, frame),
		replayBatchJSON("0f8fad5b-d9cb-169f-a165-70867728950e", 1, frame), // version 1 UUID
		replayBatchJSON("0f8fad5b-d9cb-469f-c165-70867728950e", 1, frame), // wrong variant
		replayBatchJSON("0f8fad5bd9cb469fa16570867728950e", 1, frame),
		replayBatchJSON(replayTestSession, -1, frame),
		replayBatchJSON(replayTestSession, 0, frame),
		replayBatchJSON(replayTestSession, 1),
		replayBatchJSON(replayTestSession, 1, thirteen...),
		replayBatchJSON(replayTestSession, 1, replayFrameJSON(0, 0, "move", boxes...)),
		replayBatchJSON(replayTestSession, 1, replayFrameJSON(1, 0, "move"), replayFrameJSON(1, 0, "move")),
		replayBatchJSON(replayTestSession, 1, replayFrameJSON(2, 0, "move"), replayFrameJSON(1, 0, "move")),
		replayBatchJSON(replayTestSession, 1, replayFrameJSON(1, 10, "move"), replayFrameJSON(2, 9, "move")),
		append(replayBatchJSON(replayTestSession, 1, frame), []byte(`{}`)...),
		[]byte(`{"version":1,"frames":[`+frame+`]}`),
		[]byte(`{"session":"`+replayTestSession+`","version":1,"frames":[`+frame+`],"url":"x"}`),
		[]byte(`{"session":"`+replayTestSession+`","version":1.5,"frames":[`+frame+`]}`),
		[]byte(`{"session":"`+replayTestSession+`","version":1,"frames":null}`),
		[]byte(`[`+frame+`]`),
		[]byte(``),
	)
	for _, body := range bodies {
		if b, err := parseReplayBatch(body); err == nil {
			t.Errorf("accepted %s as %+v", body, b)
		}
	}
}

func TestReplayParsePreference(t *testing.T) {
	for body, want := range map[string]replayPreference{
		`{"enabled":true,"version":3}`:                {true, 3},
		` {"version":0, "enabled":false} `:            {false, 0},
		`{"enabled":true,"version":9007199254740991}`: {true, 1<<53 - 1},
	} {
		if got, err := parseReplayPreference([]byte(body)); err != nil || got != want {
			t.Errorf("%s: %+v %v", body, got, err)
		}
	}
	for _, body := range []string{``, `{}`, `[]`, `null`, `{"enabled":true}`, `{"version":1}`, `{"enabled":"true","version":1}`,
		`{"enabled":null,"version":1}`, `{"enabled":true,"version":1,"product_analytics":true}`, `{"enabled":true,"enabled":false,"version":1}`,
		`{"enabled":true,"version":-1}`, `{"enabled":true,"version":1.0}`, `{"enabled":true,"version":9007199254740992}`,
		`{"enabled":true,"version":1}{}`, `{"enabled":1,"version":1}`} {
		if got, err := parseReplayPreference([]byte(body)); err == nil {
			t.Errorf("accepted %s as %+v", body, got)
		}
	}
}

func TestReplayBoxEncoding(t *testing.T) {
	boxes := []replayBox{{"next", 0, 0, 1000, 1000}, {"nav", 999, 999, 1, 1}, {"button", 10, 20, 100, 40}}
	raw := encodeReplayBoxes(boxes)
	if len(raw) != 27 || raw[0] != byte(len(replayRoles)-1) {
		t.Fatalf("encoded %x", raw)
	}
	if got, err := decodeReplayBoxes(raw); err != nil || !slices.Equal(got, boxes) {
		t.Fatalf("decoded %+v %v", got, err)
	}
	if empty := encodeReplayBoxes(nil); empty == nil || len(empty) != 0 {
		t.Fatal("empty boxes must encode as an empty, non-NULL value")
	}
	if got, err := decodeReplayBoxes([]byte{}); err != nil || got == nil || len(got) != 0 {
		t.Fatal("empty boxes must decode as an empty array")
	}
	bad := [][]byte{raw[:8], {255, 0, 0, 0, 0, 0, 1, 0, 1}, {0, 0, 0, 0, 0, 0, 0, 0, 1}, {0, 3, 232, 0, 0, 0, 1, 0, 1},
		make([]byte, (replayMaxBoxes+1)*replayBoxBytes)}
	for _, b := range bad {
		if _, err := decodeReplayBoxes(b); err == nil {
			t.Errorf("decoded corrupt %x", b)
		}
	}
}

func replayPress(ms int, page string, x, y int) replayFrame {
	return replayFrame{MS: ms, Page: page, Kind: "click", X: x, Y: y}
}

func TestReplayRepeats(t *testing.T) {
	move := replayFrame{MS: 150, Page: "commands", Kind: "move", X: 900, Y: 900}
	cases := []struct {
		name   string
		frames []replayFrame
		want   int
	}{
		{"three presses", []replayFrame{replayPress(0, "commands", 500, 400), move, replayPress(500, "commands", 510, 400), replayPress(1000, "commands", 500, 410)}, 1},
		{"two presses", []replayFrame{replayPress(0, "commands", 500, 400), replayPress(500, "commands", 500, 400)}, 0},
		{"radius edge", []replayFrame{replayPress(0, "commands", 500, 400), replayPress(10, "commands", 536, 448), replayPress(20, "commands", 464, 352)}, 1},
		{"outside radius", []replayFrame{replayPress(0, "commands", 500, 400), replayPress(10, "commands", 537, 448), replayPress(20, "commands", 500, 400)}, 0},
		{"window edge", []replayFrame{replayPress(0, "tts", 1, 1), replayPress(1000, "tts", 1, 1), replayPress(2000, "tts", 1, 1)}, 1},
		{"outside window", []replayFrame{replayPress(0, "tts", 1, 1), replayPress(1000, "tts", 1, 1), replayPress(2001, "tts", 1, 1)}, 0},
		{"keyboard presses at 0,0", []replayFrame{replayPress(0, "tts", 0, 0), replayPress(10, "tts", 0, 0), replayPress(20, "tts", 0, 0)}, 0},
		{"pointer press skips keyboard", []replayFrame{replayPress(0, "tts", 5, 0), replayPress(10, "tts", 0, 0), replayPress(20, "tts", 5, 0), replayPress(30, "tts", 0, 5)}, 1},
		{"page change breaks", []replayFrame{replayPress(0, "tts", 5, 5), replayPress(10, "pet", 5, 5), replayPress(20, "tts", 5, 5)}, 0},
		{"far press breaks", []replayFrame{replayPress(0, "tts", 5, 5), replayPress(10, "tts", 5, 5), replayPress(20, "tts", 900, 900), replayPress(30, "tts", 5, 5)}, 0},
		{"later start", []replayFrame{replayPress(0, "tts", 900, 900), replayPress(10, "tts", 5, 5), replayPress(20, "tts", 5, 5), replayPress(30, "tts", 5, 5)}, 1},
		{"two runs", []replayFrame{replayPress(0, "tts", 5, 5), replayPress(10, "tts", 5, 5), replayPress(20, "tts", 5, 5), replayPress(30, "tts", 5, 5),
			replayPress(3000, "tts", 5, 5), replayPress(3010, "tts", 5, 5), replayPress(3020, "tts", 5, 5)}, 2},
		{"run ends at window", []replayFrame{replayPress(0, "tts", 5, 5), replayPress(1000, "tts", 5, 5), replayPress(2000, "tts", 5, 5),
			replayPress(2500, "tts", 5, 5), replayPress(2600, "tts", 5, 5)}, 1},
	}
	for _, c := range cases {
		if got := replayRepeats(c.frames); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
}

func TestReplaySummary(t *testing.T) {
	frames := []replayFrame{
		{MS: 0, Page: "dashboard", Kind: "open"},
		replayPress(100, "commands", 500, 400), replayPress(200, "commands", 500, 400), replayPress(300, "commands", 500, 400),
		{MS: 400, Page: "commands", Kind: "invalid"},
		{MS: 900, Page: "modules", Kind: "error"},
		{MS: 900, Page: "dashboard", Kind: "scroll", Scroll: 40},
		replayPress(5000, "modules", 0, 0),
	}
	var s replaySession
	summarizeReplay(&s, frames)
	if s.FrameCount != 8 || s.DurationMS != 5000 || s.Clicks != 4 || s.Errors != 2 || s.Repeats != 1 ||
		!slices.Equal(s.Pages, []string{"dashboard", "commands", "modules"}) {
		t.Fatalf("summary %+v", s)
	}
	summarizeReplay(&s, nil)
	if s.FrameCount != 0 || s.DurationMS != 0 || s.Clicks != 0 || s.Errors != 0 || s.Repeats != 0 || s.Pages == nil || len(s.Pages) != 0 {
		t.Fatalf("empty summary %+v", s)
	}
}

func TestReplayLimiter(t *testing.T) {
	l := newReplayLimiter()
	a, b := ref('a'), ref('b')
	for i := range replayRatePerMinute {
		if !l.allow(a, testNow) {
			t.Fatalf("request %d refused", i+1)
		}
	}
	if l.allow(a, testNow) || !l.allow(b, testNow) {
		t.Fatal("limit is not per creator")
	}
	if l.allow(a, testNow.Add(1499*time.Millisecond)) || !l.allow(a, testNow.Add(1500*time.Millisecond)) || l.allow(a, testNow.Add(1500*time.Millisecond)) {
		t.Fatal("refill is not 40 per minute")
	}
	later := testNow.Add(time.Minute + 1500*time.Millisecond)
	for i := range replayRatePerMinute {
		if !l.allow(a, later) {
			t.Fatalf("after a quiet minute, request %d refused", i+1)
		}
	}
	// Tracking is bounded: recent callers are kept, idle ones are dropped.
	full := newReplayLimiter()
	for i := range replayRateKeys {
		if !full.allow(fmt.Sprintf("%064x", i), testNow) {
			t.Fatal("refused a new creator below the bound")
		}
	}
	if full.allow(ref('f'), testNow) {
		t.Fatal("tracked more creators than the bound")
	}
	if !full.allow(ref('f'), testNow.Add(2*time.Second)) || len(full.next) != 1 {
		t.Fatalf("idle creators were not dropped: %d", len(full.next))
	}
}

type replayFake struct {
	*fakeStore
	pref      replayPreference
	err       error
	arg       string
	want      replayPreference
	batch     replayBatch
	calls     int
	sessions  []replaySession
	truncated bool
	detail    *replayDetail
}

func (f *replayFake) replayPreference(_ context.Context, c string) (replayPreference, error) {
	f.calls, f.arg = f.calls+1, c
	return f.pref, f.err
}

func (f *replayFake) setReplayPreference(_ context.Context, c string, want replayPreference) (replayPreference, error) {
	f.calls, f.arg, f.want = f.calls+1, c, want
	return f.pref, f.err
}

func (f *replayFake) recordReplay(_ context.Context, c string, b replayBatch, _ time.Time) error {
	f.calls, f.arg, f.batch = f.calls+1, c, b
	return f.err
}

func (f *replayFake) replaySessions(_ context.Context, c string, _ time.Time) ([]replaySession, bool, error) {
	f.calls, f.arg = f.calls+1, c
	return f.sessions, f.truncated, f.err
}

func (f *replayFake) replaySession(_ context.Context, id string, _ time.Time) (*replayDetail, error) {
	f.calls, f.arg = f.calls+1, id
	return f.detail, f.err
}

func replayHandler(store backend, prefsKey string) http.Handler {
	s := newServer(config{IngestKey: testIngestKey, ReadKey: testReadKey, PreferencesKey: prefsKey}, store)
	s.now = func() time.Time { return testNow }
	return s.routes()
}

// replayDo sends a request; headers are name/value pairs and may repeat.
func replayDo(h http.Handler, method, target, key string, body []byte, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	if body != nil {
		r = httptest.NewRequest(method, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func replayKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func TestReplayPreferenceHTTP(t *testing.T) {
	const target = "/v1/replay/preference"
	creator := ref('c')
	if w := replayDo(replayHandler(&replayFake{fakeStore: &fakeStore{}}, ""), "GET", target, replayTestPrefsKey, nil, "X-Creator-Ref", creator); w.Code != 503 {
		t.Fatalf("without the preferences role: %d", w.Code)
	}
	f := &replayFake{fakeStore: &fakeStore{}, pref: replayPreference{Enabled: true, Version: 2}}
	h := replayHandler(f, replayTestPrefsKey)
	for _, key := range []string{"", testReadKey, testIngestKey} {
		if w := replayDo(h, "GET", target, key, nil, "X-Creator-Ref", creator); w.Code != 401 {
			t.Errorf("key %.8q: %d", key, w.Code)
		}
	}
	for _, c := range []struct {
		target  string
		body    []byte
		headers []string
	}{
		{target, nil, nil},
		{target, nil, []string{"X-Creator-Ref", creator, "X-Creator-Ref", creator}},
		{target, nil, []string{"X-Creator-Ref", strings.ToUpper(creator)}},
		{target, nil, []string{"X-Creator-Ref", creator[:63]}},
		{target + "?days=7", nil, []string{"X-Creator-Ref", creator}},
		{target, nil, []string{"X-Creator-Ref", creator, "X-Event-ID", hexOf('e', 32)}},
		{target, []byte(`{}`), []string{"X-Creator-Ref", creator}},
	} {
		if w := replayDo(h, "GET", c.target, replayTestPrefsKey, c.body, c.headers...); w.Code != 400 {
			t.Errorf("GET %s %v: %d", c.target, c.headers, w.Code)
		}
	}
	if f.calls != 0 {
		t.Fatal("invalid requests reached the store")
	}
	w := replayDo(h, "GET", target, replayTestPrefsKey, nil, "X-Creator-Ref", creator)
	if w.Code != 200 || f.arg != creator || !slices.Equal(replayKeys(t, w.Body.Bytes()), []string{"enabled", "version"}) ||
		strings.TrimSpace(w.Body.String()) != `{"enabled":true,"version":2}` || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("GET %d %s", w.Code, w.Body)
	}

	put := func(body []byte, ctype string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("PUT", target, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+replayTestPrefsKey)
		r.Header.Set("Content-Type", ctype)
		r.Header.Set("X-Creator-Ref", creator)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	f.calls = 0
	if w := put([]byte(`{"enabled":true,"version":1}`), "text/plain"); w.Code != 415 {
		t.Errorf("text/plain: %d", w.Code)
	}
	if w := put(bytes.Repeat([]byte(" "), replayPreferenceBytes+1), "application/json"); w.Code != 413 {
		t.Errorf("large preference: %d", w.Code)
	}
	if w := put([]byte(`{"enabled":true,"version":1,"product_analytics":false}`), "application/json"); w.Code != 400 || f.calls != 0 {
		t.Errorf("unknown member: %d", w.Code)
	}
	if w := put([]byte(`{"enabled":false,"version":1}`), "application/json; charset=utf-8"); w.Code != 200 ||
		f.want != (replayPreference{Enabled: false, Version: 1}) || f.arg != creator {
		t.Errorf("PUT %d %s %+v", w.Code, w.Body, f.want)
	}
	for err, code := range map[error]int{replayConflict("stale replay preference"): 409, errNotReady: 503, errors.New("boom"): 503} {
		f.err = err
		if w := put([]byte(`{"enabled":true,"version":1}`), "application/json"); w.Code != code || strings.Contains(w.Body.String(), "boom") {
			t.Errorf("%v: %d %s", err, w.Code, w.Body)
		}
	}
}

func TestReplayFramesHTTP(t *testing.T) {
	creator := ref('c')
	f := &replayFake{fakeStore: &fakeStore{}}
	h := replayHandler(f, replayTestPrefsKey)
	good := replayBatchJSON(replayTestSession, 1, replayFrameJSON(0, 0, "open"), replayFrameJSON(1, 40, "click", replayBoxJSON("save", 1, 2, 3, 4)))
	post := func(key string, body []byte, headers ...string) *httptest.ResponseRecorder {
		return replayDo(h, "POST", "/v1/replay", key, body, headers...)
	}
	if w := post(testReadKey, good, "X-Creator-Ref", creator); w.Code != 401 {
		t.Fatalf("read key: %d", w.Code)
	}
	if w := post(replayTestPrefsKey, good); w.Code != 400 {
		t.Fatalf("no creator: %d", w.Code)
	}
	w := post(replayTestPrefsKey, good, "X-Creator-Ref", creator)
	if w.Code != 204 || w.Body.Len() != 0 || f.arg != creator || f.batch.Session != replayTestSession || f.batch.Version != 1 ||
		len(f.batch.Frames) != 2 || f.batch.Frames[1].Boxes[0] != (replayBox{"save", 1, 2, 3, 4}) || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("POST %d %s %+v", w.Code, w.Body, f.batch)
	}
	f.calls = 0
	if w := post(replayTestPrefsKey, replayBatchJSON(replayTestSession, 1, `{"seq":0}`), "X-Creator-Ref", creator); w.Code != 400 || f.calls != 0 {
		t.Fatalf("invalid frame: %d", w.Code)
	}
	if w := post(replayTestPrefsKey, bytes.Repeat([]byte(" "), replayBatchBytes+1), "X-Creator-Ref", creator); w.Code != 413 {
		t.Fatalf("large batch: %d", w.Code)
	}
	for err, code := range map[error]int{errReplayDisabled: 403, errReplayQuota: 429, replayConflict("session closed"): 409, errNotReady: 503} {
		f.err = err
		if w := post(replayTestPrefsKey, good, "X-Creator-Ref", creator); w.Code != code {
			t.Errorf("%v: %d", err, w.Code)
		}
	}

	// 40 requests per creator per minute, counted before the body is read.
	f.err = nil
	h = replayHandler(f, replayTestPrefsKey)
	for i := range replayRatePerMinute {
		body := good
		if i == 0 {
			body = []byte(`{}`)
		}
		if w := post(replayTestPrefsKey, body, "X-Creator-Ref", creator); w.Code != 204 && w.Code != 400 {
			t.Fatalf("request %d: %d", i+1, w.Code)
		}
	}
	if w := post(replayTestPrefsKey, good, "X-Creator-Ref", creator); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("over the limit: %d", w.Code)
	}
	if w := post(replayTestPrefsKey, good, "X-Creator-Ref", ref('d')); w.Code != 204 {
		t.Fatalf("other creator: %d", w.Code)
	}
}

func TestReplayReadHTTP(t *testing.T) {
	session := replaySession{ID: replayTestSession, CreatorRef: ref('c'), StartedAt: testNow, DurationMS: 40, FrameCount: 2, Clicks: 1, Pages: []string{"commands"}}
	f := &replayFake{fakeStore: &fakeStore{}}
	h := replayHandler(f, replayTestPrefsKey)
	if w := replayDo(h, "GET", "/v1/replays", replayTestPrefsKey, nil); w.Code != 401 {
		t.Fatalf("preferences key read the list: %d", w.Code)
	}
	w := replayDo(h, "GET", "/v1/replays", testReadKey, nil)
	if w.Code != 200 || f.arg != "" || strings.TrimSpace(w.Body.String()) != `{"sessions":[],"truncated":false}` {
		t.Fatalf("empty list %d %s", w.Code, w.Body)
	}
	f.sessions, f.truncated = []replaySession{session}, true
	w = replayDo(h, "GET", "/v1/replays", testReadKey, nil, "X-Creator-Ref", ref('c'))
	var list struct {
		Sessions  []json.RawMessage `json:"sessions"`
		Truncated bool              `json:"truncated"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || f.arg != ref('c') || !list.Truncated || len(list.Sessions) != 1 {
		t.Fatalf("list %d %s", w.Code, w.Body)
	}
	sessionKeys := []string{"clicks", "creator_ref", "duration_ms", "errors", "frame_count", "id", "pages", "repeats", "started_at"}
	if got := replayKeys(t, list.Sessions[0]); !slices.Equal(got, sessionKeys) {
		t.Fatalf("session keys %v", got)
	}
	f.calls = 0
	for _, c := range []struct {
		target  string
		headers []string
	}{
		{"/v1/replays?limit=5", nil},
		{"/v1/replays", []string{"X-Creator-Ref", "Alice"}},
		{"/v1/replays", []string{"X-Creator-Ref", ref('c'), "X-Creator-Ref", ref('d')}},
		{"/v1/replays/" + strings.ToUpper(replayTestSession), nil},
		{"/v1/replays/" + replayTestSession, []string{"X-Creator-Ref", ref('c')}},
		{"/v1/replays/" + replayTestSession + "?frames=all", nil},
	} {
		if w := replayDo(h, "GET", c.target, testReadKey, nil, c.headers...); w.Code != 400 {
			t.Errorf("%s %v: %d", c.target, c.headers, w.Code)
		}
	}
	if f.calls != 0 {
		t.Fatal("invalid reads reached the store")
	}
	if w := replayDo(h, "GET", "/v1/replays/"+replayTestSession, testReadKey, nil); w.Code != 404 || f.arg != replayTestSession {
		t.Fatalf("missing detail %d", w.Code)
	}
	f.detail = &replayDetail{replaySession: session, Frames: []replayFrame{{Seq: 0, Page: "commands", Kind: "open", Width: 1, Height: 1, Boxes: []replayBox{}}}}
	w = replayDo(h, "GET", "/v1/replays/"+replayTestSession, testReadKey, nil)
	var detail map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || w.Code != 200 ||
		!slices.Equal(replayKeys(t, w.Body.Bytes()), append(slices.Clone(sessionKeys[:5]), "frames", "id", "pages", "repeats", "started_at")) ||
		string(detail["frames"]) != `[{"seq":0,"ms":0,"page":"commands","kind":"open","width":1,"height":1,"x":0,"y":0,"scroll":0,"boxes":[]}]` {
		t.Fatalf("detail %d %s", w.Code, w.Body)
	}
	if w := replayDo(h, "GET", "/v1/replays/"+replayTestSession+"/frames", testReadKey, nil); w.Code != 404 {
		t.Fatalf("nested path %d", w.Code)
	}
	f.err = errors.New("boom")
	if w := replayDo(h, "GET", "/v1/replays", testReadKey, nil); w.Code != 503 {
		t.Fatalf("store failure %d", w.Code)
	}

	// A backend without replay support refuses every route.
	plain := replayHandler(&fakeStore{}, replayTestPrefsKey)
	creator := []string{"X-Creator-Ref", ref('c')}
	for _, c := range []struct {
		method, target, key string
		body                []byte
		headers             []string
	}{
		{"GET", "/v1/replays", testReadKey, nil, creator},
		{"GET", "/v1/replays/" + replayTestSession, testReadKey, nil, nil},
		{"GET", "/v1/replay/preference", replayTestPrefsKey, nil, creator},
		{"PUT", "/v1/replay/preference", replayTestPrefsKey, []byte(`{"enabled":false,"version":0}`), creator},
		{"POST", "/v1/replay", replayTestPrefsKey, replayBatchJSON(replayTestSession, 1, replayFrameJSON(0, 0, "open")), creator},
	} {
		if w := replayDo(plain, c.method, c.target, c.key, c.body, c.headers...); w.Code != 503 {
			t.Errorf("%s %s: %d", c.method, c.target, w.Code)
		}
	}
}
