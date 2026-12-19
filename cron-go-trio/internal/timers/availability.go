// Package timers implements recurring chat timers and durable availability changes.
package timers

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type adapter struct{ kind, collection, enabled string }

var targets = [...]adapter{
	{"command", "commands", "enabled"},
	{"redemption", "redemptionrewards", "isEnabled"},
}

const MaxAvailabilitySeconds = 604800

func AvailabilityKinds() []string {
	kinds := make([]string, len(targets))
	for i, a := range targets {
		kinds[i] = a.kind
	}
	return kinds
}

type availabilityStore interface {
	find(context.Context, adapter, bson.M, int64, bson.M) ([]bson.M, error)
	update(context.Context, adapter, bson.M, bson.M) (bool, error)
}

type Availability struct {
	env     *core.Env
	db      availabilityStore
	publish func(context.Context, adapter, bson.M) error
}

func NewAvailability(env *core.Env, tw *twitch.Client) *Availability {
	p := publisher{env, tw}
	return &Availability{env, mongoStore{env}, p.publish}
}

type Change struct {
	ID      string
	Changed bool
}

func (s *Availability) resolve(ctx context.Context, a adapter, channel, name string) (bson.M, error) {
	filter := bson.M{"channelID": channel}
	field := "cmd"
	missing, ambiguous := "Command not found", "Command name is ambiguous"
	if a.kind == "command" {
		filter["activation"] = bson.M{"$ne": "keyword"}
		name = strings.TrimPrefix(name, "!")
	} else {
		rows, err := s.db.find(ctx, a, bson.M{"channelID": channel, "rewardID": name}, 1, nil)
		if err != nil {
			return nil, err
		}
		if len(rows) > 0 {
			return rows[0], nil
		}
		field = "title"
		missing, ambiguous = "Redemption not found", "Redemption name is ambiguous; use its reward ID"
	}
	filter[field] = bson.Regex{Pattern: "^" + regexp.QuoteMeta(name) + "$", Options: "i"}
	rows, err := s.db.find(ctx, a, filter, 2, nil)
	if err != nil {
		return nil, err
	}
	switch len(rows) {
	case 0:
		return nil, errors.New(missing)
	case 1:
		return rows[0], nil
	default:
		return nil, errors.New(ambiguous)
	}
}

func newState(previous bool, now time.Time, seconds *float64) bson.M {
	state := bson.M{"token": doc.NewUUID(), "previousEnabled": previous, "restoreAt": nil, "pending": true, "nextAt": now}
	if seconds != nil {
		state["restoreAt"] = now.Add(time.Duration(*seconds) * time.Second)
	}
	return state
}

func (s *Availability) now() time.Time { return doc.JSTime(s.env.Clock.Now()) }

// Set atomically replaces the requested state and its deadline. A same-direction
// extension keeps the original value to restore, even across restarts.
func (s *Availability) Set(ctx context.Context, kind, channel, name string, enabled bool, seconds *float64) (Change, error) {
	if channel == "" || doc.TrimSpace(name) == "" {
		return Change{}, errors.New("A channel and target name are required")
	}
	if seconds != nil && (*seconds < 1 || *seconds > MaxAvailabilitySeconds || math.Trunc(*seconds) != *seconds) {
		return Change{}, fmt.Errorf("Duration must be a whole number of seconds from 1 to %d", MaxAvailabilitySeconds)
	}
	var a adapter
	for _, target := range targets {
		if target.kind == kind {
			a = target
			break
		}
	}
	if a.kind == "" {
		return Change{}, fmt.Errorf("Unsupported availability target: %s", kind)
	}
	for range 5 {
		row, err := s.resolve(ctx, a, channel, name)
		if err != nil {
			return Change{}, err
		}
		if kind == "redemption" && doc.String(row, "createdFor") != "twitch" {
			return Change{}, errUnsupportedReward
		}
		current := doc.Truthy(row[a.enabled])
		previous := current
		if seconds != nil && doc.Get(row, "availability.restoreAt") != nil && current == enabled {
			previous = doc.Bool(row, "availability.previousEnabled")
		}
		prior := doc.Get(row, "availability.token")
		if prior == nil {
			prior = bson.M{"$exists": false}
		}
		id := row["_id"]
		matched, err := s.db.update(ctx, a, bson.M{"_id": id, "channelID": channel, a.enabled: row[a.enabled], "availability.token": prior},
			bson.M{"$set": bson.M{a.enabled: enabled, "availability": newState(previous, s.now(), seconds)}})
		if err != nil {
			return Change{}, err
		}
		if !matched {
			continue
		}
		if err = s.synchronize(ctx, a, id, channel); err != nil {
			return Change{}, err
		}
		key := doc.String(id)
		if oid, ok := id.(bson.ObjectID); ok {
			key = oid.Hex()
		}
		return Change{key, current != enabled}, nil
	}
	return Change{}, errors.New("Target changed concurrently; please try again")
}

const leaseDuration = time.Minute

// The lease serializes provider calls. State tokens independently guard each
// acknowledgement so manual edits can replace a deadline during a slow call.
func (s *Availability) synchronize(ctx context.Context, a adapter, id any, channel string) error {
	return s.synchronizeWith(ctx, a, id, channel, false)
}

// A missing platform alone is not proof of Twitch ownership. Legacy trigger
// rows must still match the subscription, channel and reward at recovery time.
func (s *Availability) prepareReward(ctx context.Context, row bson.M) (bool, error) {
	if _, present := row["createdFor"]; present {
		return false, nil // explicit platforms are handled by the normal publisher
	}
	sub, subOK := row["eventsubID"].(string)
	channel, channelOK := row["channelID"].(string)
	reward, rewardOK := row["rewardID"].(string)
	_, enabledOK := row["isEnabled"].(bool)
	if !subOK || !channelOK || !rewardOK || !enabledOK || sub == "" || channel == "" || reward == "" ||
		row["type"] != "trigger" || doc.String(row, "availability.token") == "" {
		return false, errUnsupportedReward
	}
	found, err := s.db.find(ctx, adapter{collection: "eventsubs"}, bson.M{
		"id": sub, "type": "channel.channel_points_custom_reward_redemption.add",
		"channelID": channel, "condition.broadcaster_user_id": channel, "condition.reward_id": reward,
	}, 1, bson.M{"_id": 1})
	if err != nil {
		return false, err
	}
	if len(found) != 1 {
		return false, errUnsupportedReward
	}
	row["createdFor"] = "twitch"
	return true, nil
}

func (s *Availability) synchronizeWith(ctx context.Context, a adapter, id any, channel string, recordTelemetry bool) (err error) {
	var endItem func(error)
	defer func() {
		if endItem != nil {
			endItem(err)
		}
	}()
	owner := doc.NewUUID()
	now := s.now()
	claim := bson.M{"_id": id, "channelID": channel, "$or": bson.A{
		bson.M{"availabilityLease.until": bson.M{"$exists": false}},
		bson.M{"availabilityLease.until": bson.M{"$lte": now}},
	}}
	locked, err := s.db.update(ctx, a, claim, bson.M{"$set": bson.M{"availabilityLease": bson.M{"token": owner, "until": now.Add(leaseDuration)}}})
	if err != nil || !locked {
		return err
	}
	lease := bson.M{"_id": id, "channelID": channel, "availabilityLease.token": owner}
	defer func() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		_, releaseErr := s.db.update(release, a, lease, bson.M{"$unset": bson.M{"availabilityLease": 1}})
		if err == nil {
			err = releaseErr
		}
	}()
	for range 4 {
		renewed, err := s.db.update(ctx, a, lease, bson.M{"$set": bson.M{"availabilityLease.until": s.now().Add(leaseDuration)}})
		if err != nil || !renewed {
			return err
		}
		rows, err := s.db.find(ctx, a, bson.M{"_id": id, "channelID": channel}, 1, nil)
		if err != nil || len(rows) == 0 {
			return err
		}
		row := rows[0]
		state := doc.Map(row, "availability")
		if state == nil {
			return nil
		}
		guard := bson.M{"_id": id, "channelID": channel, "availability.token": state["token"]}
		restore := doc.Time(state, "restoreAt")
		now := s.now()
		if !restore.IsZero() && !restore.After(now) {
			if recordTelemetry && endItem == nil {
				endItem = core.BeginWorkerItem(s.env, doc.Time(state, "nextAt"))
			}
			previous := doc.Bool(state, "previousEnabled")
			_, err = s.db.update(ctx, a, guard, bson.M{"$set": bson.M{a.enabled: previous, "availability": newState(previous, now, nil)}})
			if err != nil {
				return err
			}
			continue
		}
		if !doc.Bool(state, "pending") {
			return nil
		}
		if recordTelemetry && endItem == nil {
			endItem = core.BeginWorkerItem(s.env, doc.Time(state, "nextAt"))
		}
		var legacy bool
		var failure error
		if a.kind == "redemption" {
			legacy, failure = s.prepareReward(ctx, row)
		}
		if failure == nil {
			failure = s.publish(ctx, a, row)
		}
		if failure != nil {
			next := s.now().Add(30 * time.Second)
			if !restore.IsZero() && restore.Before(next) {
				next = restore
			}
			_, err = s.db.update(ctx, a, guard, bson.M{"$set": bson.M{"availability.nextAt": next}})
			if err != nil {
				return err
			}
			if recordTelemetry {
				core.WorkerRetry(s.env)
			}
			return fmt.Errorf("State saved; synchronization will retry automatically: %w", failure)
		}
		ack := bson.M{"$unset": bson.M{"availability": 1}}
		if !restore.IsZero() {
			ack = bson.M{"$set": bson.M{"availability.pending": false, "availability.nextAt": restore}}
		}
		if legacy {
			// Repair only on confirmed publication, in the same fenced write as
			// the acknowledgement. Never overwrite a concurrent platform edit.
			guard["availabilityLease.token"] = owner
			guard["createdFor"] = bson.M{"$exists": false}
			for _, k := range []string{"eventsubID", "rewardID", "type", "isEnabled"} {
				guard[k] = row[k]
			}
			if ack["$set"] == nil {
				ack["$set"] = bson.M{}
			}
			ack["$set"].(bson.M)["createdFor"] = "twitch"
		}
		if _, err = s.db.update(ctx, a, guard, ack); err != nil {
			return err
		}
	}
	return nil
}

// Recover processes offline channels too, in bounded groups of five.
func (s *Availability) Recover(ctx context.Context) error {
	for _, a := range targets {
		rows, err := s.db.find(ctx, a, bson.M{"availability.nextAt": bson.M{"$lte": s.now()}}, 100, bson.M{"_id": 1, "channelID": 1})
		if err != nil {
			return err
		}
		for start := 0; start < len(rows); start += 5 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var wg sync.WaitGroup
			for _, row := range rows[start:min(start+5, len(rows))] {
				wg.Go(func() {
					channel := doc.String(row, "channelID")
					if err := s.synchronizeWith(ctx, a, row["_id"], channel, true); err != nil {
						s.env.Log.Error("Availability synchronization will retry", core.Fields{"kind": a.kind, "channelID": channel})
					}
				})
			}
			wg.Wait()
		}
	}
	return nil
}
