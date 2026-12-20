package goals

import (
	"context"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// channel is one active channel_goals document during a pass.
type channel struct {
	id   string
	st   state
	err  error
	rows []progress
	live *liveState
	// hot channels change without a counted write and are settled every poll.
	hot, missed, behind bool
	due                 int64
}

func (c *channel) fail(err error) {
	if c.err == nil {
		c.err = err
	}
}

func (c *channel) assign(row *progress, total any) {
	n, err := integer(total, 0, maxSafe)
	if err != nil {
		c.fail(err)
		return
	}
	row.current = n
}

func (c *channel) goals() map[string]bool {
	ids := make(map[string]bool, len(c.st.Goals))
	for _, g := range c.st.Goals {
		ids[g.ID] = true
	}
	return ids
}

func present(raw bson.Raw, key string) bool {
	_, err := raw.LookupErr(key, "0")
	return err == nil
}

// decode returns nil for an active document whose ID is not a string.
func decode(raw bson.Raw) (*channel, bool) {
	if !present(raw, "goals") && !present(raw, "twitchActions") {
		return nil, false
	}
	id, ok := raw.Lookup("_id").StringValueOK()
	if !ok {
		return nil, true
	}
	c := &channel{id: id}
	c.fail(bson.Unmarshal(raw, &c.st))
	return c, true
}

// prepare resolves progress before any claim. A pair whose rows all fall in
// the goal's window takes its scanned sum; known says rows holds every row of
// this channel. Other windows and ledgers are read in batches afterwards.
func (c *channel) prepare(rows map[string]*summary, known bool, now int64, totals *[]need, ledgers *[2][]need) {
	c.rows = make([]progress, 0, len(c.st.Goals))
	seen := make(map[string]bool, len(c.st.Goals))
	for _, g := range c.st.Goals {
		row := progress{goal: g}
		key := g.ID
		switch g.Mode {
		case "monthly":
			zone, err := location(g.TimeZone)
			if err == nil {
				var current period
				current, err = month(monthKey(now, zone), zone)
				row.zone, row.period = zone, &current
				key += ":" + current.key
			}
			if err != nil {
				c.fail(err)
				return
			}
		case "total", "fixed":
		default:
			c.hot = true // rolling windows, ledgers and unknown modes move without a write
		}
		c.hot = c.hot || seen[g.ID]
		seen[g.ID] = true
		if previous, ok := c.st.Outcomes[key]; ok {
			if previous.ActionStatus == "running" && now-previous.At > 300000 {
				previous.ActionStatus = "unknown"
			}
			row.previous = &previous
		}
		c.rows = append(c.rows, row)
	}
	c.hot = c.hot || len(c.st.TwitchActions) > 0
	for i := range c.rows {
		row := &c.rows[i]
		scanned := rows[row.ID]
		switch {
		case row.Mode == "current":
			if row.Metric == "follows" {
				ledgers[0] = append(ledgers[0], need{c, i})
			} else {
				ledgers[1] = append(ledgers[1], need{c, i})
			}
		case !known || scanned != nil && !scanned.covers(row, now):
			*totals = append(*totals, need{c, i})
		case scanned != nil:
			c.assign(row, scanned.sum)
		}
	}
}

// classify records what can change a cold channel without a counted write:
// starts, fixed ends and month ends of goals that are still open.
func (c *channel) classify(rows map[string]*summary, now int64) {
	c.due = never
	if c.err != nil {
		c.hot = true
	}
	if c.hot {
		return
	}
	for _, r := range c.rows {
		if scanned := rows[r.ID]; scanned != nil && scanned.expiring > 0 {
			c.hot = true
			return
		}
		switch {
		case r.period != nil:
			c.due = min(c.due, r.period.end)
		case r.previous != nil || r.latched:
		default:
			if now < r.StartsAt {
				c.due = min(c.due, r.StartsAt)
			}
			if r.Mode == "fixed" && now < r.EndsAt {
				c.due = min(c.due, r.EndsAt)
			}
		}
	}
	if c.missed || c.behind {
		c.due = now
	}
}

// evaluate settles channels in order, each isolated from the others' errors.
// known supplies a channel's rows when they are proven complete.
func (p *Pass) evaluate(ctx context.Context, chans []*channel, known func(*channel) (map[string]*summary, bool), now int64) core.Outcome {
	var totals []need
	var ledgers [2][]need
	var twitch []*channel
	for _, c := range chans {
		if c.err == nil {
			rows, ok := known(c)
			c.prepare(rows, ok, now, &totals, &ledgers)
		}
		if c.err == nil && len(c.st.TwitchActions) > 0 {
			twitch = append(twitch, c)
		}
	}
	p.s.totals(ctx, totals, now)
	p.s.ledgers(ctx, ledgers)
	p.s.lives(ctx, twitch)
	var out core.Outcome
	for _, c := range chans {
		if p.stop.Err() != nil {
			break
		}
		finish := core.BeginWorkerItem(p.env, time.Time{})
		err := c.err
		if err == nil {
			err = p.settle(ctx, c, now)
		}
		finish(err)
		if err != nil {
			c.fail(err)
			p.env.Log.Error("Goal evaluation failed", core.Fields{"channel": c.id})
			out.Failed = true
		} else {
			out.Events++
		}
		p.ready = p.ready || c.behind
		rows, _ := known(c)
		c.classify(rows, now)
	}
	return out
}

func (p *Pass) settle(ctx context.Context, c *channel, now int64) error {
	run := &settlement{store: p.s, channel: c.id, revision: c.st.Revision, now: now, deliver: p.deliver}
	defer func() { c.missed, c.behind = run.missed, run.behind }()
	for i := range c.rows {
		row := &c.rows[i]
		if row.period != nil {
			if err := run.closeMonth(ctx, *row, c.st); err != nil {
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
		claimed, err := run.claim(ctx, run.filter(row.ID), nil, key, row.ID, phase, row.previous, row.Actions.selectFor(phase), "")
		if err != nil {
			return err
		}
		row.latched = claimed
	}
	return run.twitch(ctx, c.st, c.live)
}
