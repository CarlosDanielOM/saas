package platform

import (
	"strings"
	"unicode"
)

// ValidBareHost reports whether host is a bare host name or IP address without
// credentials, scheme, path or port. Bracketed IPv6 literals are accepted.
func ValidBareHost(host string) bool {
	if strings.ContainsAny(host, "/@") {
		return false
	}
	for _, r := range host {
		if unicode.IsSpace(r) {
			return false
		}
	}
	if strings.Count(host, ":") == 1 && !strings.HasPrefix(host, "[") {
		return false
	}
	if strings.HasPrefix(host, "[") && !strings.HasSuffix(host, "]") {
		return false
	}
	return true
}

// NormalizeBareHost strips enclosing IPv6 brackets for net.JoinHostPort.
func NormalizeBareHost(host string) string {
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return host[1 : len(host)-1]
	}
	return host
}
