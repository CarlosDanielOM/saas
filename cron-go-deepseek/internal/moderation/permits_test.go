package moderation

import (
	"context"
	"errors"
	"testing"
)

func TestParsePermitArgsMatchesJavaScriptBounds(t *testing.T) {
	const (
		durationRange = "Duration must be between 1 and 600 seconds."
		numberRange   = "Duration must be a number between 1 and 600 seconds."
	)
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "zero duration", args: []string{"0"}, want: durationRange},
		{name: "above maximum", args: []string{"601"}, want: durationRange},
		{name: "overflow duration", args: []string{"999999999999999999999999999"}, want: durationRange},
		{name: "user zero duration", args: []string{"someuser", "0"}, want: numberRange},
		{name: "user above maximum", args: []string{"someuser", "9999"}, want: numberRange},
		{name: "user overflow duration", args: []string{"someuser", "999999999999999999999999999"}, want: numberRange},
		{name: "duration first", args: []string{"120", "someuser"}, want: permitUsage},
		{name: "too many arguments", args: []string{"a", "b", "c"}, want: permitUsage},
		{name: "invalid login", args: []string{"not a user"}, want: permitUsage},
		{name: "punctuation login", args: []string{"!!!"}, want: permitUsage},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, msg := ParsePermitArgs(tc.args); msg != tc.want {
				t.Fatalf("ParsePermitArgs(%v) message = %q, want %q", tc.args, msg, tc.want)
			}
		})
	}
}

func TestParsePermitArgsNormalizesUTF8Whitespace(t *testing.T) {
	target, msg := ParsePermitArgs([]string{"\ufeff @Some_User "})
	if msg != "" || !target.HasLogin || target.Login != "some_user" || target.Seconds != PermitDefaultSeconds {
		t.Fatalf("trimmed permit = %+v msg=%q", target, msg)
	}
	if _, msg := ParsePermitArgs([]string{"@José"}); msg != permitUsage {
		t.Fatalf("non-Twitch login accepted: %q", msg)
	}
}

func TestHasActivePermitChecksTargetsAndPresence(t *testing.T) {
	ctx := context.Background()
	if _, err := HasActivePermit(ctx, nil, "ch", "viewer"); err == nil {
		t.Fatal("missing cache must fail")
	}
	cache := newFakeRedis()
	active, err := HasActivePermit(ctx, cache, "ch-é", "viewer")
	if err != nil || active {
		t.Fatalf("empty permits = %v, %v", active, err)
	}
	cache.values[PermitUserKey("ch-é", "viewer")] = ""
	active, err = HasActivePermit(ctx, cache, "ch-é", "viewer")
	if err != nil || !active {
		t.Fatalf("present empty user permit = %v, %v", active, err)
	}
	cache = newFakeRedis()
	cache.values[PermitChannelKey("ch-é")] = "future"
	active, err = HasActivePermit(ctx, cache, "ch-é", "other")
	if err != nil || !active {
		t.Fatalf("channel permit = %v, %v", active, err)
	}
	cache.getErr = errors.New("redis down")
	if _, err := HasActivePermit(ctx, cache, "ch-é", "viewer"); err == nil {
		t.Fatal("cache read error was swallowed")
	}
}

func TestGrantPermitRequiresCache(t *testing.T) {
	if err := GrantPermit(context.Background(), nil, "ch", 60, "", permitTestNow()); err == nil {
		t.Fatal("missing cache must fail")
	}
}
