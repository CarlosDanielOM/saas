// Package wire holds the JavaScript-compatible wire and text helpers shared
// by the native Go workers. It depends only on the standard library and works
// on native UTF-8 Go strings, never UTF-16 code units.
package wire

import (
	"unicode"
	"unicode/utf8"
)

// TrimSpace mirrors ECMAScript String.prototype.trim over native UTF-8.
// JavaScript trims Unicode WhiteSpace and LineTerminator characters, which
// differs from Go strings.TrimSpace at U+FEFF (trimmed by JS, kept by Go) and
// U+0085 NEL (kept by JS, trimmed by Go).
func TrimSpace(value string) string {
	start := 0
	for start < len(value) {
		r, size := utf8.DecodeRuneInString(value[start:])
		if !isJSTrimRune(r) {
			break
		}
		start += size
	}
	end := len(value)
	for end > start {
		r, size := utf8.DecodeLastRuneInString(value[start:end])
		if !isJSTrimRune(r) {
			break
		}
		end -= size
	}
	return value[start:end]
}

func isJSTrimRune(r rune) bool {
	if r == '\ufeff' {
		return true
	}
	if r == '\u0085' {
		return false
	}
	return unicode.IsSpace(r)
}
