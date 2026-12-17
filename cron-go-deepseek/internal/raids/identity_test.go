package raids

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestRaidRangeStartInclusiveUTC(t *testing.T) {
	for _, millis := range []int64{0, 1, DayMs - 1, DayMs, 20000*DayMs + 12345, -1} {
		for _, days := range []int{7, 30} {
			u := time.UnixMilli(millis).UTC()
			midnight := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC).UnixMilli()
			want := midnight - int64(days-1)*DayMs
			if got := RaidRangeStart(days, time.UnixMilli(millis).UTC()).UnixMilli(); got != want {
				t.Fatalf("rangeStart(%d,%d)=%d want %d", days, millis, got, want)
			}
		}
	}
}

func TestRaidFollowWindowHalfOpenAndCapped(t *testing.T) {
	raid := time.UnixMilli(1000000).UTC()
	cases := []struct {
		next      *time.Time
		now       int64
		end, comp int64
	}{
		{nil, 1100000, 1100000, 0},
		{nil, 1300000, 1300000, 1300000},
		{nil, 1900000, 1300000, 1900000},
		{timePtr(1050000), 1100000, 1050000, 1100000},
		{timePtr(1200000), 1100000, 1100000, 0},
		{timePtr(1000000), 1100000, 1000000, 1100000},
	}
	for _, tc := range cases {
		got := RaidFollowWindow(raid, tc.next, time.UnixMilli(tc.now).UTC())
		if got.End.UnixMilli() != tc.end || got.Computed.UnixMilli() != tc.comp {
			t.Fatalf("window(next=%v,now=%d)=(%d,%d) want (%d,%d)", tc.next, tc.now,
				got.End.UnixMilli(), got.Computed.UnixMilli(), tc.end, tc.comp)
		}
	}
}

func timePtr(ms int64) *time.Time {
	t := time.UnixMilli(ms).UTC()
	return &t
}

func numPtr(v float64) *float64 { return &v }

func TestRaidFollowValuesChangedRules(t *testing.T) {
	row := FollowDueRow{FollowsAfter: numPtr(0), FollowWindowEnd: timePtr(-120000), FollowsComputedAt: timePtr(0)}
	got := RaidFollowValues(row, 0, time.UnixMilli(-60000).UTC(), time.UnixMilli(0).UTC())
	if got.Changed || len(got.Values) != 0 {
		t.Fatalf("unchanged open probe wrote %#v", got)
	}
	got = RaidFollowValues(row, 1, time.UnixMilli(-60000).UTC(), time.UnixMilli(0).UTC())
	if !got.Changed || len(got.Values) != 2 || got.Values["followsAfter"] != float64(1) {
		t.Fatalf("count update = %#v", got)
	}
	closed := row
	closed.FollowWindowEnd = timePtr(5000)
	closed.FollowsComputedAt = timePtr(5000)
	got = RaidFollowValues(closed, 0, time.UnixMilli(5000).UTC(), time.UnixMilli(900000).UTC())
	if got.Changed || len(got.Values) != 1 || got.Values["followsComputedAt"] == nil {
		t.Fatalf("closed repair = %#v", got)
	}
	if !RaidFollowValues(row, 0, time.UnixMilli(5000).UTC(), time.UnixMilli(5000).UTC()).Changed {
		t.Fatal("finalized empty row should change")
	}
	nullRow := row
	nullRow.FollowsAfter = nil
	if !RaidFollowValues(nullRow, 0, time.UnixMilli(5000).UTC(), time.UnixMilli(5000).UTC()).Changed {
		t.Fatal("missing followsAfter must count as changed")
	}
}

func TestSameRaidPayloadIgnoresToAndTotalsOrder(t *testing.T) {
	now := time.UnixMilli(5000).UTC()
	old := map[string]any{
		"7": map[string]any{
			"from":     time.UnixMilli(-1000).UTC(),
			"to":       now,
			"totals":   []any{map[string]any{"_id": "outgoing"}, map[string]any{"_id": "incoming"}},
			"incoming": []any{map[string]any{"peerID": "a"}, map[string]any{"peerID": "b"}},
		},
		"30": map[string]any{},
	}
	candidate := map[string]any{
		"7": map[string]any{
			"from":     time.UnixMilli(-1000).UTC(),
			"to":       now.Add(time.Minute),
			"totals":   []any{map[string]any{"_id": "incoming"}, map[string]any{"_id": "outgoing"}},
			"incoming": []any{map[string]any{"peerID": "a"}, map[string]any{"peerID": "b"}},
		},
		"30": map[string]any{},
	}
	if !SameRaidPayload(old, candidate) {
		t.Fatal("expected same payload ignoring to and totals order")
	}
	candidate["7"].(map[string]any)["incoming"].([]any)[0], candidate["7"].(map[string]any)["incoming"].([]any)[1] =
		candidate["7"].(map[string]any)["incoming"].([]any)[1], candidate["7"].(map[string]any)["incoming"].([]any)[0]
	if SameRaidPayload(old, candidate) {
		t.Fatal("incoming order must matter")
	}
}

func TestRaidIdentityMatchesJSONStringifyUTF8(t *testing.T) {
	expectedSum := sha256.Sum256([]byte("[\"ch\",\"ev😀\"]"))
	want := hex.EncodeToString(expectedSum[:])
	if got := RaidIdentity("ch", "ev😀"); got != want {
		t.Fatalf("RaidIdentity utf8 = %s want %s", got, want)
	}
	expectedEscaped := sha256.Sum256([]byte("[\"c\\\"1\",\"e\\n😀\"]"))
	wantEscaped := hex.EncodeToString(expectedEscaped[:])
	if got := RaidIdentity("c\"1", "e\n😀"); got != wantEscaped {
		t.Fatalf("RaidIdentity escape = %s want %s", got, wantEscaped)
	}
	if DefenseActionID("ch", "ev", "ban") != RaidIdentity("ch", "ev", "ban") {
		t.Fatal("defense action id should use the same JSON array identity")
	}
}

func TestRaidSourceFingerprintDeadlinesAndTypes(t *testing.T) {
	now := time.UnixMilli(20000 * DayMs).UTC()
	emptyHash := sha256.Sum256(nil)
	fp := CreateRaidSourceFingerprint(now)
	digest, next, follow := fp.Finish()
	if digest != hex.EncodeToString(emptyHash[:]) || next != nil || follow {
		t.Fatalf("empty fingerprint = %s %v %v", digest, next, follow)
	}
	futureOccurred := now.Add(time.Hour)
	futureExpires := now.Add(2 * time.Hour)
	rowBytes, err := bson.Marshal(bson.M{
		"_id":        "future",
		"direction":  "incoming",
		"peerID":     "p",
		"occurredAt": futureOccurred,
		"expiresAt":  futureExpires,
	})
	if err != nil {
		t.Fatal(err)
	}
	fp = CreateRaidSourceFingerprint(now)
	if err := fp.Add(rowBytes); err != nil {
		t.Fatal(err)
	}
	_, next, _ = fp.Finish()
	if next == nil || next.UnixMilli() != futureOccurred.UnixMilli() {
		t.Fatalf("future activation deadline = %v", next)
	}
	// Explicit numeric BSON types must stay distinct in the fingerprint.
	makeOutgoing := func(viewers any) []byte {
		bytes, err := bson.Marshal(bson.M{
			"_id":             "out",
			"direction":       "outgoing",
			"peerID":          "p",
			"viewers":         viewers,
			"occurredAt":      now.Add(-time.Hour),
			"expiresAt":       now.Add(time.Duration(90*DayMs) * time.Millisecond),
			"followsAfter":    nil,
			"followWindowEnd": nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	f1 := CreateRaidSourceFingerprint(now)
	if err := f1.Add(makeOutgoing(int32(10))); err != nil {
		t.Fatal(err)
	}
	d1, _, follow := f1.Finish()
	if follow {
		t.Fatal("outgoing period rows must not set hasFollowWindows")
	}
	f2 := CreateRaidSourceFingerprint(now)
	if err := f2.Add(makeOutgoing(float64(10))); err != nil {
		t.Fatal(err)
	}
	d2, _, _ := f2.Finish()
	if d1 == d2 {
		t.Fatal("int32 and double viewers must fingerprint differently")
	}
}

func TestRaidNextRefreshChoosesEarliestDeadline(t *testing.T) {
	now := time.UnixMilli(1000).UTC()
	refresh := RefreshState{}
	if RaidNextRefreshAt(refresh, false, now) != nil {
		t.Fatal("empty refresh must unschedule")
	}
	if got := RaidNextRefreshAt(refresh, true, now); got == nil || got.UnixMilli() != now.UnixMilli() {
		t.Fatalf("pending refresh = %v", got)
	}
	refresh.NextRepairAt = timePtr(900)
	refresh.NextOpenAt = timePtr(500)
	refresh.NextSourceAt = timePtr(600)
	if got := RaidNextRefreshAt(refresh, false, now); got == nil || got.UnixMilli() != 500 {
		t.Fatalf("earliest = %v", got)
	}
}

func TestTruncateRunesIsUTF8Safe(t *testing.T) {
	input := strings.Repeat("😀", 70)
	out := truncateRunes(input, 64)
	if !utf8.ValidString(out) || utf8.RuneCountInString(out) != 64 {
		t.Fatalf("truncate runes: valid=%v runes=%d bytes=%d", utf8.ValidString(out), utf8.RuneCountInString(out), len(out))
	}
}
