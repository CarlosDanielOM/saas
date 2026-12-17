package doc

import (
	"unicode/utf8"
)

// IsJSSpace reports whether r is JavaScript WhiteSpace or LineTerminator,
// the set String.prototype.trim removes. Unlike unicode.IsSpace it includes
// U+FEFF and excludes U+0085 and U+180E.
func IsJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00A0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// TrimSpace is JavaScript String.prototype.trim on UTF-8 text. Invalid
// bytes are never treated as space and are kept.
func TrimSpace(s string) string {
	start := 0
	for start < len(s) {
		r, size := utf8.DecodeRuneInString(s[start:])
		if r == utf8.RuneError && size == 1 || !IsJSSpace(r) {
			break
		}
		start += size
	}
	end := len(s)
	for end > start {
		r, size := utf8.DecodeLastRuneInString(s[start:end])
		if r == utf8.RuneError && size == 1 || !IsJSSpace(r) {
			break
		}
		end -= size
	}
	return s[start:end]
}

// LimitRunes returns the first n Unicode code points of s (each invalid
// byte counts as one). n <= 0 returns "".
func LimitRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for offset := range s {
		if count == n {
			return s[:offset]
		}
		count++
	}
	return s
}

// LimitBytes returns the longest prefix of s that is at most n bytes and
// never ends inside a valid UTF-8 sequence. n <= 0 returns "".
func LimitBytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	end := 0
	for end < len(s) {
		_, size := utf8.DecodeRuneInString(s[end:])
		if end+size > n {
			break
		}
		end += size
	}
	return s[:end]
}

// RuneCount is the code-point length of s (each invalid byte counts as one).
func RuneCount(s string) int {
	return utf8.RuneCountInString(s)
}

// ValidUTF8 replaces each invalid byte sequence with U+FFFD, the same
// repair Marshal applies to strings.
func ValidUTF8(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	out := make([]byte, 0, len(s)+8)
	for offset := 0; offset < len(s); {
		r, size := utf8.DecodeRuneInString(s[offset:])
		if r == utf8.RuneError && size == 1 {
			out = utf8.AppendRune(out, utf8.RuneError)
		} else {
			out = append(out, s[offset:offset+size]...)
		}
		offset += size
	}
	return string(out)
}
