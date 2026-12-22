package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestDiagnosticIsOffByDefault(t *testing.T) {
	for _, channel := range []string{"", "42x"} {
		l := newLab(t, map[string]string{"DIMAFX_DIAGNOSTIC_CHANNEL_ID": channel})
		expect(t, "trace", l.request("POST", "/v1/diagnostic", l.viewer(nil), "{}"), 404)
		expect(t, "file", l.request("GET", "/diagnostic/probe.js", "", nil), 404)
	}
}

func TestDiagnosticTraceHoldsOnlyKnownNames(t *testing.T) {
	l := newLab(t, map[string]string{"DIMAFX_DIAGNOSTIC_CHANNEL_ID": " 42 "})
	event := fields{"event": "host.bits", "ms": 14, "seq": 1, "info": fields{"didConfirm": false, "delay": 7}}
	send := func(changes fields, token string) int {
		return l.request("POST", "/v1/diagnostic", token, with(fields{"run": "d1a2a3a4a5a6", "batch": []any{event}}, changes)).Code
	}
	lines := captureLog(t)
	if got := send(fields{"unknown": "private"}, l.viewer(fields{"role": "broadcaster"})); got != 204 {
		t.Fatal(got)
	}
	want := fmt.Sprintf(`DimaFX diagnostic D1 {"at":"%s","run":"d1a2a3a4a5a6","linked":true,"broadcaster":true,"trace":[{"seq":1,"ms":14,"event":"host.bits","info":{"delay":7,"didConfirm":false}}]}`+"\n",
		l.clock.UTC().Format("2006-01-02T15:04:05.000Z"))
	if lines.String() != want {
		t.Fatalf("logged %s", lines)
	}
	lines.Reset()
	change := func(changes fields) fields { return fields{"batch": []any{event, with(event, changes)}} }
	for name, bad := range map[string]fields{
		"run": {"run": "unsafe"}, "no run": {"run": absent}, "empty": {"batch": []any{}}, "13 events": {"batch": strings.Split(strings.Repeat("x", 13), "")}, "not a list": {"batch": "x"},
		"event": change(fields{"event": "private"}), "text": change(fields{"info": fields{"token": "private"}}), "flag as text": change(fields{"info": fields{"didConfirm": "private"}}),
		"limit as flag": change(fields{"info": fields{"delay": true}}), "negative": change(fields{"info": fields{"delay": -1}}), "too big": change(fields{"info": fields{"delay": 3600001}}),
		"fraction": change(fields{"ms": 1.5}), "seq 0": change(fields{"seq": 0}), "no info": change(fields{"info": nil}), "9 KB": {"unknown": strings.Repeat("x", 9000)},
	} {
		if got := send(bad, l.viewer(nil)); got != 400 {
			t.Errorf("%s: %d", name, got)
		}
	}
	if lines.Len() != 0 {
		t.Fatalf("logged %s", lines)
	}
	for name, test := range map[string]struct {
		token string
		want  int
	}{"no token": {"bad", 401}, "other channel": {l.viewer(fields{"channel_id": "43"}), 403}, "logged out": {l.viewer(fields{"opaque_user_id": "A1"}), 403}} {
		if got := send(nil, test.token); got != test.want {
			t.Errorf("%s: %d", name, got)
		}
	}
}

func TestDiagnosticLimits(t *testing.T) {
	l := newLab(t, map[string]string{"DIMAFX_DIAGNOSTIC_CHANNEL_ID": "42"})
	now := time.Now()
	allowed := func(viewer string, at time.Time) (count int) {
		for range 100 {
			if l.diagnostic.allow(viewer, at) {
				count++
			}
		}
		return
	}
	for i, want := range []int{90, 90, 90, 30, 0} {
		if got := allowed(fmt.Sprint("U", i), now); got != want {
			t.Errorf("viewer %d: %d batches, want %d", i, got, want)
		}
	}
	if got := allowed("U0", now.Add(time.Minute)); got != 90 {
		t.Errorf("next minute: %d", got)
	}
}
