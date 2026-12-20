package goals

import (
	"cmp"
	"maps"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// The warm proof trusts only the production writer contract:
//
//   - dimabot/src/goals/service.ts creates channel_goals documents at
//     revision 1, increments revision on every configuration change and never
//     deletes a document. Settlement writes outcomes and cursors without it.
//     The document count and the revision sum are both monotone, so when both
//     equal what a pass read, no channel changed configuration since.
//   - goal_contributions rows are insert-only. They disappear only through
//     the expiresAt TTL or the deleteMany that follows removing their goal.
//
// A cold channel has only total, fixed and monthly goals and none of its
// configured goals has an expiring row. With configuration unchanged, the
// rows a scan counted for it can never disappear, so the probe count over all
// rows outside excluded channels and orphaned pairs equals the scanned count
// exactly when no row was added and kept since. An orphan's delayed cleanup or
// a TTL expiry cannot cancel a silent insert, because neither is counted.
// Every other channel is hot: read and settled again on every poll.
const (
	maxChannels = 2000 // active configurations a proof can hold
	maxExcluded = 256  // hot channels and channels without configuration
	maxOrphans  = 64   // unconfigured pairs in cold channels
)

type entry struct {
	goals  map[string]bool     // configured goal IDs
	groups map[string]*summary // their rows at the last scan
	due    int64               // next deadline, settled by time alone
	future int64               // earliest row ahead of the last scan
}

type model struct {
	cfg          config
	revisions    map[string]int
	rows, rescan int64
	filter       bson.M
	cold         map[string]*entry
	hot, skip    map[string]bool
	orphans      map[pair]bool
	// cool: a hot channel settled cleanly; the next scan can make it cold.
	cool bool
}

func build(cfg config, chans []*channel, sc *scan) *model {
	m := &model{cfg: cfg, cold: map[string]*entry{}, hot: map[string]bool{}, skip: map[string]bool{}, orphans: map[pair]bool{}}
	m.revisions = make(map[string]int, len(chans))
	for _, c := range chans {
		m.revisions[c.id] = c.st.Revision
	}
	for id := range sc.groups {
		if _, active := m.revisions[id]; !active {
			m.skip[id] = true
		}
	}
	if !m.update(chans, sc) {
		return nil
	}
	return m
}

// update records evaluated channels. A fresh scan replaces their rows;
// without one a cold channel keeps the rows that the probe just confirmed.
func (m *model) update(chans []*channel, sc *scan) bool {
	fresh := sc.usable()
	m.cool = m.cool && fresh == nil
	for _, c := range chans {
		old := m.cold[c.id]
		if c.hot || fresh == nil && old == nil {
			m.cool = m.cool || !c.hot
			delete(m.cold, c.id)
			m.hot[c.id] = true
			m.drop(c.id)
			continue
		}
		delete(m.hot, c.id)
		e := &entry{goals: c.goals(), due: c.due, future: never}
		if fresh == nil {
			e.groups, e.future = old.groups, old.future
			m.cold[c.id] = e
			continue
		}
		m.drop(c.id)
		e.groups = map[string]*summary{}
		for g, row := range fresh[c.id] {
			if !e.goals[g] {
				m.orphans[pair{c.id, g}] = true
				continue
			}
			e.groups[g] = row
			e.future = min(e.future, row.future)
		}
		m.cold[c.id] = e
	}
	return m.refresh()
}

func (m *model) drop(channel string) {
	for p := range m.orphans {
		if p.channel == channel {
			delete(m.orphans, p)
		}
	}
}

// absorb compares a fresh scan with the proof and adds the cold channels
// whose rows changed, or whose earliest future row is now due, to targets.
func (m *model) absorb(sc *scan, now int64, targets map[string]bool) bool {
	fresh := sc.usable()
	if fresh == nil {
		return false
	}
	for p := range m.orphans {
		if fresh[p.channel][p.goal] == nil {
			delete(m.orphans, p) // cleaned up; a stale insert would be counted again
		}
	}
	for id, rows := range fresh {
		if m.hot[id] || m.skip[id] {
			continue
		}
		e := m.cold[id]
		if e == nil {
			m.skip[id] = true // rows without an active configuration
			continue
		}
		for g, row := range rows {
			if !e.goals[g] {
				m.orphans[pair{id, g}] = true
			} else if old := e.groups[g]; old == nil || old.rows != row.rows {
				targets[id] = true
			}
		}
	}
	for id, e := range m.cold {
		if e.future <= now {
			targets[id] = true
		}
		for g := range e.groups {
			if fresh[id][g] == nil {
				targets[id] = true // outside the contract: settle again from the scan
			}
		}
	}
	return m.refresh()
}

func (m *model) refresh() bool {
	m.rows, m.rescan = 0, never
	for _, e := range m.cold {
		for _, row := range e.groups {
			m.rows += row.rows
		}
		m.rescan = min(m.rescan, e.future)
	}
	if len(m.cold) > maxChannels || len(m.hot)+len(m.skip) > maxExcluded || len(m.orphans) > maxOrphans {
		return false
	}
	m.filter = bson.M{}
	if out := append(slices.Sorted(maps.Keys(m.hot)), slices.Sorted(maps.Keys(m.skip))...); len(out) > 0 {
		m.filter["channel"] = bson.M{"$nin": out}
	}
	if len(m.orphans) > 0 {
		pairs := slices.SortedFunc(maps.Keys(m.orphans), func(a, b pair) int {
			return cmp.Or(cmp.Compare(a.channel, b.channel), cmp.Compare(a.goal, b.goal))
		})
		nor := make(bson.A, len(pairs))
		for i, p := range pairs {
			nor[i] = bson.M{"channel": p.channel, "goal": p.goal}
		}
		m.filter["$nor"] = nor
	}
	return true
}

// targets are the channels this poll must settle: every hot channel and
// every cold channel whose deadline has come.
func (m *model) targets(now int64) map[string]bool {
	out := make(map[string]bool, len(m.hot))
	for id := range m.hot {
		out[id] = true
	}
	for id, e := range m.cold {
		if e.due <= now {
			out[id] = true
		}
	}
	return out
}

// wake is the earliest future deadline. Due ones wait for the next poll.
func (m *model) wake(now int64) int64 {
	at := never
	if m.rescan > now {
		at = m.rescan
	}
	for _, e := range m.cold {
		if e.due > now {
			at = min(at, e.due)
		}
	}
	return at
}
