package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

func hexOf(c byte, n int) string { return strings.Repeat(string(c), n) }

func ref(c byte) string { return hexOf(c, 64) }

func eid(i int) string { return fmt.Sprintf("%032x", i) }

func ts(d time.Duration) string { return testNow.Add(d).Format(time.RFC3339Nano) }

func body(events ...string) []byte {
	return []byte(`{"events":[` + strings.Join(events, ",") + `]}`)
}

func visitJSON(i int, extra string) string {
	return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"visit","anon_ref":%q,"source":"direct"%s}`,
		eid(i), ts(-time.Hour), ref('a'), extra)
}

func TestParseValidEvents(t *testing.T) {
	b := body(
		visitJSON(1, `,"campaign":"día-del-streamer"`),
		fmt.Sprintf(`{"event_id":%q,"occurred_at":"2026-12-13T06:00:00-06:00","type":"signup","creator_ref":%q,"anon_ref":%q}`, eid(2), ref('c'), ref('a')),
		fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"link","anon_ref":%q,"creator_ref":%q}`, eid(3), ts(0), ref('b'), ref('c')),
		fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"module_used","platform":"kick","channel_ref":%q,"scope":"ecosystem","module":"tts","creator_ref":%q,"stream_ref":%q,"count":25}`, eid(4), ts(4*time.Minute), ref('d'), ref('c'), ref('e')),
		fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"module_used","platform":"twitch","channel_ref":%q,"scope":"authorized","module":"commands"}`, eid(5), ts(-89*24*time.Hour), ref('d')),
	)
	evs, err := parseEvents(b, testNow)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(evs) != 5 {
		t.Fatalf("got %d events", len(evs))
	}
	if evs[0].Campaign != "día-del-streamer" || evs[0].Source != "direct" || evs[0].Count != 0 {
		t.Errorf("visit parsed wrong: %+v", evs[0])
	}
	if !evs[1].OccurredAt.Equal(testNow) || evs[1].OccurredAt.Location() != time.UTC {
		t.Errorf("offset not normalized to UTC: %v", evs[1].OccurredAt)
	}
	if !evs[1].linksIdentity() || !evs[2].linksIdentity() || evs[0].linksIdentity() || evs[3].linksIdentity() {
		t.Error("linksIdentity wrong")
	}
	if evs[3].Count != 25 || evs[4].Count != 1 {
		t.Errorf("counts: got %d and %d, want 25 and 1", evs[3].Count, evs[4].Count)
	}
	signupNoAnon := body(fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"signup","creator_ref":%q}`, eid(9), ts(0), ref('c')))
	evs, err = parseEvents(signupNoAnon, testNow)
	if err != nil || evs[0].linksIdentity() {
		t.Fatalf("signup without anon_ref: %v", err)
	}
}

func TestParseRejects(t *testing.T) {
	mod := func(extra string) string {
		return fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"module_used","platform":"twitch","channel_ref":%q,"scope":"authorized","module":"alerts"%s}`,
			eid(7), ts(0), ref('d'), extra)
	}
	many := make([]string, 101)
	for i := range many {
		many[i] = visitJSON(i, "")
	}
	cases := map[string][]byte{
		"empty body":              nil,
		"not object":              []byte(`[]`),
		"empty object":            []byte(`{}`),
		"empty events":            body(),
		"events null":             []byte(`{"events":null}`),
		"extra top-level key":     []byte(`{"events":[` + visitJSON(1, "") + `],"x":1}`),
		"duplicate events key":    []byte(`{"events":[],"events":[` + visitJSON(1, "") + `]}`),
		"uppercase top key":       []byte(`{"Events":[` + visitJSON(1, "") + `]}`),
		"trailing data":           append(body(visitJSON(1, "")), []byte(` {}`)...),
		"trailing garbage":        append(body(visitJSON(1, "")), 'x'),
		"truncated":               body(visitJSON(1, ""))[:40],
		"invalid utf8":            []byte("{\"events\":[" + visitJSON(1, ",\"campaign\":\"a\xffb\"") + "]}"),
		"bom":                     append([]byte("\xef\xbb\xbf"), body(visitJSON(1, ""))...),
		"too many events":         body(many...),
		"event not object":        body(`"x"`),
		"unknown field":           body(visitJSON(1, `,"url":"https://example.com"`)),
		"case-folded field":       body(visitJSON(1, `,"Campaign":"x"`)),
		"duplicate field":         body(visitJSON(1, `,"source":"direct"`)),
		"null value":              body(visitJSON(1, `,"campaign":null`)),
		"number value":            body(visitJSON(1, `,"campaign":5`)),
		"nested value":            body(visitJSON(1, `,"campaign":{"a":"b"}`)),
		"bool value":              body(visitJSON(1, `,"campaign":true`)),
		"field for other type":    body(visitJSON(1, `,"module":"tts"`)),
		"count on visit":          body(visitJSON(1, `,"count":2`)),
		"missing source":          body(fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"visit","anon_ref":%q}`, eid(1), ts(0), ref('a'))),
		"missing event_id":        body(fmt.Sprintf(`{"occurred_at":%q,"type":"visit","anon_ref":%q,"source":"direct"}`, ts(0), ref('a'))),
		"missing type":            body(fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"anon_ref":%q,"source":"direct"}`, eid(1), ts(0), ref('a'))),
		"unknown type":            body(fmt.Sprintf(`{"event_id":%q,"occurred_at":%q,"type":"pageview","anon_ref":%q,"source":"direct"}`, eid(1), ts(0), ref('a'))),
		"uppercase event_id":      body(strings.Replace(visitJSON(1, ""), eid(1), strings.ToUpper("abcdef")+eid(1)[6:], 1)),
		"short event_id":          body(strings.Replace(visitJSON(1, ""), eid(1), eid(1)[1:], 1)),
		"uppercase ref":           body(strings.Replace(visitJSON(1, ""), ref('a'), hexOf('A', 64), 1)),
		"short ref":               body(strings.Replace(visitJSON(1, ""), ref('a'), hexOf('a', 63), 1)),
		"non-hex ref":             body(strings.Replace(visitJSON(1, ""), ref('a'), hexOf('g', 64), 1)),
		"unknown source":          body(strings.Replace(visitJSON(1, ""), `"direct"`, `"https://t.co/x"`, 1)),
		"unknown platform":        body(strings.Replace(mod(""), `"twitch"`, `"youtube"`, 1)),
		"unknown scope":           body(strings.Replace(mod(""), `"authorized"`, `"all"`, 1)),
		"unknown module":          body(strings.Replace(mod(""), `"alerts"`, `"payments"`, 1)),
		"count zero":              body(mod(`,"count":0`)),
		"count too big":           body(mod(`,"count":1000001`)),
		"count negative":          body(mod(`,"count":-1`)),
		"count fraction":          body(mod(`,"count":1.5`)),
		"count exponent":          body(mod(`,"count":1e3`)),
		"count leading zero":      body(mod(`,"count":01`)),
		"count string":            body(mod(`,"count":"5"`)),
		"count null":              body(mod(`,"count":null`)),
		"timestamp no zone":       body(strings.Replace(visitJSON(1, ""), ts(-time.Hour), "2026-12-13T11:00:00", 1)),
		"timestamp date only":     body(strings.Replace(visitJSON(1, ""), ts(-time.Hour), "2026-12-13", 1)),
		"timestamp lowercase t":   body(strings.Replace(visitJSON(1, ""), ts(-time.Hour), "2026-12-13t11:00:00Z", 1)),
		"timestamp space":         body(strings.Replace(visitJSON(1, ""), ts(-time.Hour), "2026-12-13 11:00:00Z", 1)),
		"timestamp bad month":     body(strings.Replace(visitJSON(1, ""), ts(-time.Hour), "2026-13-13T11:00:00Z", 1)),
		"timestamp unix":          body(strings.Replace(visitJSON(1, ""), `"`+ts(-time.Hour)+`"`, "1765627200", 1)),
		"timestamp too old":       body(strings.Replace(visitJSON(1, ""), ts(-time.Hour), ts(-1830*24*time.Hour), 1)),
		"timestamp future":        body(strings.Replace(visitJSON(1, ""), ts(-time.Hour), ts(6*time.Minute), 1)),
		"campaign url":            body(visitJSON(1, `,"campaign":"https://evil.example/x"`)),
		"campaign space":          body(visitJSON(1, `,"campaign":"black friday"`)),
		"campaign uppercase":      body(visitJSON(1, `,"campaign":"BlackFriday"`)),
		"campaign empty":          body(visitJSON(1, `,"campaign":""`)),
		"campaign leading dash":   body(visitJSON(1, `,"campaign":"-promo"`)),
		"campaign trailing dash":  body(visitJSON(1, `,"campaign":"promo-"`)),
		"campaign double dash":    body(visitJSON(1, `,"campaign":"pro--mo"`)),
		"campaign too long":       body(visitJSON(1, `,"campaign":"`+strings.Repeat("a", 65)+`"`)),
		"campaign lone surrogate": body(visitJSON(1, `,"campaign":"promo\ud800"`)),
		"campaign replacement":    body(visitJSON(1, `,"campaign":"promo�"`)),
		"campaign nul escape":     body(visitJSON(1, `,"campaign":"pro\u0000mo"`)),
		"campaign newline escape": body(visitJSON(1, `,"campaign":"pro\nmo"`)),
		"campaign raw control":    body(visitJSON(1, ",\"campaign\":\"pro\x01mo\"")),
		"campaign zwj":            body(visitJSON(1, `,"campaign":"pro‍mo"`)),
		"campaign bidi override":  body(visitJSON(1, `,"campaign":"pro‮mo"`)),
		"campaign emoji":          body(visitJSON(1, `,"campaign":"promo😀"`)),
		"campaign variation sel":  body(visitJSON(1, `,"campaign":"promo️"`)),
		"campaign leading mark":   body(visitJSON(1, `,"campaign":"́promo"`)),
		"campaign zalgo":          body(visitJSON(1, `,"campaign":"á̂̃̄"`)),
		"campaign email":          body(visitJSON(1, `,"campaign":"a@b"`)),
		"campaign dot":            body(visitJSON(1, `,"campaign":"a.b"`)),
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			evs, err := parseEvents(b, testNow)
			if err == nil {
				t.Fatalf("accepted invalid input (%d events)", len(evs))
			}
			if _, ok := err.(*validationError); !ok {
				t.Fatalf("error type %T, want *validationError", err)
			}
		})
	}
}

func TestErrorsDoNotEchoValues(t *testing.T) {
	secret := "zzsecretzz"
	for _, b := range [][]byte{
		body(visitJSON(1, `,"`+secret+`":"x"`)),
		body(visitJSON(1, `,"campaign":"`+secret+` x"`)),
		body(strings.Replace(visitJSON(1, ""), `"direct"`, `"`+secret+`"`, 1)),
	} {
		_, err := parseEvents(b, testNow)
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Fatalf("error %v echoes the submitted value", err)
		}
	}
}

func TestValidCampaign(t *testing.T) {
	for _, s := range []string{"black-friday", "promo_2026", "día-del-streamer", "配信", "हिन्दी", "ñ", "a", "x1-y2_z3", strings.Repeat("é", 64)} {
		if !validCampaign(s) {
			t.Errorf("rejected %q", s)
		}
	}
	for _, s := range []string{"", "Ñ", "a b", "a/b", "a:b", "a?b", "_a", "a_", "a__b", "a­b", "a​b", "a�", "́", "a͏b", strings.Repeat("é", 65)} {
		if validCampaign(s) {
			t.Errorf("accepted %q", s)
		}
	}
}

func TestFingerprint(t *testing.T) {
	a, err := parseEvents(body(fmt.Sprintf(`{"event_id":%q,"occurred_at":"2026-12-13T12:00:00Z","type":"module_used","platform":"twitch","channel_ref":%q,"scope":"authorized","module":"ai"}`, eid(1), ref('d'))), testNow)
	if err != nil {
		t.Fatal(err)
	}
	b, err := parseEvents(body(fmt.Sprintf(`{"module":"ai","scope":"authorized","channel_ref":%q,"platform":"twitch","type":"module_used","occurred_at":"2026-12-13T06:00:00.000-06:00","event_id":%q,"count":1}`, ref('d'), eid(1))), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if a[0].fingerprint != b[0].fingerprint {
		t.Error("same event (field order, offset, default count) must have the same fingerprint")
	}
	c, err := parseEvents(body(fmt.Sprintf(`{"event_id":%q,"occurred_at":"2026-12-13T12:00:00Z","type":"module_used","platform":"twitch","channel_ref":%q,"scope":"authorized","module":"ai","count":2}`, eid(1), ref('d'))), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if a[0].fingerprint == c[0].fingerprint {
		t.Error("different count must change the fingerprint")
	}
}

func TestMaxEventsAndSize(t *testing.T) {
	evs := make([]string, maxEvents)
	for i := range evs {
		evs[i] = visitJSON(i, "")
	}
	b := body(evs...)
	if len(b) > maxBodyBytes {
		t.Fatalf("100 visit events (%d bytes) must fit in the body limit", len(b))
	}
	got, err := parseEvents(b, testNow)
	if err != nil || len(got) != maxEvents {
		t.Fatalf("100 events: %v", err)
	}
}
