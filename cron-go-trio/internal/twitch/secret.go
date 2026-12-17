package twitch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"unicode/utf8"
)

const redactedText = "[redacted]"

// Secret holds a credential. Every formatting path prints "[redacted]";
// call Reveal only to put the value on the wire or in the token store.
type Secret string

// Reveal returns the raw credential.
func (s Secret) Reveal() string { return string(s) }

// IsZero reports an empty credential.
func (s Secret) IsZero() bool { return s == "" }

// Len is the credential length in Unicode code points.
func (s Secret) Len() int { return utf8.RuneCountInString(string(s)) }

// String redacts the value. An empty secret prints as "".
func (s Secret) String() string {
	if s == "" {
		return ""
	}
	return redactedText
}

// GoString redacts the value for %#v.
func (s Secret) GoString() string { return "twitch.Secret(" + fmt.Sprintf("%q", s.String()) + ")" }

// Format redacts the value for every verb, including %x and %q.
func (s Secret) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		_, _ = io.WriteString(f, s.GoString())
		return
	}
	if verb == 'q' {
		_, _ = io.WriteString(f, fmt.Sprintf("%q", s.String()))
		return
	}
	_, _ = io.WriteString(f, s.String())
}

// MarshalJSON redacts the value.
func (s Secret) MarshalJSON() ([]byte, error) { return json.Marshal(s.String()) }

// LogValue redacts the value for log/slog.
func (s Secret) LogValue() slog.Value { return slog.StringValue(s.String()) }

// Fingerprint identifies a credential in diagnostics without revealing it.
func (s Secret) Fingerprint() string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:6])
}
