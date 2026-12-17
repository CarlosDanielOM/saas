package doc

import "unicode/utf8"

// RuneLen returns the number of Unicode code points (Go runes) in s. Malformed
// bytes count as one-byte RuneError values, matching Go's native range and
// utf8.RuneCountInString semantics; this counts code points, not grapheme
// clusters or UTF-16 code units.
func RuneLen(s string) int {
	return utf8.RuneCountInString(s)
}

// LimitRunes returns s truncated to at most n Unicode code points (Go runes).
// A non-positive n yields "". The result is always a byte prefix of s and never
// splits a valid multi-byte UTF-8 rune. Malformed bytes count as one-byte
// RuneError values, matching Go's native range semantics; this counts code
// points, not grapheme clusters or UTF-16 code units.
func LimitRunes(s string, n int) string {
	if n <= 0 || s == "" {
		return ""
	}
	count := 0
	for i := 0; i < len(s); {
		if count == n {
			return s[:i]
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		count++
	}
	return s
}

// LimitRunesTail returns the suffix of s containing at most its last n Unicode
// code points (Go runes). A non-positive n yields "". If s has n or fewer
// runes, s is returned unchanged. The result is always a byte suffix of s and
// never splits a valid multi-byte UTF-8 rune. Malformed bytes count as
// one-byte RuneError values, matching Go's native range semantics; this counts
// code points, not grapheme clusters or UTF-16 code units.
func LimitRunesTail(s string, n int) string {
	if n <= 0 || s == "" {
		return ""
	}
	index := len(s)
	for count := 0; index > 0 && count < n; count++ {
		_, size := utf8.DecodeLastRuneInString(s[:index])
		index -= size
	}
	return s[index:]
}

// LimitBytes returns the longest byte prefix of s that is at most n bytes long
// and does not split a valid multi-byte UTF-8 rune. A non-positive n yields "".
// If len(s) <= n, s is returned unchanged. Malformed bytes are decoded as
// one-byte RuneError values, matching Go's native utf8.DecodeRuneInString
// semantics, so no valid rune is split and malformed bytes are preserved by
// the same rule.
func LimitBytes(s string, n int) string {
	if n <= 0 || s == "" {
		return ""
	}
	if len(s) <= n {
		return s
	}
	used := 0
	for used < len(s) {
		_, size := utf8.DecodeRuneInString(s[used:])
		if used+size > n {
			break
		}
		used += size
	}
	return s[:used]
}
