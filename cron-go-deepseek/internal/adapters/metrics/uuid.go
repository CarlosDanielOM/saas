package metrics

import "dimacron/internal/wire"

// newUUID returns a lowercase RFC 4122 version-4 UUID in the same format as
// Node's crypto.randomUUID(), which the TypeScript telemetry envelope uses for
// both its process instance and each batch id.
func newUUID() string {
	return wire.UUIDv4()
}

// isUUIDLike accepts exactly the lowercase RFC 4122 version-4 UUID shape that
// Node's crypto.randomUUID() emits: 8-4-4-4-12 lowercase hex, version nibble
// 4, and RFC 4122 variant bits (8, 9, a or b).
func isUUIDLike(value string) bool {
	if len(value) != 36 {
		return false
	}
	if value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	if value[14] != '4' {
		return false
	}
	switch value[19] {
	case '8', '9', 'a', 'b':
	default:
		return false
	}
	for i := 0; i < len(value); i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		c := value[i]
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'f' {
			continue
		}
		return false
	}
	return true
}
