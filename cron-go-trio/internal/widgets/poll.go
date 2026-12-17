package widgets

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type choice struct {
	ID     string
	Votes  float64
	Points float64 `json:"channel_points_votes"`
}
type poll struct {
	ID, Title, Status string
	Choices           []choice
}
type readPoll func(ctx context.Context, channel, id string) *poll

// Renderer evaluates one authored poll command with the channel and pack scope.
type Renderer func(ctx context.Context, channel, pack, source string) (string, error)

func twitchPoll(client *twitch.Client) readPoll {
	return func(ctx context.Context, channel, id string) *poll {
		cred, err := client.StreamerCredential(ctx, channel, "")
		if err != nil {
			return nil
		}
		q := url.Values{"broadcaster_id": {channel}}
		if id != "" {
			q.Set("id", id)
		}
		res, err := client.Helix(ctx, cred, twitch.Request{Path: "polls", Query: q})
		if err != nil {
			return nil
		}
		return decodePoll(res, id)
	}
}

func decodePoll(res *twitch.Response, id string) *poll {
	var body struct {
		Data  []poll
		Error any
	}
	if !res.OK() || res.Decode(&body) != nil || doc.Truthy(body.Error) || len(body.Data) == 0 {
		return nil
	}
	selected := &body.Data[0]
	if id == "" {
		for i := range body.Data {
			if body.Data[i].Status == "ACTIVE" {
				selected = &body.Data[i]
				break
			}
		}
	}
	if selected.Choices == nil {
		return nil
	}
	return selected
}

func pollSource(state bson.M) string {
	label := "Card"
	if doc.String(state, "config.language") == "es" {
		label = "Carta"
	}
	points := int64(0)
	if doc.Bool(state, "run.joker") {
		points = doc.Int(state, "config.jokerPointsPerVote")
	} else if doc.Bool(state, "config.channelPointsVoting") {
		points = doc.Int(state, "config.channelPointsPerVote")
	}
	options := fmt.Sprintf("%[1]s 1/%[1]s 2/%[1]s 3/%[1]s 4/%[1]s 5", label)
	arg := fmt.Sprintf("%s;%s;%d;%d", doc.String(state, "run.pollTitle"), options, doc.Int(state, "config.pollSeconds"), points)
	quoted, _ := doc.MarshalString(arg)
	return "$(start.poll " + quoted + ")"
}

// Only the winner of the timed transition may create. A timed-out
// poll-starting run may recover a lost response but never repeats the AST.
func (w *worker) launch(ctx context.Context, id string, state bson.M, create bool) error {
	run := doc.Map(state, "run")
	if run == nil {
		return errors.New("missing widget poll run")
	}
	save := func(patch bson.M) error {
		filter := bson.M{"_id": id, "state.run.id": run["id"], "state.phase": "poll-starting"}
		_, err := w.store.update(ctx, filter, revisionUpdate(patch))
		return err
	}
	confirm := func() error {
		paid, err := w.store.premium(ctx, id)
		if err != nil || !paid {
			return err
		}
		current := w.poll(ctx, id, "")
		matches := func() bool {
			return current != nil && current.Title == run["pollTitle"] && current.Status != "TERMINATED"
		}
		if !matches() && create {
			text, err := w.render(ctx, id, doc.String(state, "packId"), pollSource(state))
			if err != nil {
				return err
			}
			if doc.TrimSpace(text) != "" {
				return errors.New(doc.LimitRunes(text, 300))
			}
			current = w.poll(ctx, id, "")
		}
		if !matches() || len(current.Choices) != 5 {
			return errors.New("Could not confirm the widget poll. Check Twitch before retrying.")
		}
		ids := bson.A{}
		for _, c := range current.Choices {
			ids = append(ids, c.ID)
		}
		now := w.clock()
		return save(bson.M{
			"state.phase": "polling", "state.run.pollId": current.ID, "state.run.choiceIds": ids,
			"state.run.pollEndsAt": now + doc.Float(state, "config.pollSeconds")*1000,
			"state.run.error":      nil, "state.nextAt": now, "dueAt": now,
		})
	}
	if err := confirm(); err != nil {
		return save(bson.M{"state.phase": "poll-error", "state.run.error": err.Error(), "state.nextAt": nil, "dueAt": nil})
	}
	return nil
}

func pollResult(state bson.M, p *poll, now float64, pick choose) error {
	run := doc.Map(state, "run")
	if p == nil {
		run["error"] = "Poll results temporarily unavailable"
		state["nextAt"] = now + 5000
		return nil
	}
	if p.Status == "TERMINATED" {
		phase(state, "poll-error", nil)
		run["error"] = "The Twitch poll was canceled. No card was revealed."
		return nil
	}
	ids := doc.Array(run, "choiceIds")
	votes, points := make(bson.A, len(ids)), make(bson.A, len(ids))
	valid := p.ID == run["pollId"]
	var tied []int
	best := -1.0
	for i, id := range ids {
		var found bool
		var c choice
		for _, candidate := range p.Choices {
			if candidate.ID == id {
				found = true
				c = candidate
				break
			}
		}
		valid = valid && found
		votes[i], points[i] = doc.NumberValue(c.Votes), doc.NumberValue(c.Points)
		if c.Votes > best {
			best = c.Votes
			tied = nil
		}
		if c.Votes == best {
			tied = append(tied, i)
		}
	}
	if p.Status == "COMPLETED" || p.Status == "ARCHIVED" {
		if !valid {
			phase(state, "poll-error", nil)
			run["error"] = "Unexpected Twitch poll result. No card was revealed."
			return nil
		}
		cards := doc.Array(run, "cards")
		if len(tied) == 0 || len(cards) < len(ids) {
			return errors.New("invalid widget poll cards")
		}
		winner := tied[pick(len(tied))]
		run["winningCard"], run["perkCount"] = winner, cards[winner]
		phase(state, "reveal", now+3500)
	} else {
		state["nextAt"] = now + 3000
	}
	run["votes"], run["channelPointsVotes"], run["error"] = votes, points, nil
	return nil
}
