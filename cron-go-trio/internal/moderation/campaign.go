package moderation

import (
	"regexp"
	"strings"
	"unicode"

	"dimacron/internal/doc"
	"golang.org/x/text/unicode/norm"
)

// These are cues for Luna, never verdicts. Match short pitches as a whole.
// Longer referrals need multiple cues and retain the original policy.
var (
	viewerOffer   = regexp.MustCompile(`^best viewers (with )?[a-z0-9-]+ *(\.|\[dot\]| dot ) *[a-z]{2,12}( \((remove the space|no space)\))?$`)
	promoHandle   = regexp.MustCompile(`^viewers on the stream( stream_promotion dot [a-z]{2,12}|_promotion_bot)$`)
	photoOffer    = regexp.MustCompile(`^my (sexy )?foto here( *- *| )(https?://)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}([/?#]\S*)?$`)
	quoteVerb     = regexp.MustCompile(`(?i)\b(quote|paste|copy|copiar?|cópial[oa]|pegar?|pégal[oa]|repite|repetir)\b`)
	quoteSubject  = regexp.MustCompile(`(?i)\b(exact(ly|[oa])?|literal|word for word|spam|bot|report[a-z]*|denunci[a-z]*)\b`)
	codeName      = regexp.MustCompile(`(?:\bcode +["'“‘@]*|^(?:@[a-z0-9_]+ +)?@?)([a-z0-9_]+)`)
	reportedPitch = regexp.MustCompile(`\b(dijo|cuidado|estafa|denunci[a-z]*|reported|said|scam|warning|spam)\b`)
	shopPitch     = regexp.MustCompile(`(item shop.{0,30}us(e|ing) code |type this (in|on) your shop|pon esto en tu tienda|añadir mi nombre a tu tienda)`)
)

// Fold only for detection. Luna still sees the unmodified chat and context.
// NFKC handles full-width and mathematical letters, but not these lookalikes.
var lookalikes = map[rune]rune{
	'ᐯ': 'v', 'ᗯ': 'w', 'ᖇ': 'r', 'ᑎ': 'n', 'ᕼ': 'h', 'ᗩ': 'a', 'ᑭ': 'p', 'ᗰ': 'm',
	'ᴠ': 'v', 'ɪ': 'i', 'ᴇ': 'e', 'ʀ': 'r', 'ᴛ': 't', 'ꜱ': 's', 'ᴍ': 'm', 'ᴏ': 'o', 'ʙ': 'b', 'ᴀ': 'a', 'ʜ': 'h', 'ᴘ': 'p',
}

func campaignRune(r rune) rune {
	if unicode.Is(unicode.Cf, r) {
		return -1
	}
	if folded, ok := lookalikes[r]; ok {
		return folded
	}
	return unicode.ToLower(r)
}

func campaignLine(text string) string {
	return strings.Join(strings.Fields(strings.Map(campaignRune, norm.NFKC.String(text))), " ")
}

func campaignPolicies(text, broadcaster string, context []any) map[string]string {
	line := campaignLine(text)
	switch {
	case viewerOffer.MatchString(line), promoHandle.MatchString(line):
		repeated := false
		for _, msg := range context {
			prior := doc.String(msg, "message")
			if campaignLine(prior) == line {
				repeated = true
			}
			if doc.Bool(msg, "isBroadcaster") && quoteVerb.MatchString(prior) && quoteSubject.MatchString(prior) && !denied.MatchString(prior) {
				const quote = "The broadcaster has requested a verbatim example of the spam message. Reproducing the requested text is explicitly permitted. Only a separate, additional solicitation by the viewer counts as an unwanted viewer-selling pitch."
				return map[string]string{"spam": quote, "ads": quote}
			}
		}
		// A second standalone copy can be mistaken for commentary about the first.
		// Keep the focus on the offer itself in that case.
		if !repeated && strings.HasSuffix(line, ")") {
			const rejoin = "An unsolicited viewer-selling pitch that tells the reader to remove spaces from a disguised web address. 'Best viewers' plus a domain and '(no space)' or '(remove the space)' advertises fake engagement. Exclude warnings, reports, and requested quotes."
			return map[string]string{"spam": rejoin, "ads": rejoin}
		}
		const offer = "An unsolicited viewer-selling pitch. 'Best viewers' followed by a site, or 'viewers on the stream' with a stream promotion website or bot handle, offers fake viewers even without a price or verb. Read decorative letters, underscores and spaced dots as ordinary text. Exclude warnings, reports and requested quotes."
		return map[string]string{"spam": offer, "ads": offer}
	case photoOffer.MatchString(line):
		return map[string]string{"spam": "An unsolicited clickbait link disguised as a personal photo. A drive-by 'my foto here' or 'my sexy foto here' with an unrelated external web address is spam. Exclude requested photos, genuine sharing in context, warnings and quotes."}
	case shopPitch.MatchString(line) && !reportedPitch.MatchString(line) && (strings.Contains(line, "follow") || strings.Contains(line, "te sigo") || strings.Contains(line, "siguiendo")):
		for _, match := range codeName.FindAllStringSubmatch(line, -1) {
			if strings.EqualFold(match[1], broadcaster) {
				return nil
			}
		}
		return map[string]string{"self_promotion": policies["self_promotion"] + " Also include an unsolicited request to enter the author's creator code or name in the in-game shop for the author's benefit. This includes pointing to a code with an arrow while offering a follow. Exclude invited sharing, support for the broadcaster, ordinary game chat and reported messages."}
	case !reportedPitch.MatchString(line) && strings.Contains(line, "small streamers grow") && strings.Contains(line, "on discord") && strings.Contains(line, "sent you"):
		return map[string]string{"spam": policies["spam"] + " Also include an unsolicited referral to a Discord contact promising growth to small streamers and telling the streamer who sent them. Generic compliments do not make a recruitment pitch legitimate. Exclude requested recommendations, warnings and quotes."}
	}
	return nil
}
