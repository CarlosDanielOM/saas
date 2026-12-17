package functions

import (
	"context"
	"math"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/overlays"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type interactionOption struct {
	ID    string  `json:"id"`
	Title string  `json:"title"`
	Value float64 `json:"value"`
	Users float64 `json:"users"`
}
type interactionSnapshot struct {
	Kind    string              `json:"kind"`
	ID      string              `json:"id"`
	Title   string              `json:"title"`
	Status  string              `json:"status"`
	Options []interactionOption `json:"options"`
	Winner  *string             `json:"winnerId"`
	Started int64               `json:"startedAt"`
	Ends    *int64              `json:"endsAt"`
	At      int64               `json:"at"`
}

func registerInteraction(r *ast.Registry, d Deps) error {
	return twitchRegister(r, interactionCatalog, func(c *ast.Call) (ast.Value, error) {
		kind, field, _ := strings.Cut(c.Name, ".")
		value, err := c.Exec.SharedRead(c.Ctx, "interaction:"+kind, func(context.Context) (any, error) {
			now := d.Env.Clock.Now()
			if event := interactionEvent(c.Exec, kind, now); event != nil {
				return event, nil
			}
			return interactionRead(c, d, kind, now.UnixMilli()), nil
		})
		if err != nil {
			return nil, err
		}
		return value.(*interactionSnapshot).read(field, ast.Trim(join(c, 0))), nil
	})
}

func interactionEvent(ec *ast.ExecutionContext, kind string, now time.Time) *interactionSnapshot {
	prefix := "channel." + kind + "."
	eventType := doc.String(ec.EventsubData, "type")
	phases := []string{"progress", "begin"}
	if eventType != "" {
		if !strings.HasPrefix(eventType, prefix) {
			return nil
		}
		phases = []string{strings.TrimPrefix(eventType, prefix)}
	} else {
		if doc.Array(ec.EventData, channelChoices(kind)) == nil {
			return nil
		}
		if kind == "prediction" && doc.Truthy(ec.EventData["locked_at"]) {
			phases = append([]string{"lock"}, phases...)
		}
		if _, ok := ec.EventData["status"].(string); ok {
			phases = append([]string{"end"}, phases...)
		}
	}
	for _, phase := range phases {
		row, err := overlays.ParseInteraction(prefix+phase, bson.M(ec.EventData), doc.ISOTime(now), "snapshot")
		if err != nil {
			continue
		}
		s := &interactionSnapshot{ID: doc.String(row, "id"), Kind: kind, Title: doc.String(row, "title"), Started: doc.Time(row, "startedAt").UnixMilli(), At: now.UnixMilli(), Status: doc.String(row, "phase")}
		switch s.Status {
		case "active":
			end := doc.Time(row, "deadline").UnixMilli()
			s.Ends = &end
		case "locked", "canceled":
		default:
			s.Status = "ended"
		}
		if winner := doc.String(row, "winnerId"); winner != "" {
			s.Winner = &winner
		}
		field := "votes"
		if kind == "prediction" {
			field = "points"
		}
		for _, o := range doc.Array(row, "choices") {
			s.Options = append(s.Options, interactionOption{doc.String(o, "id"), doc.String(o, "title"), doc.Float(o, field), doc.Float(o, "users")})
		}
		return s
	}
	return nil
}

func interactionCount(v any) float64 {
	n := doc.Number(v)
	if n > 0 && n <= 9007199254740991 && math.Trunc(n) == n {
		return n
	}
	return 0
}

func interactionFromHelix(kind string, row bson.M, missing bool, now int64) *interactionSnapshot {
	s := &interactionSnapshot{Kind: kind, Status: "unavailable", At: now, Options: []interactionOption{}}
	if missing {
		s.Status = "none"
		return s
	}
	choices := doc.Array(row, channelChoices(kind))
	if doc.String(row, "id") == "" || choices == nil {
		return s
	}
	s.ID, s.Title = doc.String(row, "id"), doc.String(row, "title")
	start, length, field := "started_at", "duration", "votes"
	status := strings.ToUpper(doc.String(row, "status"))
	s.Status = "canceled"
	if status == "ACTIVE" {
		s.Status = "active"
	}
	if kind == "poll" {
		if status == "COMPLETED" || status == "TERMINATED" || status == "ARCHIVED" {
			s.Status = "ended"
		}
	} else {
		start, length, field = "created_at", "prediction_window", "channel_points"
		if status == "LOCKED" {
			s.Status = "locked"
		} else if status == "RESOLVED" {
			s.Status = "ended"
		}
	}
	if t, ok := doc.ParseISO(doc.String(row, start)); ok {
		s.Started = t.UnixMilli()
	}
	if n := doc.Number(row, length); s.Status == "active" && s.Started > 0 && n > 0 && !math.IsInf(n, 0) {
		end := s.Started + int64(n*1000)
		s.Ends = &end
	}
	for _, o := range choices {
		option := interactionOption{ID: doc.String(o, "id"), Title: doc.String(o, "title"), Value: interactionCount(doc.Get(o, field))}
		if kind == "prediction" {
			option.Users = interactionCount(doc.Get(o, "users"))
			if winner, ok := row["winning_outcome_id"].(string); ok && s.Status == "ended" && option.ID == winner {
				s.Winner = &winner
			}
		}
		s.Options = append(s.Options, option)
	}
	return s
}

func (s *interactionSnapshot) total() float64 {
	var total float64
	for _, v := range s.Options {
		total += v.Value
	}
	return total
}

func (s *interactionSnapshot) find(ref string) *interactionOption {
	if ref == "" {
		return nil
	}
	for i, v := range s.Options {
		if v.Title == ref {
			return &s.Options[i]
		}
	}
	for i, v := range s.Options {
		if ast.Lower(ast.Trim(v.Title)) == ast.Lower(ref) {
			return &s.Options[i]
		}
	}
	if len(ref) <= 2 && channelDigits.MatchString(ref) {
		if n, _ := strconv.Atoi(ref); n > 0 && n <= len(s.Options) {
			return &s.Options[n-1]
		}
	}
	return nil
}

func (s *interactionSnapshot) read(field, ref string) string {
	switch field {
	case "title":
		return s.Title
	case "status":
		return s.Status
	case "total":
		return doc.FormatNumber(s.total())
	case "points", "users", "votes":
		option := s.find(ref)
		if option == nil {
			return ""
		}
		if field == "users" {
			return doc.FormatNumber(option.Users)
		}
		return doc.FormatNumber(option.Value)
	case "values", "options":
		var values []any
		for _, v := range s.Options {
			if field == "values" {
				values = append(values, v.Value)
			} else {
				values = append(values, v.Title)
			}
		}
		if len(values) > 0 {
			out, _ := doc.MarshalString(values)
			return out
		}
	case "result", "tied":
		if s.Kind == "prediction" {
			if s.Status == "ended" && s.Winner != nil {
				for _, v := range s.Options {
					if v.ID == *s.Winner {
						return v.Title
					}
				}
			}
			return ""
		}
		if s.Status != "active" && s.Status != "locked" && s.Status != "ended" {
			return ""
		}
		var leaders []string
		top := math.Inf(-1)
		for _, v := range s.Options {
			if v.Value > top {
				leaders = nil
				top = v.Value
			}
			if v.Value == top {
				leaders = append(leaders, v.Title)
			}
		}
		if field == "result" && len(leaders) == 1 {
			return leaders[0]
		}
		if field == "tied" && len(leaders) > 1 {
			out, _ := doc.MarshalString(leaders)
			return out
		}
	}
	return ""
}
