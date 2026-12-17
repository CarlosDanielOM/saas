package memory

import (
	"regexp"
	"strings"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type Badge struct{ SetID, ID string }
type ChatInput struct {
	ChannelID, UserID, Username, Message string
	Badges                               []Badge
	Timestamp                            int64
}

func inferSource(in ChatInput) string {
	if in.UserID != "" && in.UserID == in.ChannelID {
		return "streamer"
	}
	for _, badge := range in.Badges {
		switch strings.ToLower(first(badge.SetID, badge.ID)) {
		case "moderator", "lead_mod", "lead_moderator", "mod":
			return "mod"
		}
	}
	return "chat"
}

var (
	noisy      = regexp.MustCompile(`(?i)https?://|^[@#]\w`)
	preference = regexp.MustCompile(`(?i)my favorite|i love|i like|i prefer|me encanta|me gusta|prefiero|mi favorito|odio|i hate`)
	favorite   = regexp.MustCompile(`(?i)my favorite|mi favorito`)
	boundary   = regexp.MustCompile(`(?i)don'?t|do not|stop|never|no quiero|no me gusta|no hables|no menciones|prohibido`)
	lore       = regexp.MustCompile(`(?i)in this channel|en este canal|aqui siempre|here we always|as we always|como siempre`)
	joke       = regexp.MustCompile(`(?i)jaj+a+|lol+|lmao+|xd+|inside joke|meme del canal|joke of the day`)
	userFact   = regexp.MustCompile(`(?i)^(i am|i'm|soy|me llamo|my name is)\s+`)
)

// ExtractMemoryCandidate is the standalone chat heuristic. Scheduled
// summaries use only the model's proposals, as in the TypeScript worker.
func ExtractMemoryCandidate(in ChatInput, now time.Time) bson.M {
	text := strings.Join(strings.FieldsFunc(in.Message, doc.IsJSSpace), " ")
	if strings.HasPrefix(text, "!") || doc.RuneCount(text) < 12 || noisy.MatchString(text) {
		return nil
	}
	source := inferSource(in)
	boost := map[string]float64{"streamer": .1, "mod": .05}[source]
	at := in.Timestamp
	if at == 0 {
		at = now.Unix()
	}
	kind, risk, base, summary := "", "low", 0.0, ""
	subject := bson.M{"scope": "user", "username": doc.TrimSpace(in.Username), "userID": doc.TrimSpace(in.UserID)}
	switch {
	case preference.MatchString(text):
		kind, base, summary = "preference", .78, in.Username+" preference: "
		if favorite.MatchString(text) {
			base = .88
		}
	case boundary.MatchString(text):
		kind, risk, base, summary = "boundary", "medium", .74, "Boundary request from "+in.Username+": "
	case lore.MatchString(text):
		kind, base, summary = "channel_lore", .8, "Channel lore note: "
		subject = bson.M{"scope": "channel"}
	case joke.MatchString(text):
		kind, base, summary = "running_joke", .7, "Potential running joke: "
		subject = bson.M{"scope": "channel"}
	case userFact.MatchString(text):
		kind, risk, base, summary = "known_user_fact", "medium", .73, "Known user fact from "+in.Username+": "
	default:
		return nil
	}
	return bson.M{
		"type":       kind,
		"risk":       risk,
		"confidence": min(.99, base+boost),
		"content":    text,
		"summary":    summary + text,
		"subject":    subject,
		"source":     source,
		"timestamp":  doc.NumberValue(float64(at)),
	}
}
