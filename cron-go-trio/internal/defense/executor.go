package defense

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/growth"
	"dimacron/internal/raids"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const executor = "@executor"
const lease = time.Minute
const idle = 250 * time.Millisecond

var (
	errActionRetry  = errors.New("follow defense action retry")
	errActionFailed = errors.New("follow defense action failed")
)

func actionDue(a M) time.Time {
	if at := date(a["nextAttemptAt"]); !at.IsZero() {
		return at
	}
	return date(a["createdAt"])
}

type Executor struct {
	*service
	nextAudit time.Time
}

func NewExecutor(ctx context.Context, env *core.Env, send SendChat) (*Executor, error) {
	s, err := open(ctx, env, "follow-defense-actions")
	if err != nil {
		return nil, err
	}
	s.send = send
	return &Executor{service: s}, nil
}

func (e *Executor) Tick(ctx context.Context) (time.Duration, core.Outcome, error) {
	var out core.Outcome
	delay, err := e.process(ctx, e.execute, &out)
	if err == nil && !e.now().Before(e.nextAudit) {
		err = e.reconcile(ctx)
		if err == nil {
			e.nextAudit = e.now().Add(time.Second)
		}
	}
	return delay, out, err
}

func (e *Executor) fence(token string) M {
	return M{"_id": executor, "leaseToken": token, "lockedUntil": M{"$gt": e.now()}}
}

func (e *Executor) process(ctx context.Context, execute func(context.Context, M) response, out *core.Outcome) (delay time.Duration, err error) {
	now := e.now()
	if err = e.retain(ctx, executor, epoch); err != nil {
		return idle, err
	}
	token := doc.NewUUID()
	col := e.coll(controls)
	global, err := one(col.FindOneAndUpdate(ctx, M{"_id": executor, "lockedUntil": M{"$lte": now}, "nextAllowedAt": M{"$lte": now}},
		M{"$set": M{"leaseToken": token, "lockedUntil": now.Add(lease)}}, options.FindOneAndUpdate().SetReturnDocument(options.After)))
	if err != nil {
		return idle, err
	}
	if global == nil {
		return 50 * time.Millisecond, nil
	}
	defer func() {
		_, releaseErr := col.UpdateOne(ctx, e.fence(token), M{"$set": M{"lockedUntil": epoch, "leaseToken": ""}})
		err = errors.Join(err, releaseErr)
		if releaseErr != nil {
			delay = idle
		}
	}()
	_, err = e.coll(actions).UpdateMany(ctx, M{"status": M{"$in": bson.A{"pending", "processing"}}, "expiresAt": M{"$lte": now}, "lockedUntil": M{"$lte": now}},
		M{"$set": M{"status": "expired", "completedAt": now, "updatedAt": e.now(), "lastMessage": "Moderation deadline elapsed"}})
	if err != nil {
		return idle, err
	}
	channels, err := e.find(ctx, controls, M{"_id": M{"$ne": executor}, "pendingUntil": M{"$gt": now}, "nextAllowedAt": M{"$lte": now}},
		options.Find().SetSort(bson.D{{Key: "lastServedAt", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(25))
	if err != nil {
		return idle, err
	}
	for _, channel := range channels {
		a, err := e.claimAction(ctx, global, channel)
		if err != nil {
			return idle, err
		}
		if a == nil {
			continue
		}
		out.Events = 1
		if err = e.enforce(ctx, global, channel, a, execute, out); err != nil {
			return idle, err
		}
		return 20 * time.Millisecond, nil
	}
	return idle, nil
}

func (e *Executor) claimAction(ctx context.Context, global, channel M) (M, error) {
	now := e.now()
	filter := M{"channelID": channel["_id"], "expiresAt": M{"$gt": now}, "nextAttemptAt": M{"$lte": now},
		"$or": bson.A{M{"status": "pending"}, M{"status": "processing", "lockedUntil": M{"$lte": now}}}}
	update := M{"$set": M{"status": "processing", "leaseToken": global["leaseToken"], "lockedUntil": global["lockedUntil"], "updatedAt": now}, "$inc": M{"attempts": 1}}
	a, err := one(e.coll(actions).FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After).SetSort(bson.D{{Key: "createdAt", Value: 1}, {Key: "_id", Value: 1}})))
	if err != nil {
		return nil, err
	}
	wait := int64(5000)
	if a != nil {
		wait = interval(currentRate(channel))
	}
	now = e.now()
	_, err = e.coll(controls).UpdateOne(ctx, M{"_id": channel["_id"]}, M{"$set": M{"lastServedAt": now}, "$max": M{"nextAllowedAt": now.Add(time.Duration(wait) * time.Millisecond)}})
	return a, err
}

func automaticProtectionBan(a M) bool {
	return a["kind"] == "ban" && a["mode"] == "protection" && a["authorization"] != "manual"
}

func disabled(a, prefs M, through int64) bool {
	if automaticProtectionBan(a) {
		return true
	}
	if date(a["authorizedAt"]).UnixMilli() <= through || prefs["enabled"] == false {
		return true
	}
	if a["mode"] == "attack" {
		return prefs["attackModeEnabled"] == false
	}
	return prefs["protectionModeEnabled"] == false
}

func (e *Executor) cancelled(ctx context.Context, a M) (bool, error) {
	prefs, err := one(e.coll(settings).FindOne(ctx, M{"channelID": a["channelID"]}))
	if err != nil {
		return false, err
	}
	if automaticProtectionBan(a) {
		return true, nil
	}
	through, err := raids.CancelledThrough(ctx, e.env, str(a["channelID"]))
	if err != nil || disabled(a, prefs, through) {
		return true, err
	}
	return raids.ActionCancelled(ctx, e.env, a)
}

func checked(result *mongo.UpdateResult, err error, reason string) error {
	if err != nil {
		return err
	}
	if result.MatchedCount == 0 {
		return errors.New(reason)
	}
	return nil
}

func (e *Executor) enforce(ctx context.Context, global, channel, a M, execute func(context.Context, M) response, out *core.Outcome) (err error) {
	endItem := core.BeginWorkerItem(e.env, actionDue(a))
	var itemErr error
	defer func() {
		if itemErr == nil {
			itemErr = err
		}
		out.Failed = itemErr != nil
		endItem(itemErr)
	}()
	token := str(global["leaseToken"])
	actionFence := func() M {
		return M{"_id": a["_id"], "leaseToken": token, "status": "processing", "lockedUntil": M{"$gt": e.now()}}
	}
	cancelled, err := e.cancelled(ctx, a)
	if err != nil {
		return err
	}
	if cancelled || !date(a["expiresAt"]).After(e.now()) {
		status := "expired"
		if cancelled {
			status = "cancelled"
		}
		_, err = e.coll(actions).UpdateOne(ctx, actionFence(), M{"$set": M{"status": status, "completedAt": e.now(), "updatedAt": e.now(), "lastMessage": "Cancelled or expired before execution"}})
		return err
	}
	// Reserve capacity durably before sending. Advance it again after completion
	// so credential latency cannot eat the entire spacing interval.
	col := e.coll(controls)
	res, err := col.UpdateOne(ctx, e.fence(token), M{"$max": M{"nextAllowedAt": time.UnixMilli(e.ms() + interval(currentRate(global)))}})
	if err = checked(res, err, "Follow defense executor lease lost"); err != nil {
		return err
	}
	r := execute(ctx, a)
	finished := e.ms()
	o := classify(r, int(integer(a["failures"])), finished)
	globalPace := adaptive(global, r, e.ms(), true)
	channelPace := adaptive(channel, r, e.ms(), false)
	res, err = col.UpdateOne(ctx, e.fence(token), globalPace.update(finished, o.globalPause))
	if err = checked(res, err, "Follow defense executor lease lost after request"); err != nil {
		return err
	}
	_, err = col.UpdateOne(ctx, M{"_id": channel["_id"]}, channelPace.update(finished, o.channelPause))
	if err != nil {
		return err
	}
	var completed any
	if o.status != "pending" {
		completed = e.now()
	}
	res, err = e.coll(actions).UpdateOne(ctx, actionFence(), M{"$set": M{"status": o.status, "failures": o.failures, "nextAttemptAt": time.UnixMilli(o.retryAt),
		"lockedUntil": epoch, "leaseToken": "", "lastStatus": r.status, "lastMessage": doc.LimitRunes(r.message, 1000),
		"completedAt": completed, "auditPending": a["kind"] == "ban", "updatedAt": e.now()}})
	if err = checked(res, err, "Follow defense action lease lost after request"); err != nil {
		return err
	}
	switch o.status {
	case "pending":
		core.WorkerRetry(e.env)
		itemErr = errActionRetry
	case "failed":
		itemErr = errActionFailed
	}
	if a["kind"] == "ban" && !r.failed {
		reason, initiator := "follow_bot", "automatic"
		if str(a["raidSessionID"]) != "" {
			reason = "raid"
		}
		if a["authorization"] == "manual" {
			initiator = "manual"
		}
		growth.New(e.env).RecordModerationApplied(str(a["channelID"]), "ban", reason, initiator, growth.Receipt(a["_id"]), time.UnixMilli(finished))
	}
	return nil
}
