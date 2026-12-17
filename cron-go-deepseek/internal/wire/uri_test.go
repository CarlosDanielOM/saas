package wire

import "testing"

func TestEncodeURIComponentMatchesJavaScript(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "unreserved characters", input: "abcXYZ019-_.!~*'()", want: "abcXYZ019-_.!~*'()"},
		{name: "reserved bytes", input: " /+&=?%", want: "%20%2F%2B%26%3D%3F%25"},
		{name: "native UTF8", input: "gen-ñ😀 /+", want: "gen-%C3%B1%F0%9F%98%80%20%2F%2B"},
		{name: "empty", input: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EncodeURIComponent(tc.input); got != tc.want {
				t.Fatalf("EncodeURIComponent(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
