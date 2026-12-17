package widgets

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/wire"
)

func TestJSJSONStringAndTruncateRunes(t *testing.T) {
	original := "ñandú 😀 \"quoted\" \\ line\n\ttab\x01</script>/"
	encodedBytes, err := wire.MarshalJSON(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	encoded := string(encodedBytes)
	if !strings.HasPrefix(encoded, `"`) || !strings.HasSuffix(encoded, `"`) {
		t.Fatalf("not quoted: %q", encoded)
	}
	if !strings.Contains(encoded, "ñandú 😀") {
		t.Fatalf("multibyte text was not preserved literally: %q", encoded)
	}
	if !strings.Contains(encoded, `\"quoted\"`) || !strings.Contains(encoded, `\\`) || !strings.Contains(encoded, `\n`) || !strings.Contains(encoded, `\t`) {
		t.Fatalf("escapes missing: %q", encoded)
	}
	if !strings.Contains(encoded, `\u0001`) {
		t.Fatalf("control escape missing: %q", encoded)
	}
	if !strings.Contains(encoded, "</script>/") {
		t.Fatalf("slash or angle brackets escaped: %q", encoded)
	}
	var decoded string
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil {
		t.Fatalf("encoded JSON invalid: %v (%q)", err, encoded)
	}
	if decoded != original {
		t.Fatalf("round trip = %q want %q", decoded, original)
	}
	lowerBytes, err := wire.MarshalJSON("\x1f")
	if err != nil {
		t.Fatalf("marshal control: %v", err)
	}
	if lower := string(lowerBytes); !strings.Contains(lower, `\u001f`) {
		t.Fatalf("lowercase control escape = %q", lower)
	}
	if got := doc.LimitRunes("ñ😀abc", 2); got != "ñ😀" {
		t.Fatalf("LimitRunes = %q", got)
	}
	if got := doc.LimitRunes("ñ😀café-1234", 8); got != "ñ😀café-1" {
		t.Fatalf("LimitRunes prefix = %q", got)
	}
	if got := doc.LimitRunes("abc", 10); got != "abc" {
		t.Fatalf("short LimitRunes = %q", got)
	}
}

type fakeSignalOps struct {
	counts       map[string]int64
	expires      map[string]int
	seen         map[string]int
	seenResult   bool
	failCount    bool
	failCountKey string
	failSeen     bool
	failPublish  bool
	published    [][]byte
	topics       []string
}

func newFakeSignalOps() *fakeSignalOps {
	return &fakeSignalOps{
		counts:     map[string]int64{},
		expires:    map[string]int{},
		seen:       map[string]int{},
		seenResult: true,
	}
}

func (o *fakeSignalOps) CountWithExpiry(ctx context.Context, key string, seconds int) (int64, error) {
	if o.failCount || (o.failCountKey != "" && o.failCountKey == key) {
		return 0, context.DeadlineExceeded
	}
	o.counts[key]++
	o.expires[key] = seconds
	return o.counts[key], nil
}

func (o *fakeSignalOps) SetSeen(ctx context.Context, key string, ttlSeconds int) (bool, error) {
	if o.failSeen {
		return false, context.DeadlineExceeded
	}
	if _, exists := o.seen[key]; exists {
		return false, nil
	}
	o.seen[key] = ttlSeconds
	return o.seenResult, nil
}

func (o *fakeSignalOps) PublishJSON(ctx context.Context, topic string, payload []byte) error {
	if o.failPublish {
		return context.DeadlineExceeded
	}
	o.topics = append(o.topics, topic)
	o.published = append(o.published, append([]byte{}, payload...))
	return nil
}

func testSignal(name, value string) Signal {
	now := int64(1234)
	return BuildSignal(BuildSignalInput{
		Name:   name,
		Value:  value,
		Source: SignalSource{Kind: "command", Name: "feed"},
		ID:     "sig-1",
		At:     &now,
	})
}

func TestSignalRateLimitAndDedupe(t *testing.T) {
	ops := newFakeSignalOps()
	now := int64(99999)
	publish := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return ops, nil },
		now:   func() int64 { return now },
	})
	sent, limited := 0, 0
	for index := 0; index < 32; index++ {
		result := publish(context.Background(), "1", testSignal("feed", "pizza"), "")
		switch result {
		case "sent":
			sent++
		case "limited":
			limited++
		default:
			t.Fatalf("unexpected result %q", result)
		}
	}
	if sent != 30 || limited != 2 {
		t.Fatalf("sent=%d limited=%d", sent, limited)
	}
	if ops.counts[SIGNAL_RATE_KEY_PREFIX+"1"] != 32 {
		t.Fatalf("rate count = %d", ops.counts[SIGNAL_RATE_KEY_PREFIX+"1"])
	}
	if ops.expires[SIGNAL_RATE_KEY_PREFIX+"1"] != SIGNAL_WINDOW_SECONDS {
		t.Fatalf("rate expiry = %d", ops.expires[SIGNAL_RATE_KEY_PREFIX+"1"])
	}
	if ops.counts[SIGNAL_SKIP_KEY_PREFIX+"1"] != 2 || ops.expires[SIGNAL_SKIP_KEY_PREFIX+"1"] != SIGNAL_SKIPPED_SECONDS {
		t.Fatalf("skipped counts=%d expiry=%d", ops.counts[SIGNAL_SKIP_KEY_PREFIX+"1"], ops.expires[SIGNAL_SKIP_KEY_PREFIX+"1"])
	}
	if result := publish(context.Background(), "2", testSignal("feed", "pizza"), ""); result != "sent" {
		t.Fatalf("other channel result = %q", result)
	}
	if len(ops.published) != 31 {
		t.Fatalf("published count = %d", len(ops.published))
	}

	dupOps := newFakeSignalOps()
	dupPublish := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return dupOps, nil },
		now:   func() int64 { return now },
	})
	if result := dupPublish(context.Background(), "1", testSignal("feed", "x"), "signal:v1:abc"); result != "sent" {
		t.Fatalf("first = %q", result)
	}
	if result := dupPublish(context.Background(), "1", testSignal("feed", "x"), "signal:v1:abc"); result != "duplicate" {
		t.Fatalf("second = %q", result)
	}
	if dupOps.seen[SIGNAL_SEEN_KEY_PREFIX+"signal:v1:abc"] != SIGNAL_SEEN_SECONDS {
		t.Fatalf("seen ttl = %d", dupOps.seen[SIGNAL_SEEN_KEY_PREFIX+"signal:v1:abc"])
	}
}

func TestSignalPublisherFailuresAndPayload(t *testing.T) {
	raw := []byte(`{"channel":"9","type":"signal","data":{"id":"id","name":"feed","value":"<b> ñ😀","json":null,"args":["<b>","ñ😀"],"at":1,"user":null,"source":{"kind":"command","name":"feed"},"target":"Cámara 1"},"timestamp":555}`)
	ops := newFakeSignalOps()
	now := int64(555)
	publish := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return ops, nil },
		now:   func() int64 { return now },
	})
	at := int64(1)
	target := "Cámara 1"
	signal := BuildSignal(BuildSignalInput{
		Name:   "feed",
		Value:  "<b> ñ😀",
		Source: SignalSource{Kind: "command", Name: "feed"},
		Target: &target,
		ID:     "id",
		At:     &at,
	})
	if result := publish(context.Background(), "9", signal, ""); result != "sent" {
		t.Fatalf("result = %q", result)
	}
	if len(ops.topics) != 1 || ops.topics[0] != WIDGET_FEED_CHANNEL {
		t.Fatalf("topics = %v", ops.topics)
	}
	payload := string(ops.published[0])
	if payload != string(raw) {
		t.Fatalf("payload = %s\nwant    = %s", payload, raw)
	}
	if strings.Contains(payload, `\u003c`) || strings.Contains(payload, `\u00f1`) {
		t.Fatalf("payload escaped UTF-8/HTML: %s", payload)
	}

	if result := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return nil, context.DeadlineExceeded },
	})(context.Background(), "1", signal, ""); result != "failed" {
		t.Fatalf("redis acquire result = %q", result)
	}
	failCount := newFakeSignalOps()
	failCount.failCount = true
	if result := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return failCount, nil },
	})(context.Background(), "1", signal, ""); result != "failed" {
		t.Fatalf("count failure result = %q", result)
	}
	failSeen := newFakeSignalOps()
	failSeen.failSeen = true
	if result := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return failSeen, nil },
	})(context.Background(), "1", signal, "signal:v1:x"); result != "failed" {
		t.Fatalf("seen failure result = %q", result)
	}
	failSkip := newFakeSignalOps()
	failSkip.counts[SIGNAL_RATE_KEY_PREFIX+"1"] = 100
	failSkip.failCountKey = SIGNAL_SKIP_KEY_PREFIX + "1"
	if result := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return failSkip, nil },
	})(context.Background(), "1", signal, ""); result != "failed" {
		t.Fatalf("skipped counter failure result = %q", result)
	}
	failPublish := newFakeSignalOps()
	failPublish.failPublish = true
	if result := createSignalPublisher(signalPublisherDeps{
		redis: func(context.Context) (signalOps, error) { return failPublish, nil },
	})(context.Background(), "1", signal, ""); result != "failed" {
		t.Fatalf("publish failure result = %q", result)
	}
}

func TestSignalJSONErrorsAndUser(t *testing.T) {
	cases := []struct {
		input string
		kind  string
	}{
		{"42", "number"},
		{"-1.5", "number"},
		{"true", "bool"},
		{"false", "bool"},
		{"[1,2]", "array"},
		{`{"a":1}`, "object"},
		{"pizza", "nil"},
		{"NaN", "nil"},
		{"1e999", "nil"},
		{"null", "nil"},
		{`"text"`, "nil"},
		{"", "nil"},
	}
	for _, testCase := range cases {
		value := SignalJSON(testCase.input)
		kind := "nil"
		switch value.(type) {
		case float64:
			kind = "number"
		case bool:
			kind = "bool"
		case []any:
			kind = "array"
		case map[string]any:
			kind = "object"
		}
		if kind != testCase.kind {
			t.Fatalf("SignalJSON(%q) kind=%s value=%#v want %s", testCase.input, kind, value, testCase.kind)
		}
	}
	if errors := SignalError("Feed", "", nil); errors != "invalid_widget_signal_name" {
		t.Fatalf("uppercase name = %q", errors)
	}
	if errors := SignalError(strings.Repeat("a", 41), "", nil); errors != "invalid_widget_signal_name" {
		t.Fatalf("long name = %q", errors)
	}
	if errors := SignalError("feed", strings.Repeat("é", 501), nil); errors != "widget_signal_too_long" {
		t.Fatalf("long value = %q", errors)
	}
	if errors := SignalError("feed", strings.Repeat("é", 500), nil); errors != "" {
		t.Fatalf("500 multibyte runes rejected: %q", errors)
	}
	blankTarget := " "
	if errors := SignalError("feed", "", &blankTarget); errors != "invalid_widget_signal_target" {
		t.Fatalf("blank target = %q", errors)
	}
	longTarget := strings.Repeat("ñ", 81)
	if errors := SignalError("feed", "", &longTarget); errors != "invalid_widget_signal_target" {
		t.Fatalf("long target = %q", errors)
	}
	target80 := strings.Repeat("ñ", 80)
	if errors := SignalError("feed", "", &target80); errors != "" {
		t.Fatalf("80 rune target rejected: %q", errors)
	}

	if user := SignalUserFromActor("123", SignalActor{UserID: "123", DisplayName: "Streamer"}); user != nil {
		t.Fatalf("anonymous channel actor = %+v", user)
	}
	empty := SignalUserFromActor("123", SignalActor{UserID: "", DisplayName: "Nobody"})
	if empty != nil {
		t.Fatalf("empty actor = %+v", empty)
	}
	eventUser := SignalUserFromActor("123", SignalActor{UserID: "77", DisplayName: "Luna"})
	if eventUser == nil || eventUser.ID != "77" || eventUser.Login != "luna" || eventUser.Name != "Luna" ||
		eventUser.Roles.Broadcaster || eventUser.Roles.Moderator || eventUser.Roles.VIP || eventUser.Roles.Subscriber {
		t.Fatalf("event user = %+v", eventUser)
	}
	chatUser := SignalUserFromActor("123", SignalActor{
		UserID: "42", DisplayName: "Ada", HasChat: true, ChatLogin: "ada", BadgeSetIDs: []string{"moderator", "subscriber"},
	})
	if chatUser == nil || chatUser.Roles.Broadcaster || !chatUser.Roles.Moderator || chatUser.Roles.VIP || !chatUser.Roles.Subscriber {
		t.Fatalf("chat user roles = %+v", chatUser.Roles)
	}
	broadcasterUser := SignalUserFromActor("123", SignalActor{
		UserID: "123", DisplayName: "Streamer", HasChat: true, ChatLogin: "streamer", BadgeSetIDs: []string{"lead_moderator", "vip", "founder"},
	})
	if broadcasterUser == nil || !broadcasterUser.Roles.Broadcaster || !broadcasterUser.Roles.Moderator || !broadcasterUser.Roles.VIP || !broadcasterUser.Roles.Subscriber {
		t.Fatalf("broadcaster roles = %+v", broadcasterUser.Roles)
	}

	value := "  pizza ñandú 😀  "
	target := "Chat box"
	at := int64(7)
	built := BuildSignal(BuildSignalInput{
		Name:   "feed",
		Value:  value,
		User:   chatUser,
		Source: SignalSource{Kind: "keyword", Name: "Hello_kw"},
		Target: &target,
		ID:     "fixed",
		At:     &at,
	})
	if built.Value != "pizza ñandú 😀" || built.ID != "fixed" || built.At != 7 || built.JSON != nil {
		t.Fatalf("built = %+v", built)
	}
	if !equalStrings(built.Args, []string{"pizza", "ñandú", "😀"}) {
		t.Fatalf("args = %v", built.Args)
	}
	if built.Target == nil || *built.Target != target || built.Source.Kind != "keyword" {
		t.Fatalf("built target/source = %+v", built)
	}
}

func TestSignalHelpersWithoutEnvironment(t *testing.T) {
	if result := PublishSignal(context.Background(), nil, "1", testSignal("feed", "x"), ""); result != "failed" {
		t.Fatalf("nil env publish = %q", result)
	}
	CountSkippedSignal(context.Background(), nil, "1")
	if count := SkippedSignals(context.Background(), nil, "1"); count != 0 {
		t.Fatalf("nil env skipped count = %d", count)
	}
	if !strings.Contains(signalCountScript, "INCR") || !strings.Contains(signalCountScript, "TTL") || !strings.Contains(signalCountScript, "EXPIRE") {
		t.Fatalf("count script = %q", signalCountScript)
	}
	_ = time.Second
}
