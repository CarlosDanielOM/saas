package functions

import (
	"bytes"
	"context"
	"testing"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

func TestJSONMarshalWrappersMatchWireBaseline(t *testing.T) {
	value := map[string]any{
		"html":    `<a href="x">&</a>`,
		"unicode": "ñ😀",
		"line":    "a\u2028b\u2029c",
		"literal": `x\u2028y\u2029z`,
	}
	want, err := wire.MarshalJSON(value)
	if err != nil {
		t.Fatalf("wire.MarshalJSON: %v", err)
	}
	wrappers := map[string]func(any) ([]byte, error){
		"chat":       chatMarshalJSONNoEscape,
		"moderation": moderationMarshalJSON,
		"twitch":     twitchEncodeJSONNoEscape,
	}
	for name, marshal := range wrappers {
		got, err := marshal(value)
		if err != nil {
			t.Fatalf("%s marshal: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s marshal = %q, want %q", name, got, want)
		}
	}
	if got := communityJSONStringify(value); got != string(want) {
		t.Fatalf("communityJSONStringify = %q, want %q", got, want)
	}
}

func TestSharedFieldAndDigitHelpers(t *testing.T) {
	source := map[string]any{
		"text": "ñ😀",
		"num":  12.5,
		"true": true,
		"nil":  nil,
	}
	if got := jsonFieldString(source, "text"); got != "ñ😀" {
		t.Fatalf("jsonFieldString text = %q", got)
	}
	if got := jsonFieldString(source, "num"); got != "12.5" {
		t.Fatalf("jsonFieldString num = %q", got)
	}
	if got := jsonFieldString(source, "true"); got != "true" {
		t.Fatalf("jsonFieldString bool = %q", got)
	}
	if got := jsonFieldString(source, "nil"); got != "" {
		t.Fatalf("jsonFieldString nil = %q", got)
	}
	if got := jsonFieldString(source, "missing"); got != "" {
		t.Fatalf("jsonFieldString missing = %q", got)
	}
	if got := jsonFieldString(nil, "text"); got != "" {
		t.Fatalf("jsonFieldString nil source = %q", got)
	}
	if !asciiDigits("0123456789") {
		t.Fatal("asciiDigits rejected digits")
	}
	for _, input := range []string{"", "12a", "１２３", " 1", "-1"} {
		if asciiDigits(input) {
			t.Fatalf("asciiDigits(%q) = true, want false", input)
		}
	}
	if twitchStringField(source, "text") != "ñ😀" || chatJSONFieldString(source, "num") != "12.5" {
		t.Fatal("field extraction wrappers diverged")
	}
	if twitchMessageField(map[string]any{"message": "hola ñ"}) != "hola ñ" {
		t.Fatal("twitchMessageField failed on multibyte text")
	}
}

func TestSharedRuneHelpersUseNativeUTF8(t *testing.T) {
	if got := RuneLength("ñ😀"); got != 2 {
		t.Fatalf("RuneLength = %d, want 2", got)
	}
	if got := communityRuneLen("ñ😀"); got != 2 {
		t.Fatalf("communityRuneLen = %d, want 2", got)
	}
	if got := communityTruncateRunes("ñ😀tail", 2); got != "ñ😀" {
		t.Fatalf("communityTruncateRunes = %q, want ñ😀", got)
	}
	if got := communityTruncateRunes("ñ😀", 0); got != "" {
		t.Fatalf("communityTruncateRunes zero max = %q", got)
	}
	if got := moderationRuneSlice("ñ😀tail", 2); got != "ñ😀" {
		t.Fatalf("moderationRuneSlice = %q, want ñ😀", got)
	}
	if got := moderationRuneSlice("ñ😀", -1); got != "ñ😀" {
		t.Fatalf("moderationRuneSlice negative max = %q", got)
	}
}

func TestSharedBaseURLAndStorageErrors(t *testing.T) {
	cases := []struct {
		name string
		env  *platform.Env
		want string
	}{
		{name: "internal", env: &platform.Env{Vars: platform.MapVars{"INTERNAL_API_URL": "http://internal"}}, want: "http://internal"},
		{name: "node production", env: &platform.Env{Vars: platform.MapVars{"NODE_ENV": "production"}}, want: "http://dima-server:3000"},
		{name: "environment production", env: &platform.Env{Vars: platform.MapVars{"ENVIRONMENT": "production"}}, want: chatMediaPublicAPIBase},
		{name: "local", env: &platform.Env{Vars: platform.MapVars{}}, want: "http://localhost:3000"},
	}
	for _, tc := range cases {
		if got := internalAPIBase(tc.env); got != tc.want {
			t.Fatalf("%s internalAPIBase = %q, want %q", tc.name, got, tc.want)
		}
	}
	if _, err := openMongoDatabase(context.Background(), nil, "caller", "adapter unavailable", "database unavailable"); err == nil || err.Error() != "adapter unavailable" {
		t.Fatalf("openMongoDatabase error = %v", err)
	}
	if _, err := openCacheClient(context.Background(), nil, "caller", "adapter unavailable", "client unavailable"); err == nil || err.Error() != "adapter unavailable" {
		t.Fatalf("openCacheClient error = %v", err)
	}
}
