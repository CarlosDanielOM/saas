package domain

import (
	"errors"
	"strings"
	"unicode/utf8"
)

// NormalizeRequired trims a string field and rejects blank or invalid UTF-8
// values. The error message matches the baseline journal boundary.
func NormalizeRequired(value, field string) (string, error) {
	if !utf8.ValidString(value) {
		return "", errors.New("Domain event " + field + " is required")
	}
	normalized := strings.TrimSpace(value)
	if normalized == "" {
		return "", errors.New("Domain event " + field + " is required")
	}
	return normalized, nil
}

// BuildDomainEventKey combines source, receipt ID and semantic type using the
// same percent-encoding as JavaScript encodeURIComponent.
func BuildDomainEventKey(source, sourceEventID, eventType string) (string, error) {
	parts := [3]string{source, sourceEventID, eventType}
	out := make([]string, 3)
	for i, part := range parts {
		normalized, err := normalizeKeyComponent(part)
		if err != nil {
			return "", err
		}
		out[i] = encodeURIComponent(normalized)
	}
	return out[0] + ":" + out[1] + ":" + out[2], nil
}

func normalizeKeyComponent(value string) (string, error) {
	if !utf8.ValidString(value) {
		return "", errors.New("Domain event key component is required")
	}
	normalized := strings.TrimSpace(value)
	if normalized == "" {
		return "", errors.New("Domain event key component is required")
	}
	return normalized, nil
}

// encodeURIComponent mirrors the ECMAScript built-in for valid UTF-8 strings:
// A-Z a-z 0-9 - _ . ! ~ * ' ( ) stay literal and every other UTF-8 byte is
// percent-encoded with uppercase hexadecimal digits.
func encodeURIComponent(value string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); i++ {
		c := value[i]
		if isURIComponentLiteral(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

func isURIComponentLiteral(c byte) bool {
	switch {
	case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '-', '_', '.', '!', '~', '*', '\'', '(', ')':
		return true
	}
	return false
}
