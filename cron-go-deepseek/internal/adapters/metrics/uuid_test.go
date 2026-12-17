package metrics

import "testing"

func TestUUIDMatchesNodeRandomUUIDContract(t *testing.T) {
	valid := []string{
		"3a8c33d2-82a1-4286-a0b4-86207610dd6b",
		"00000000-0000-4000-8000-000000000000",
		"ffffffff-ffff-4fff-bfff-ffffffffffff",
	}
	for _, value := range valid {
		if !isUUIDLike(value) {
			t.Fatalf("isUUIDLike rejected valid v4 UUID %q", value)
		}
	}

	invalid := []string{
		"",
		"3a8c33d2-82a1-4286-a0b4-86207610dd6",
		"3a8c33d2-82a1-4286-a0b4-86207610dd6b0",
		"3a8c33d282a14286a0b486207610dd6b",
		"3a8c33d2_82a1-4286-a0b4-86207610dd6b",
		"3A8C33D2-82A1-4286-A0B4-86207610DD6B",
		"3a8c33d2-82a1-3286-a0b4-86207610dd6b",
		"3a8c33d2-82a1-4286-70b4-86207610dd6b",
		"3a8c33d2-82a1-4286-c0b4-86207610dd6b",
		"3a8c33d2-82a1-4286-a0b4-86207610dd6g",
	}
	for _, value := range invalid {
		if isUUIDLike(value) {
			t.Fatalf("isUUIDLike accepted invalid UUID %q", value)
		}
	}

	seen := make(map[string]bool)
	for i := 0; i < 32; i++ {
		value := newUUID()
		if !isUUIDLike(value) {
			t.Fatalf("newUUID returned non-v4 UUID %q", value)
		}
		if seen[value] {
			t.Fatalf("newUUID repeated identity %q", value)
		}
		seen[value] = true
	}
}
