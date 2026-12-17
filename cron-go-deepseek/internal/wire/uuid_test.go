package wire

import "testing"

func TestUUIDv4FormatAndUniqueness(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 64; i++ {
		value := UUIDv4()
		if len(value) != 36 {
			t.Fatalf("UUIDv4 length = %d for %q", len(value), value)
		}
		if value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
			t.Fatalf("UUIDv4 hyphens misplaced: %q", value)
		}
		if value[14] != '4' {
			t.Fatalf("UUIDv4 version nibble = %q in %q", value[14], value)
		}
		switch value[19] {
		case '8', '9', 'a', 'b':
		default:
			t.Fatalf("UUIDv4 variant nibble = %q in %q", value[19], value)
		}
		for j := 0; j < len(value); j++ {
			if j == 8 || j == 13 || j == 18 || j == 23 {
				continue
			}
			c := value[j]
			if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
				t.Fatalf("UUIDv4 has invalid character %q in %q", c, value)
			}
		}
		if seen[value] {
			t.Fatalf("UUIDv4 repeated %q", value)
		}
		seen[value] = true
	}
}
