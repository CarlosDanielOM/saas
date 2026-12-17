package lab

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// maxFailureReportBytes bounds one sanitized failure line so a failing worker
// cannot flood the verified output with its captured stderr/stdout.
const maxFailureReportBytes = 16 * 1024

// isSensitiveEnvKey identifies explicit worker env names whose values must be
// redacted from failure reports. Synthetic fixture values still must not leak.
func isSensitiveEnvKey(key string) bool {
	upper := strings.ToUpper(key)
	for _, marker := range []string{
		"SECRET", "PASSWORD", "PASSWD", "TOKEN", "API_KEY", "PRIVATE_KEY",
		"ACCESS_KEY", "CREDENTIAL", "AUTHORIZATION", "_OAT",
	} {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return strings.HasSuffix(upper, "_KEY") || strings.HasSuffix(upper, "_JWT")
}

func sortedSecretValues(secrets []string) []string {
	if len(secrets) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(secrets))
	out := make([]string, 0, len(secrets))
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if _, ok := seen[secret]; ok {
			continue
		}
		seen[secret] = struct{}{}
		out = append(out, secret)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

// sanitizeFailureText keeps report attribution on one valid UTF-8 line,
// replaces control characters, redacts known secret env values and bounds the
// result. This preserves the single-line result grammar checked by verify.sh.
func sanitizeFailureText(text string, secrets []string) string {
	if text == "" {
		return ""
	}
	text = strings.ToValidUTF8(text, "\uFFFD")
	for _, secret := range sortedSecretValues(secrets) {
		text = strings.ReplaceAll(text, secret, "[REDACTED]")
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\n' || r == '\r' || r == '\t' || r < 0x20 || r == 0x7f {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if len(out) > maxFailureReportBytes {
		out = truncateUTF8Prefix(out, maxFailureReportBytes) + " [truncated]"
	}
	return out
}

// truncateUTF8Prefix returns the longest valid UTF-8 prefix not exceeding
// maxBytes without splitting a multibyte rune.
func truncateUTF8Prefix(text string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(text) <= maxBytes {
		return text
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func sanitizeWorkerError(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	original := err.Error()
	cleaned := sanitizeFailureText(original, secrets)
	if cleaned == original {
		return err
	}
	return errors.New(cleaned)
}

// writeWorkerLine emits exactly one verify.sh-compatible result line.
func writeWorkerLine(w io.Writer, worker string, duration time.Duration, err error, secrets []string) {
	if err == nil {
		fmt.Fprintf(w, "ok %s (%s)\n", worker, duration)
		return
	}
	fmt.Fprintf(w, "FAIL %s (%s): %s\n", worker, duration, sanitizeFailureText(err.Error(), secrets))
}

func writeSummaryLine(w io.Writer, passed, failed int) {
	fmt.Fprintf(w, "%d passed, %d failed\n", passed, failed)
}
