package gifts

import (
	"math"
	"strconv"
	"strings"
)

// sanitizeGiftLogin mirrors `value.replace(/[^a-z0-9_]/gi, ”).slice(0, 25)`.
// Only ASCII login characters survive, so slicing is byte-safe and never
// emulates UTF-16 code units.
func sanitizeGiftLogin(value string) string {
	var out strings.Builder
	count := 0
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
			if count >= 25 {
				break
			}
			out.WriteByte(ch)
			count++
		}
	}
	return out.String()
}

// formatGiftCredits mirrors Intl.NumberFormat('en-US' | 'es-ES').format for
// the finite numeric values stored on gifts. en-US groups with commas; es-ES
// groups with dots (and does not group four-digit numbers, matching CLDR
// minimumGroupingDigits=2). UTF-8 digits are not rewritten or padded.
func formatGiftCredits(value float64, spanish bool) string {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "NaN"
	}
	negative := value < 0
	abs := math.Abs(value)
	// Intl.NumberFormat's default maximumFractionDigits is 3.
	rounded := math.Round(abs*1000) / 1000
	integerPart := math.Floor(rounded)
	fraction := rounded - integerPart
	integerText := strconv.FormatFloat(integerPart, 'f', 0, 64)
	grouped := groupNumber(integerText, spanish)
	if fraction > 0 {
		fractionText := strings.TrimRight(strconv.FormatFloat(fraction, 'f', 3, 64), "0")
		fractionText = strings.TrimPrefix(fractionText, "0.")
		if fractionText != "" {
			if spanish {
				grouped += "," + fractionText
			} else {
				grouped += "." + fractionText
			}
		}
	}
	if negative && grouped != "0" {
		return "-" + grouped
	}
	return grouped
}

func groupNumber(digits string, spanish bool) string {
	if len(digits) <= 3 {
		return digits
	}
	if spanish && len(digits) <= 4 {
		return digits
	}
	separator := byte(',')
	if spanish {
		separator = '.'
	}
	var out strings.Builder
	first := len(digits) % 3
	if first == 0 {
		first = 3
	}
	out.WriteString(digits[:first])
	for i := first; i < len(digits); i += 3 {
		out.WriteByte(separator)
		out.WriteString(digits[i : i+3])
	}
	return out.String()
}

// GiftAnnouncement mirrors giftAnnouncement from credit_gifts.ts. Login text
// is sanitized to ASCII before interpolation; credits use locale grouping.
func GiftAnnouncement(gift Gift, language string) string {
	buyer := sanitizeGiftLogin(gift.BuyerLogin)
	recipient := sanitizeGiftLogin(gift.RecipientLogin)
	spanish := language == "es"
	credits := formatGiftCredits(gift.Credits, spanish)
	if spanish {
		return "🎁 @" + buyer + " regaló " + credits + " créditos permanentes de IA a @" + recipient + ". ¡Ya están disponibles! ¡Gracias!"
	}
	return "🎁 @" + buyer + " gifted " + credits + " permanent AI credits to @" + recipient + ". The credits are ready to use. Thank you!"
}

func recipientLanguage(user *User) string {
	if user != nil && user.Language == "es" {
		return "es"
	}
	return "en"
}
