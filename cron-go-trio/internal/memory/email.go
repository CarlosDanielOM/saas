package memory

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/email"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func (c *Client) notify(ctx context.Context, in Input, s *stream, d decision, a applied) error {
	if err := in.check(ctx); err != nil {
		return err
	}
	user, err := c.repo.one(ctx, "users", bson.M{"accounts.id": in.ChannelID, "accounts.type": "twitch"}, nil)
	if err != nil {
		return err
	}
	address := ""
	for _, account := range doc.Array(user, "accounts") {
		if doc.String(account, "type") == "twitch" && doc.String(account, "id") == in.ChannelID {
			if doc.Bool(account, "actived") {
				address = first(doc.String(user, "email"), doc.String(account, "email"))
			}
			break
		}
	}
	if address == "" {
		return nil
	}
	lang := "en"
	if doc.String(user, "language") == "es" {
		lang = "es"
	}
	recap := d.recap
	if doc.RuneCount(recap) > 300 {
		recap = doc.TrimSpace(doc.LimitRunes(recap, 300)) + "..."
	}
	count := 0
	for _, r := range a.results {
		kind := doc.String(r, "action")
		if doc.String(r, "status") == "applied" && (kind == "edit" || kind == "create") {
			count++
		}
	}
	row := s.session
	viewers := make([]float64, 0, len(s.snapshots))
	for _, snapshot := range s.snapshots {
		viewers = append(viewers, doc.Float(snapshot, "viewers"))
	}
	name := strings.ReplaceAll(url.QueryEscape(s.channelName), "+", "%20")
	msg := email.RenderStreamSummary("DomDimaBot <summaries@notifications.domdimabot.com>", address, email.StreamSummaryParams{
		StreamerName: s.channelName, Language: lang, StreamDate: streamDate(doc.Time(row, "started_at"), lang),
		StreamDuration: doc.Float(row, "duration_minutes"), Viewers: viewers, Headline: d.headline, RecapSnippet: recap, Highlights: d.highlights, MemoryCount: count,
		FullSummaryLink: c.dashboard + "/" + name + "/modules/stream-summaries", DashboardLink: c.dashboard,
		Stats: email.StreamSummaryStats{
			AverageViewers: doc.Float(row, "average_viewers"),
			PeakViewers:    doc.Float(row, "peak_viewers"),
			Follows:        doc.Float(row, "follows"),
			Subs:           doc.Float(row, "subs"),
			Bits:           doc.Float(row, "bits"),
			Donations:      doc.Float(row, "donations"),
		},
	})
	if err := in.check(ctx); err != nil {
		return err
	}
	_, err = c.send(ctx, msg)
	return err
}

func streamDate(t time.Time, lang string) string {
	t = t.UTC()
	if lang == "es" {
		if t.IsZero() {
			return "Stream Reciente"
		}
		weekday := []string{"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"}
		month := []string{"", "enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"}
		return fmt.Sprintf("%s, %d de %s de %d", weekday[t.Weekday()], t.Day(), month[t.Month()], t.Year())
	}
	if t.IsZero() {
		return "Recent Stream"
	}
	return t.Format("Monday, January 2, 2006")
}
