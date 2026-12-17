package activationreminder

import (
	"testing"
	"time"

	"dimacron/internal/wire"
)

func TestDelayToNextUTCMidnight(t *testing.T) {
	tests := []struct {
		name string
		now  time.Time
		want time.Duration
	}{
		{
			name: "afternoon",
			now:  time.Date(2026, 12, 17, 12, 34, 56, 789000000, time.UTC),
			want: 11*time.Hour + 25*time.Minute + 3*time.Second + 211*time.Millisecond,
		},
		{
			name: "exact midnight waits full day",
			now:  time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC),
			want: 24 * time.Hour,
		},
		{
			name: "one millisecond before midnight",
			now:  time.Date(2026, 12, 17, 23, 59, 59, 999000000, time.UTC),
			want: time.Millisecond,
		},
		{
			name: "non-UTC location uses UTC midnight",
			now:  time.Date(2026, 12, 17, 23, 0, 0, 0, time.FixedZone("minus5", -5*3600)),
			want: 20 * time.Hour,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := delayToNextUTCMidnight(test.now); got != test.want {
				t.Fatalf("delay = %s, want %s", got, test.want)
			}
		})
	}
}

func TestISOFormatAndEncodeURIComponent(t *testing.T) {
	when := time.Date(2026, 1, 2, 3, 4, 5, 678000000, time.UTC)
	if got := wire.FormatISO(when); got != "2026-01-02T03:04:05.678Z" {
		t.Fatalf("isoMillis = %q", got)
	}
	value := "token-_.!~*'() ñ😀 /?&='"
	want := "token-_.!~*'()%20%C3%B1%F0%9F%98%80%20%2F%3F%26%3D'"
	if got := wire.EncodeURIComponent(value); got != want {
		t.Fatalf("encodeURIComponent = %q, want %q", got, want)
	}
}
