package commands

import (
	"regexp"
	"strings"

	"dimacron/internal/doc"
)

// Activity text is free-form user or provider content. Apply the source's
// scrubbers to a wider window before clipping it for the diagnostic row.
type mask struct {
	pattern     *regexp.Regexp
	replacement string
}

var activityMasks = []mask{
	{regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|cookie|set-cookie)(["']?\s*[:=]\s*)("[^"\r\n]+"|'[^'\r\n]+'|[^\r\n"'}]+)`), "$1$2[redacted]"},
	{regexp.MustCompile(`(?i)\b(bearer|oauth)\s+[a-z0-9._~+/=-]{20,}`), "$1 [redacted]"},
	{regexp.MustCompile(`(?i)\boauth:[a-z0-9]{8,}`), "oauth:[redacted]"},
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]{0,20}://)[^\s/:@]{1,200}:[^\s/@]{1,200}@`), "$1[redacted]@"},
	{regexp.MustCompile(`(?i)(discord(?:app)?\.com/api/webhooks/\d{1,30}/)[a-z0-9._-]{1,200}`), "$1[redacted]"},
	{regexp.MustCompile(`(?i)(hooks\.slack\.com/services/)[a-z0-9/_-]{1,200}`), "$1[redacted]"},
	{regexp.MustCompile(`(?i)\b(password|passwd|pwd|client[_-]?secret|secret)(["']?\s*[:=]\s*)("[^"\r\n]{1,500}"|'[^'\r\n]{1,500}'|[^\s&"',;)}\]]{1,500})`), "$1$2[redacted]"},
	{regexp.MustCompile(`(?i)\b(access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|api[_-]?key|private[_-]?key|token|signature)(["']?\s*[:=]\s*["']?)[a-z0-9._~+/=-]{8,}`), "$1$2[redacted]"},
	{regexp.MustCompile(`(?i)([?&](?:key|auth|sig|code)=)[%a-z0-9._~+/=-]{8,}`), "$1[redacted]"},
	{regexp.MustCompile(`(^|[^A-Za-z0-9_-])eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{4,}`), "$1[redacted token]"},
	{regexp.MustCompile(`(^|[^A-Za-z0-9])(?:sk|pk|rk)[-_][A-Za-z0-9_-]{16,}`), "$1[redacted key]"},
	{regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr|github_pat)_[A-Za-z0-9_]{20,}`), "[redacted key]"},
	{regexp.MustCompile(`\bdima_(?:at|rt)_[A-Za-z0-9_-]{20,}`), "[redacted token]"},
	{regexp.MustCompile(`(^|[^A-Za-z0-9])xox[abprs]-[A-Za-z0-9-]{10,}`), "$1[redacted key]"},
}

var bareToken = regexp.MustCompile(`\b[a-z0-9]{30}\b`)
var emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]{1,64}@[A-Za-z0-9-]{1,63}(?:\.[A-Za-z0-9-]{1,63}){1,8}`)

func safeText(value string, n int) string {
	text := doc.LimitRunes(value, n*2)
	if text == "" {
		return ""
	}
	for _, m := range activityMasks {
		text = m.pattern.ReplaceAllString(text, m.replacement)
	}
	text = bareToken.ReplaceAllStringFunc(text, func(token string) string {
		if strings.ContainsAny(token, "0123456789") && strings.ContainsAny(token, "abcdefghijklmnopqrstuvwxyz") {
			return "[redacted token]"
		}
		return token
	})
	return strings.Clone(doc.LimitRunes(emailPattern.ReplaceAllString(text, "[email]"), n))
}
