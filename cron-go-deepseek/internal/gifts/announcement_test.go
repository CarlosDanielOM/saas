package gifts

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestGiftAnnouncementEnglishAndSpanishNumberGrouping(t *testing.T) {
	en := Gift{BuyerLogin: "giftbuyer", RecipientLogin: "giftrecipient", Credits: 40000}
	gotEn := GiftAnnouncement(en, "en")
	wantEn := "🎁 @giftbuyer gifted 40,000 permanent AI credits to @giftrecipient. The credits are ready to use. Thank you!"
	if gotEn != wantEn {
		t.Fatalf("en announcement = %q", gotEn)
	}
	es := Gift{BuyerLogin: "giftbuyer", RecipientLogin: "giftrecipient", Credits: 250000}
	gotEs := GiftAnnouncement(es, "es")
	wantEs := "🎁 @giftbuyer regaló 250.000 créditos permanentes de IA a @giftrecipient. ¡Ya están disponibles! ¡Gracias!"
	if gotEs != wantEs {
		t.Fatalf("es announcement = %q", gotEs)
	}
	if got := GiftAnnouncement(Gift{BuyerLogin: "a", RecipientLogin: "b", Credits: 550000}, "en"); !strings.Contains(got, "550,000") {
		t.Fatalf("550k en = %q", got)
	}
	if got := GiftAnnouncement(Gift{BuyerLogin: "a", RecipientLogin: "b", Credits: 550000}, "es"); !strings.Contains(got, "550.000") {
		t.Fatalf("550k es = %q", got)
	}
	if !utf8.ValidString(gotEn) || !utf8.ValidString(gotEs) {
		t.Fatal("announcement must be valid UTF-8")
	}
}

func TestGiftAnnouncementSanitizesLoginsWithMultibyteUTF8(t *testing.T) {
	gift := Gift{
		BuyerLogin:     "Üser😀_Name!",
		RecipientLogin: "A_B-C😀1234567890123456789012345",
		Credits:        40000,
	}
	if got := sanitizeGiftLogin(gift.BuyerLogin); got != "ser_Name" {
		t.Fatalf("sanitized buyer = %q", got)
	}
	if got := sanitizeGiftLogin(gift.RecipientLogin); got != "A_BC123456789012345678901" {
		t.Fatalf("sanitized recipient = %q", got)
	}
	got := GiftAnnouncement(gift, "en")
	if !strings.HasPrefix(got, "🎁 @ser_Name gifted 40,000 permanent AI credits to @A_BC123456789012345678901.") {
		t.Fatalf("sanitized announcement = %q", got)
	}
	if strings.Contains(got, "Ü") || strings.Contains(got, "😀023") || strings.Contains(got, "😀123") {
		t.Fatalf("non-ASCII login chars leaked: %q", got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("announcement invalid UTF-8: %q", got)
	}
}

func TestFormatGiftCreditsLocaleRules(t *testing.T) {
	cases := []struct {
		value   float64
		spanish bool
		want    string
	}{
		{40000, false, "40,000"},
		{250000, false, "250,000"},
		{550000, false, "550,000"},
		{1000, false, "1,000"},
		{40000, true, "40.000"},
		{250000, true, "250.000"},
		{550000, true, "550.000"},
		{1000, true, "1000"},
		{0, false, "0"},
	}
	for _, tc := range cases {
		if got := formatGiftCredits(tc.value, tc.spanish); got != tc.want {
			t.Fatalf("formatGiftCredits(%v, %v) = %q, want %q", tc.value, tc.spanish, got, tc.want)
		}
	}
}
