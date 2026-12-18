package timer

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/timers"
	"dimacron/internal/twitch"
	"github.com/redis/go-redis/v9"
)

var (
	errTimerTickFailed     = errors.New("timer tick had delivery failures")
	errTimerDeliveryFailed = errors.New("timer delivery failed")
)

type tick struct {
	env       *core.Env
	cache     cache
	account   func(context.Context, string) (*twitch.Account, error)
	render    func(context.Context, string, ast.SpecialContext) (ast.SpecialResult, error)
	delivery  *ast.Delivery
	activity  ast.ActivityRecorder
	delivered func(string, any, time.Time)
}

func (t tick) run(ctx context.Context) error {
	endPass := core.BeginWorkerPass(t.env)
	channels, err := t.cache.Do(ctx, "SMEMBERS", activeKey).StringSlice()
	if err != nil {
		endPass(0, err)
		return err
	}
	fired, failed := 0, 0
	for _, channel := range channels {
		if ctx.Err() != nil {
			endPass(0, ctx.Err())
			return ctx.Err()
		}
		chFired, chFailed, err := t.channelCount(ctx, channel)
		fired += chFired
		failed += chFailed
		if err != nil {
			failed++
			t.env.Log.Error("Error processing channel timers", core.Fields{"channelID": channel})
		}
	}
	runErr := ctx.Err()
	switch {
	case runErr != nil:
		endPass(0, runErr)
	case failed > 0:
		endPass(0, errTimerTickFailed)
	default:
		endPass(fired, nil)
	}
	return runErr
}

// Redis uses RESP2. Retain HGETALL order for ObjectID keys and put canonical
// numeric property names first, as in Object.entries.
type entry struct {
	key, raw string
	index    uint64
}

func entries(pairs []string) []entry {
	rows := make([]entry, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		key := pairs[i]
		n, err := strconv.ParseUint(key, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != key {
			n = math.MaxUint32
		}
		rows = append(rows, entry{key, pairs[i+1], n})
	}
	slices.SortStableFunc(rows, func(a, b entry) int { return cmp.Compare(a.index, b.index) })
	return rows
}

func (t tick) channel(ctx context.Context, channel string) error {
	_, _, err := t.channelCount(ctx, channel)
	return err
}

func (t tick) channelCount(ctx context.Context, channel string) (int, int, error) {
	pairs, err := t.cache.Do(ctx, "HGETALL", channelKey(channel)).StringSlice()
	if err != nil || len(pairs) == 0 {
		return 0, 0, err
	}
	streamer, err := t.account(ctx, channel)
	if err != nil || streamer == nil {
		return 0, 0, err
	}
	firedCount, failedCount := 0, 0
	for _, item := range entries(pairs) {
		if ctx.Err() != nil {
			return firedCount, failedCount, ctx.Err()
		}
		row, err := doc.ParseObject([]byte(item.raw))
		if err == nil && doc.Truthy(doc.Get(row, "active")) {
			rawID, ok := doc.Lookup(row, "_id")
			id := ast.JSString(rawID)
			if ok && rawID == nil {
				id = "null"
			}
			value := math.NaN()
			if raw, ok := doc.Lookup(row, "frequency"); ok {
				value = doc.Number(raw)
			}
			frequency := timers.Frequency{Value: value, Unit: doc.String(row, "frequencyUnit")}
			var didFire, didFail bool
			didFire, didFail, err = t.processCount(ctx, channel, id, doc.String(row, "name"), doc.String(row, "message"), frequency, streamer)
			if didFire {
				firedCount++
			}
			if didFail {
				failedCount++
			}
		}
		if err != nil {
			failedCount++
			t.env.Log.Error("Error parsing timer from cache", core.Fields{"channelID": channel, "timerID": item.key})
		}
	}
	return firedCount, failedCount, nil
}

func (t tick) get(ctx context.Context, key string) (string, error) {
	v, err := t.cache.Do(ctx, "GET", key).Text()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return v, err
}

func (t tick) process(ctx context.Context, channel, id, name, message string, frequency timers.Frequency, streamer *twitch.Account) error {
	_, _, err := t.processCount(ctx, channel, id, name, message, frequency, streamer)
	return err
}

func (t tick) processCount(ctx context.Context, channel, id, name, message string, frequency timers.Frequency, streamer *twitch.Account) (bool, bool, error) {
	key, marker := heartbeatKey(channel, id), heartbeatUnitKey(channel, id)
	raw, err := t.get(ctx, key)
	if err != nil {
		return false, false, err
	}
	unit, err := t.get(ctx, marker)
	if err != nil {
		return false, false, err
	}
	next := frequency.NextHeartbeat(raw, unit)
	set := func(key, value string) error { return t.cache.Do(ctx, "SET", key, value).Err() }
	if unit != timers.Minutes {
		if err = set(marker, timers.Minutes); err != nil {
			return false, false, err
		}
	}
	if !(next >= frequency.IntervalMinutes()) {
		return false, false, set(key, doc.FormatNumber(next))
	}
	if ctx.Err() != nil {
		return false, false, ctx.Err()
	}
	// Once delivery starts, allow the current send and heartbeat reset to
	// finish together on shutdown. Leave time to release the lock and flush.
	firing, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-firing.Done():
		case <-t.env.Clock.After(12 * time.Second):
			cancel()
		}
	})
	defer cancel()
	defer stop()
	ctx = firing
	endItem := core.BeginWorkerItem(t.env, time.Time{})
	reset := func() error {
		if err := set(key, "0"); err != nil {
			return err
		}
		return set(marker, timers.Minutes)
	}
	fired := doc.JSTime(t.env.Clock.Now())
	record := func(outcome, reason, detail string) {
		elapsed := t.env.Clock.Now().UnixMilli() - fired.UnixMilli()
		ast.RecordCommandActivity(t.activity, ast.CommandAttempt{
			ChannelID: channel, Name: cmp.Or(name, id), Trigger: ast.TriggerTimer, Func: "timer", Key: id, DurationMs: &elapsed,
			CommandResult: ast.CommandResult{Outcome: outcome, Reason: reason}, Error: detail,
		})
	}
	var itemErr error
	result, err := t.fire(ctx, channel, name, message, streamer)
	if err == nil {
		if result.Error {
			itemErr = errTimerDeliveryFailed
			record("failed", "send_failed", result.Message)
		} else {
			record("ok", "", "")
			if result.Sent > 0 {
				t.delivered(channel, id, fired)
			}
		}
		err = reset()
	}
	if err != nil {
		itemErr = err
		record("failed", "error", err.Error())
		t.env.Log.Error("Error processing timer", core.Fields{"channelID": channel, "timerName": name})
		resetErr := reset()
		if resetErr != nil {
			itemErr = resetErr
		}
		endItem(itemErr)
		return true, true, resetErr
	}
	endItem(itemErr)
	return true, itemErr != nil, nil
}

func (t tick) fire(ctx context.Context, channel, name, message string, streamer *twitch.Account) (ast.SendResult, error) {
	login := ast.Lower(streamer.Name)
	sc := ast.SpecialContext{
		ChannelID: channel, ScopeType: "timer", ScopeName: name, UserPlan: ast.ParsePlan(streamer.PlanTier), UserLevel: ast.Level(10),
		EventData: map[string]any{
			"chatter_user_id": channel, "chatter_user_login": login, "chatter_user_name": streamer.Name,
			"broadcaster_user_id": channel, "broadcaster_user_login": login, "broadcaster_user_name": streamer.Name,
			"badges": []any{},
		},
	}
	rendered, err := t.render(ctx, message, sc)
	if err != nil {
		return ast.SendResult{}, err
	}
	return t.delivery.Deliver(ctx, channel, &ast.DeliveryMessage{
		ParsedText: ast.Trim(rendered.ParsedText), References: rendered.References, Origin: "timer",
	}, true)
}
