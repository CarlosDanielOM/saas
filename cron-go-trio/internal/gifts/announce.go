package gifts

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"

	"dimacron/internal/polar"
)

// Mongoose omits undefined $set fields but keeps explicit null and "".
// The typed message ID alone can't distinguish those three cases.
func announcementMessageID(result ChatResult) any {
	if result.MessageID != "" {
		return result.MessageID
	}
	var data struct {
		MessageID polar.Value `json:"message_id"`
	}
	if len(result.Data) != 0 && json.Unmarshal(result.Data, &data) == nil {
		return textOrUndefined(data.MessageID)
	}
	return polar.Undefined
}

// sanitizeLogin keeps ASCII login characters, then at most 25 of them.
func sanitizeLogin(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 25 {
		out = out[:25]
	}
	return out
}

// FormatNumber is Intl.NumberFormat with default options for en-US or es-ES:
// at most 3 fraction digits rounded half away from zero, locale separators,
// and es-ES grouping only from five integer digits (minimumGroupingDigits 2).
func FormatNumber(n float64, language string) string {
	group, decimal, minGroup := ",", ".", 4
	if language == "es" {
		group, decimal, minGroup = ".", ",", 5
	}
	switch {
	case math.IsNaN(n):
		return "NaN"
	case math.IsInf(n, 1):
		return "∞"
	case math.IsInf(n, -1):
		return "-∞"
	}
	negative := math.Signbit(n)
	// ICU rounds the shortest round-trip decimal (1.005 formats as 1.01).
	shortest := strconv.FormatFloat(math.Abs(n), 'f', -1, 64)
	whole, frac, _ := strings.Cut(shortest, ".")
	frac += "0000"
	digits := []byte(whole + frac[:3])
	if frac[3] >= '5' {
		i := len(digits) - 1
		for ; i >= 0 && digits[i] == '9'; i-- {
			digits[i] = '0'
		}
		if i < 0 {
			digits = append([]byte{'1'}, digits...)
		} else {
			digits[i]++
		}
	}
	whole = strings.TrimLeft(string(digits[:len(digits)-3]), "0")
	if whole == "" {
		whole = "0"
	}
	fraction := strings.TrimRight(string(digits[len(digits)-3:]), "0")
	if len(whole) >= minGroup {
		var b strings.Builder
		for i, c := range whole {
			if i > 0 && (len(whole)-i)%3 == 0 {
				b.WriteString(group)
			}
			b.WriteRune(c)
		}
		whole = b.String()
	}
	out := whole
	if fraction != "" {
		out += decimal + fraction
	}
	if negative && out != "0" {
		out = "-" + out
	} else if negative {
		out = "-0"
	}
	return out
}

// Announcement ports giftAnnouncement.
func Announcement(g *Gift, language string) string {
	buyer, recipient := sanitizeLogin(g.BuyerLogin), sanitizeLogin(g.RecipientLogin)
	if language == "es" {
		return "🎁 @" + buyer + " regaló " + FormatNumber(g.Credits, "es") + " créditos permanentes de IA a @" + recipient + ". ¡Ya están disponibles! ¡Gracias!"
	}
	return "🎁 @" + buyer + " gifted " + FormatNumber(g.Credits, "en") + " permanent AI credits to @" + recipient + ". The credits are ready to use. Thank you!"
}
