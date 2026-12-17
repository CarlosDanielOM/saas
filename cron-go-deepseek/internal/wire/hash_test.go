package wire

import "testing"

func TestSHA256HexMatchesKnownVectors(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{name: "abc", input: "abc", want: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"},
		{name: "native UTF8 bytes", input: "ñ😀", want: "d0aed7027fa2ae43f164f1ec4e3f6f6fa7ef17078afcd06dd077cd8f5d43e7e7"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SHA256Hex([]byte(tc.input)); got != tc.want {
				t.Fatalf("SHA256Hex(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}
