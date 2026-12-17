package wire

import "testing"

func TestTrimSpaceMatchesJavaScriptTrim(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: ""},
		{name: "ascii whitespace", input: " \t\r\n\v\fhello \t\r\n", want: "hello"},
		{name: "Unicode whitespace", input: "\u00a0\u1680\u2000\u2003\u2028\u2029\u202f\u205f\u3000value\u3000\u2029", want: "value"},
		{name: "BOM trimmed", input: "\ufeffhello\ufeff", want: "hello"},
		{name: "BOM only", input: "\ufeff\ufeff", want: ""},
		{name: "NEL preserved", input: "\u0085hello\u0085", want: "\u0085hello\u0085"},
		{name: "NEL between spaces preserved", input: " \u0085hello\u0085 ", want: "\u0085hello\u0085"},
		{name: "mixed native UTF8", input: "\ufeff  café 😀 日本語 \u00a0", want: "café 😀 日本語"},
		{name: "whitespace only", input: " \u00a0\ufeff\u2028", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := TrimSpace(tc.input); got != tc.want {
				t.Fatalf("TrimSpace(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
