package ast

import (
	"reflect"
	"testing"
)

func TestTokenizerHyphenRules(t *testing.T) {
	cases := []struct {
		input string
		want  []string
	}{
		{"foo-bar", []string{"foo", "-bar"}},
		{"foo-ñ", []string{"foo", "-", "ñ"}},
		{"-ñ bar", []string{"-", "ñ", "bar"}},
		{"-abc", []string{"-abc"}},
		{"-_x", []string{"-_x"}},
		{"a-b-c", []string{"a", "-b", "-c"}},
		{"ñ-foo", []string{"ñ", "-foo"}},
	}
	for _, tc := range cases {
		tokens, errText := Tokenize(tc.input)
		if errText != "" {
			t.Fatalf("Tokenize(%q) error = %q", tc.input, errText)
		}
		if !reflect.DeepEqual(tokens, tc.want) {
			t.Fatalf("Tokenize(%q) = %#v, want %#v", tc.input, tokens, tc.want)
		}
	}

	registry := testRegistry(t)
	if got := evalSource(t, "$(say foo-bar)", NewContext(), registry); got != "foo -bar" {
		t.Fatalf("$(say foo-bar) = %#v", got)
	}
}
