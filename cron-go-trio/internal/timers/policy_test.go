package timers

import "testing"

func TestLegacyHeartbeatConvertedOnce(t *testing.T) {
	old := Frequency{12, ""}
	if old.IntervalMinutes() != 60 || old.NextHeartbeat("\ufeff+2ticks", "") != 11 || old.NextHeartbeat("11", Minutes) != 12 {
		t.Fatal("incorrect legacy conversion")
	}
	current := Frequency{60, Minutes}
	if current.NextHeartbeat("2", "") != 3 || current.NextHeartbeat("-3", "") != 1 || current.NextHeartbeat("NaN", "") != 1 {
		t.Fatal("incorrect minute conversion")
	}
	if n, ok := ConvertLegacyFrequency(288); !ok || n != 1440 {
		t.Fatal(n, ok)
	}
	for _, invalid := range []float64{0, 1.5, 289} {
		if _, ok := ConvertLegacyFrequency(invalid); ok {
			t.Fatal(invalid)
		}
	}
}

func TestEditPolicyDoesNotChangeRunningIntervals(t *testing.T) {
	legacy := Frequency{3, ""}
	if n, err := legacy.ValidateEdit(nil, "free"); n != 15 || err == nil {
		t.Fatal(n, err)
	}
	if n, ok := ParseFrequency(" 2H "); !ok || n != 120 {
		t.Fatal(n, ok)
	}
	if _, ok := ParseFrequency("1.5h"); ok {
		t.Fatal("accepted fractional hours")
	}
	for i := 1; i <= 181; i++ {
		n := float64(i)
		for tier, want := range map[string]bool{"pro": i <= 180, "premium": i <= 180 && i%5 == 0, "free": i <= 60 && i%10 == 0, "other": i <= 60 && i%10 == 0} {
			got, err := legacy.ValidateEdit(&n, tier)
			if got != n || (err == nil) != want {
				t.Fatal(n, tier, got, err)
			}
		}
	}
}
