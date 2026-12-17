package growth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"
)

func growthTestMac(hmacKey string, parts []string) string {
	var framed []byte
	for _, part := range parts {
		framed = append(framed, 1)
		var head [4]byte
		binary.BigEndian.PutUint32(head[:], uint32(len([]byte(part))))
		framed = append(framed, head[:]...)
		framed = append(framed, []byte(part)...)
	}
	mac := hmac.New(sha256.New, []byte(hmacKey))
	mac.Write(framed)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestGrowthIDsFrameAndDomainSeparation(t *testing.T) {
	const key = "0123456789abcdef0123456789abcdef"
	ids, err := NewGrowthIDs(key)
	if err != nil {
		t.Fatalf("NewGrowthIDs: %v", err)
	}
	channel, err := ids.ChannelRef("twitch", "533538623")
	if err != nil {
		t.Fatalf("ChannelRef: %v", err)
	}
	want := growthTestMac(key, []string{"dima-growth/v1/channel", "twitch", "533538623"})
	if channel != want {
		t.Fatalf("ChannelRef = %s, want %s", channel, want)
	}
	creator, _ := ids.CreatorRef("user-1")
	anon, _ := ids.AnonRef("user-1")
	if creator == anon {
		t.Fatal("creator and anon refs must differ")
	}
	twitchOne, _ := ids.ChannelRef("twitch", "1")
	kickOne, _ := ids.ChannelRef("kick", "1")
	if twitchOne == kickOne {
		t.Fatal("platforms must be domain separated")
	}
	abC, _ := ids.StreamRef("twitch", "ab", "c")
	aBc, _ := ids.StreamRef("twitch", "a", "bc")
	if abC == aBc {
		t.Fatal("framing must separate part boundaries")
	}
	other, _ := NewGrowthIDs(strings.Repeat("f", 32))
	otherCreator, _ := other.CreatorRef("user-1")
	if creator == otherCreator {
		t.Fatal("different keys must produce different refs")
	}
}

func TestGrowthIDsEventIDsStableAndBoundToInputs(t *testing.T) {
	ids, _ := NewGrowthIDs(strings.Repeat("h", 32))
	platform := "twitch"
	channel := "1"
	stream := "9"
	base, err := ids.EventID(EventIDInput{
		Type: "module_used", Receipt: "msg-1",
		Platform: &platform, ChannelID: &channel, StreamID: &stream,
	})
	if err != nil {
		t.Fatalf("EventID: %v", err)
	}
	if !growthHex(base, 32) {
		t.Fatalf("event id = %q", base)
	}
	again, _ := ids.EventID(EventIDInput{
		Type: "module_used", Receipt: "msg-1",
		Platform: &platform, ChannelID: &channel, StreamID: &stream,
	})
	if again != base {
		t.Fatal("event ID must be stable")
	}
	changes := []EventIDInput{
		{Type: "signup", Receipt: "msg-1", Platform: &platform, ChannelID: &channel, StreamID: &stream},
		{Type: "module_used", Receipt: "msg-2", Platform: &platform, ChannelID: &channel, StreamID: &stream},
		{Type: "module_used", Receipt: "msg-1", Platform: &platform, ChannelID: &channel, StreamID: strPtr("8")},
	}
	for i, input := range changes {
		got, err := ids.EventID(input)
		if err != nil {
			t.Fatalf("change %d: %v", i, err)
		}
		if got == base {
			t.Fatalf("change %d did not change event ID", i)
		}
	}
	visitReceipt, _ := ids.EventID(EventIDInput{Type: "visit", Receipt: "x"})
	visitChannel, _ := ids.EventID(EventIDInput{Type: "visit", Receipt: "x", Platform: &platform, ChannelID: strPtr("x")})
	if visitReceipt == visitChannel {
		t.Fatal("absent and present optional parts must frame differently")
	}
	ended, _ := ids.StreamEndedEventID("twitch", "1", "9")
	if !growthHex(ended, 32) {
		t.Fatalf("stream ended id = %q", ended)
	}
	endedOther, _ := ids.StreamEndedEventID("twitch", "1", "10")
	if ended == endedOther {
		t.Fatal("stream order key must change event ID")
	}
}

func TestGrowthIDsRejectInvalidInputsAndMultibyteIsUTF8(t *testing.T) {
	if _, err := NewGrowthIDs("short"); err == nil {
		t.Fatal("short HMAC key accepted")
	}
	ids, _ := NewGrowthIDs(strings.Repeat("k", 32))
	bad := []string{"", " 1", "1 ", "1\n", string([]byte{0xff}), strings.Repeat("é", 513)}
	for _, value := range bad {
		if _, err := ids.CreatorRef(value); err == nil {
			t.Fatalf("CreatorRef(%q) accepted", value)
		}
	}
	if _, err := ids.ChannelRef("youtube", "1"); err == nil {
		t.Fatal("invalid platform accepted")
	}
	if _, err := ids.EventID(EventIDInput{Type: "visit", StreamID: strPtr("1"), Receipt: "r"}); err == nil {
		t.Fatal("streamId without channelId accepted")
	}
	if _, err := ids.EventID(EventIDInput{Type: "visit", ChannelID: strPtr("1"), Receipt: "r"}); err == nil {
		t.Fatal("channelId without platform accepted")
	}
	if _, err := ids.EventID(EventIDInput{Type: "nope", Receipt: "r"}); err == nil {
		t.Fatal("unknown event type accepted")
	}
	ref, err := ids.CreatorRef("owner-ñandú-😀")
	if err != nil || !growthHex(ref, 64) {
		t.Fatalf("multibyte owner ref = %q, %v", ref, err)
	}
	// Multibyte characters count as code points (runes), not UTF-16 units.
	if _, err := ids.CreatorRef(strings.Repeat("é", 512)); err != nil {
		t.Fatalf("512 runes must be allowed: %v", err)
	}
	if _, err := ids.CreatorRef(strings.Repeat("😀", 513)); err == nil {
		t.Fatal("513 runes must be rejected")
	}
	n, err := CountCodePoints("héllo 👋")
	if err != nil || n != 7 {
		t.Fatalf("CountCodePoints = %d, %v", n, err)
	}
	if _, err := CountCodePoints(string([]byte{0xff})); err == nil {
		t.Fatal("malformed UTF-8 accepted")
	}
}
