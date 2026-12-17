package doc

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRuneLen(t *testing.T) {
	tests := []struct {
		name string
		s    string
		want int
	}{
		{"empty", "", 0},
		{"ascii", "hello", 5},
		{"accent", "café", 4},
		{"emoji", "ñ😀z", 3},
		{"combining mark counts as rune", "e\u0301x", 3},
		{"zwj sequence counts code points", "👨\u200d👩\u200d👧", 5},
		{"malformed lead byte", "\xffabc", 4},
		{"truncated emoji bytes", "\xf0\x9f", 2},
		{"mixed malformed", "a\xff😀b", 4},
		{"continuation bytes", "\x80\x80a", 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RuneLen(tt.s); got != tt.want {
				t.Fatalf("RuneLen(%q) = %d, want %d", tt.s, got, tt.want)
			}
			if got := RuneLen(tt.s); got != utf8.RuneCountInString(tt.s) {
				t.Fatalf("RuneLen(%q) = %d, does not match RuneCountInString", tt.s, got)
			}
		})
	}
	if got := LimitRunes("ñ😀z", RuneLen("ñ😀z")); got != "ñ😀z" {
		t.Fatalf("LimitRunes with RuneLen = %q", got)
	}
}

func TestLimitRunesTail(t *testing.T) {
	tests := []struct {
		name string
		s    string
		n    int
		want string
	}{
		{"empty", "", 3, ""},
		{"zero n", "abc", 0, ""},
		{"negative n", "abc", -1, ""},
		{"shorter than limit", "abc", 5, "abc"},
		{"exact limit", "abc", 3, "abc"},
		{"ascii cut", "abcdef", 3, "def"},
		{"accent shorter", "café", 5, "café"},
		{"accent cut to last rune", "café", 1, "é"},
		{"accent tail", "café", 3, "afé"},
		{"emoji and accent last ascii", "ñ😀z", 1, "z"},
		{"emoji tail", "ñ😀z", 2, "😀z"},
		{"emoji all", "ñ😀z", 3, "ñ😀z"},
		{"emoji boundary", "😀😃😄", 2, "😃😄"},
		{"combining mark split between code points", "e\u0301x", 2, "\u0301x"},
		{"combining mark kept", "e\u0301x", 3, "e\u0301x"},
		{"zwj sequence tail", "👨\u200d👩\u200d👧", 2, "\u200d👧"},
		{"malformed lead byte last ascii", "\xffabc", 1, "c"},
		{"malformed lead byte tail ascii", "\xffabc", 2, "bc"},
		{"malformed lead byte full", "\xffabc", 4, "\xffabc"},
		{"truncated emoji last byte", "\xf0\x9f", 1, "\x9f"},
		{"truncated emoji both bytes", "\xf0\x9f", 2, "\xf0\x9f"},
		{"mixed malformed last ascii", "a\xff😀b", 1, "b"},
		{"mixed malformed emoji tail", "a\xff😀b", 2, "😀b"},
		{"mixed malformed full tail", "a\xff😀b", 3, "\xff😀b"},
		{"mixed malformed all", "a\xff😀b", 4, "a\xff😀b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := LimitRunesTail(tt.s, tt.n)
			if got != tt.want {
				t.Fatalf("LimitRunesTail(%q, %d) = %q, want %q", tt.s, tt.n, got, tt.want)
			}
			if !strings.HasSuffix(tt.s, got) {
				t.Fatalf("LimitRunesTail(%q, %d) = %q is not a suffix", tt.s, tt.n, got)
			}
			if tt.n > 0 && RuneLen(got) > tt.n {
				t.Fatalf("LimitRunesTail(%q, %d) has %d runes", tt.s, tt.n, RuneLen(got))
			}
			if utf8.ValidString(tt.s) && !utf8.ValidString(got) {
				t.Fatalf("LimitRunesTail(%q, %d) produced invalid UTF-8 %q", tt.s, tt.n, got)
			}
		})
	}
}

func TestLimitRunes(t *testing.T) {
	tests := []struct {
		name string
		s    string
		n    int
		want string
	}{
		{"empty", "", 3, ""},
		{"zero n", "abc", 0, ""},
		{"negative n", "abc", -1, ""},
		{"shorter than limit", "abc", 5, "abc"},
		{"exact limit", "abc", 3, "abc"},
		{"ascii cut", "abcdef", 3, "abc"},
		{"accent cut before multibyte", "café", 3, "caf"},
		{"accent full", "café", 4, "café"},
		{"accent limit beyond rune count", "café", 5, "café"},
		{"emoji and accent", "ñ😀z", 1, "ñ"},
		{"emoji first complete rune", "ñ😀z", 2, "ñ😀"},
		{"emoji all", "ñ😀z", 3, "ñ😀z"},
		{"emoji boundary", "😀😃😄", 2, "😀😃"},
		{"combining mark counts as rune", "e\u0301x", 1, "e"},
		{"combining mark kept", "e\u0301x", 2, "e\u0301"},
		{"zwj sequence cut between code points", "👨\u200d👩\u200d👧", 2, "👨\u200d"},
		{"malformed lead byte", "\xffabc", 1, "\xff"},
		{"malformed lead byte plus ascii", "\xffabc", 2, "\xffa"},
		{"truncated emoji first byte", "\xf0\x9f", 1, "\xf0"},
		{"truncated emoji both bytes", "\xf0\x9f", 2, "\xf0\x9f"},
		{"mixed malformed", "a\xff😀b", 2, "a\xff"},
		{"mixed malformed full emoji", "a\xff😀b", 3, "a\xff😀"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := LimitRunes(tt.s, tt.n)
			if got != tt.want {
				t.Fatalf("LimitRunes(%q, %d) = %q, want %q", tt.s, tt.n, got, tt.want)
			}
			if utf8.ValidString(tt.s) && !utf8.ValidString(got) {
				t.Fatalf("LimitRunes(%q, %d) produced invalid UTF-8 %q", tt.s, tt.n, got)
			}
		})
	}
}

func TestLimitBytes(t *testing.T) {
	tests := []struct {
		name string
		s    string
		n    int
		want string
	}{
		{"empty", "", 3, ""},
		{"zero n", "abc", 0, ""},
		{"negative n", "abc", -1, ""},
		{"exact bytes", "abc", 3, "abc"},
		{"limit larger than bytes", "abc", 10, "abc"},
		{"ascii cut", "abcdef", 3, "abc"},
		{"accent boundary backed off", "café", 4, "caf"},
		{"accent full bytes", "café", 5, "café"},
		{"euro one byte", "€", 1, ""},
		{"euro two bytes", "€", 2, ""},
		{"euro three bytes", "€", 3, "€"},
		{"emoji partial", "😀😃", 3, ""},
		{"emoji first", "😀😃", 4, "😀"},
		{"emoji partial second", "😀😃", 7, "😀"},
		{"emoji both", "😀😃", 8, "😀😃"},
		{"ascii before emoji", "a😀b", 2, "a"},
		{"ascii plus emoji", "a😀b", 5, "a😀"},
		{"ascii plus emoji plus b", "a😀b", 6, "a😀b"},
		{"malformed lead byte", "\xffabc", 1, "\xff"},
		{"malformed lead byte plus ascii", "\xffabc", 2, "\xffa"},
		{"malformed in mixed text", "a\xff😀b", 2, "a\xff"},
		{"malformed before emoji boundary", "a\xff😀b", 4, "a\xff"},
		{"truncated emoji first byte", "\xf0\x9f", 1, "\xf0"},
		{"truncated emoji both bytes", "\xf0\x9f", 2, "\xf0\x9f"},
		{"continuation bytes", "\x80\x80a", 2, "\x80\x80"},
		{"combining mark", "e\u0301x", 3, "e\u0301"},
		{"combining mark partial", "e\u0301x", 2, "e"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := LimitBytes(tt.s, tt.n)
			if got != tt.want {
				t.Fatalf("LimitBytes(%q, %d) = %q, want %q", tt.s, tt.n, got, tt.want)
			}
			if len(got) > tt.n && tt.n >= 0 {
				t.Fatalf("LimitBytes(%q, %d) length = %d, exceeds limit", tt.s, tt.n, len(got))
			}
			if utf8.ValidString(tt.s) {
				if !utf8.ValidString(got) {
					t.Fatalf("LimitBytes(%q, %d) produced invalid UTF-8 %q", tt.s, tt.n, got)
				}
				if !strings.HasPrefix(tt.s, got) {
					t.Fatalf("LimitBytes(%q, %d) = %q is not a prefix", tt.s, tt.n, got)
				}
			}
		})
	}
}
