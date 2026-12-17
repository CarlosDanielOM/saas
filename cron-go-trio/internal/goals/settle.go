package goals

import (
	"context"
	"strings"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Deliver gets the current plan for AST actions. Plain messages bypass AST.
type Deliver func(ctx context.Context, channel, scope, plan string, action Action) error

type settlement struct {
	*store
	channel, planTier string
	revision          int
	now               int64
	deliver           Deliver
}

func (s *store) settle(ctx context.Context, channel string, now int64, deliver Deliver) error {
	tier, err := s.plan(ctx, channel)
	if err != nil {
		return err
	}
	initial, err := s.state(ctx, channel)
	if err != nil {
		return err
	}
	rows, err := s.snapshot(ctx, channel, initial, now)
	if err != nil {
		return err
	}
	latest, err := s.state(ctx, channel, options.FindOne().SetProjection(bson.M{"monthlyCursors": 1, "outcomes": 1, "twitchActions": 1}))
	if err != nil {
		return err
	}
	run := settlement{s, channel, tier, initial.Revision, now, deliver}
	for _, row := range rows {
		if row.period != nil {
			if err := run.closeMonth(ctx, row, latest); err != nil {
				return err
			}
		}
		phase := row.next(now)
		if phase == "" {
			continue
		}
		key := row.ID
		if row.period != nil {
			key += ":" + row.period.key
		}
		if err := run.claim(ctx, run.filter(row.ID), nil, key, row.ID, phase, row.previous, row.Actions.selectFor(phase), ""); err != nil {
			return err
		}
	}
	return run.twitch(ctx, latest)
}

func (r progress) next(now int64) string {
	old := r.previous
	if old != nil && (old.ActionStatus == "running" || r.Mode != "rolling") {
		return ""
	}
	if r.Mode != "monthly" && now < r.StartsAt {
		return ""
	}
	completed := old != nil && old.Phase == "completed"
	if r.current >= r.Target {
		if !completed {
			return "completed"
		}
		return ""
	}
	if r.Mode == "fixed" && now >= r.EndsAt || r.Mode == "rolling" && completed {
		return "failed"
	}
	return ""
}

func (s settlement) filter(id string) bson.M {
	f := bson.M{"_id": s.channel, "revision": s.revision}
	if id != "" {
		f["goals.id"] = id
	}
	return f
}

// Close at most one missed month, atomically advancing the cursor. The
// current month's completion can still be claimed during the same pass.
func (s settlement) closeMonth(ctx context.Context, row progress, latest state) error {
	cursor, found := latest.MonthlyCursors[row.ID]
	if !found {
		cursor = monthKey(row.CreatedAt, row.zone)
	}
	if cursor >= row.period.key {
		return nil
	}
	closed, err := month(cursor, row.zone)
	if err != nil {
		return err
	}
	path := "monthlyCursors." + row.ID
	filter := s.filter(row.ID)
	if found {
		filter[path] = cursor
	} else {
		filter[path] = bson.M{"$exists": false}
	}
	set := bson.M{path: closed.next}
	key := row.ID + ":" + cursor
	if _, exists := latest.Outcomes[key]; exists {
		_, err = s.sets.UpdateOne(ctx, filter, bson.M{"$set": set})
		return err
	}
	total, err := s.total(ctx, s.channel, row.goal, s.now, &closed)
	if err != nil {
		return err
	}
	phase := "failed"
	if total >= row.Target {
		phase = "completed"
	}
	action := row.Actions.selectFor(phase)
	reason := ""
	if action != nil && closed.next < row.period.key {
		reason = "historical_catchup"
	}
	return s.claim(ctx, filter, set, key, row.ID, phase, nil, action, reason)
}

func (s settlement) twitch(ctx context.Context, current state) error {
	if len(current.TwitchActions) == 0 {
		return nil
	}
	live, err := s.readLive(ctx, s.channel)
	if err != nil {
		return err
	}
	var goals []any
	if live != nil {
		goals = doc.Array(live.State, "goals")
	}
	known := map[string]bool{}
	for _, g := range goals {
		known["twitch:"+doc.String(g, "id")] = true
	}
	unset := bson.M{}
	for key, old := range current.Outcomes {
		if strings.HasPrefix(key, "twitch:") && !known[key] && s.now-old.At > (30*24*time.Hour).Milliseconds() {
			unset["outcomes."+key] = 1
		}
	}
	if len(unset) > 0 {
		if _, err := s.sets.UpdateOne(ctx, bson.M{"_id": s.channel}, bson.M{"$unset": unset}); err != nil {
			return err
		}
	}
	for _, g := range goals {
		kind, key := doc.String(g, "type"), "twitch:"+doc.String(g, "id")
		if _, ok := current.Outcomes[key]; ok {
			continue
		}
		for _, rule := range current.TwitchActions {
			if rule.Type != kind {
				continue
			}
			phase, action, reason := s.twitchAction(doc.Map(g), rule)
			if action != nil {
				if err := s.claim(ctx, s.filter(""), nil, key, "twitch-"+kind, phase, nil, action, reason); err != nil {
					return err
				}
			}
			break
		}
	}
	return nil
}

func (s settlement) twitchAction(g bson.M, r rule) (string, *Action, string) {
	phase, when := "completed", doc.String(g, "reachedAt")
	if when == "" {
		if g["phase"] != "ended" || g["achieved"] != false || doc.String(g, "aboveSeenAt") != "" {
			return "", nil, ""
		}
		phase, when = "failed", doc.String(g, "endedAt")
	}
	action := r.Actions.selectFor(phase)
	at, ok := doc.ParseISO(when)
	if action == nil || !ok || at.UnixMilli() < action.ArmedAt {
		return "", nil, ""
	}
	reason := ""
	switch {
	case phase == "completed" && g["reachedBy"] != "event":
		reason = "not_seen"
	case s.now-at.UnixMilli() > (6 * time.Hour).Milliseconds():
		reason = "historical_catchup"
	case s.planTier == billing.Free && (r.Type == "new_bit" || r.Type == "new_cheerer"):
		reason = "plan"
	}
	return phase, action, reason
}

// Claim the transition before sending. A delivery error is terminal, even
// when its result is ambiguous. A late finish cannot update a newer sequence.
func (s settlement) claim(ctx context.Context, filter, set bson.M, key, scope, phase string, previous *outcome, action *Action, reason string) error {
	path := "outcomes." + key
	sequence := int64(1)
	if previous == nil {
		filter[path+".sequence"] = bson.M{"$exists": false}
	} else {
		filter[path+".sequence"] = number(previous.Sequence)
		sequence += previous.Sequence
	}
	result := bson.M{"phase": phase, "sequence": number(sequence), "at": number(s.now), "actionStatus": "none"}
	if reason != "" {
		result["actionSuppressed"] = reason
	} else if action != nil {
		result["actionStatus"] = "running"
	}
	if set == nil {
		set = bson.M{}
	}
	set[path] = result
	claimed, err := s.sets.UpdateOne(ctx, filter, bson.M{"$set": set})
	if err != nil || claimed.ModifiedCount == 0 || action == nil || reason != "" {
		return err
	}
	var tier string
	if action.Type != "message" {
		tier, err = s.plan(ctx, s.channel)
	}
	if err == nil {
		err = s.deliver(ctx, s.channel, scope, tier, *action)
	}
	status := "finished"
	if err != nil {
		status = "error"
		s.env.Log.Error("Goal action failed", core.Fields{"channel": s.channel, "goal": scope, "sequence": sequence})
	}
	_, err = s.sets.UpdateOne(ctx, bson.M{"_id": s.channel, path + ".sequence": number(sequence), path + ".actionStatus": "running"},
		bson.M{"$set": bson.M{path + ".actionStatus": status}})
	return err
}
