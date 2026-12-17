package goals

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"regexp"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const maxSafe = 1<<53 - 1

var (
	itemKey          = regexp.MustCompile("^[a-z0-9_]{1,48}$")
	errInvalidAmount = errors.New("invalid goal amount")
	// ErrConflict denotes a permanent receipt mismatch. It must not be retried
	// as a transient journal failure by the command engine.
	ErrConflict = errors.New("custom goal receipt was already used with a different item or quantity")
)

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
func pairID(first string, second any) string {
	// Inputs are always strings or safe integers.
	wire, _ := doc.MarshalString([]any{first, second})
	return digest(wire)
}
func integer(value any, low, high int64) (int64, error) {
	switch value.(type) {
	case int, int32, int64, float32, float64:
		n := doc.Float(value)
		if n >= float64(low) && n <= float64(high) && n == math.Trunc(n) {
			return int64(n), nil
		}
	}
	return 0, errInvalidAmount
}

// The gross amount fits int64. Splitting it at the denominator keeps the
// fee multiplication in range and rounds once for the entire transaction.
func weighted(unit any, qty int64, fee any) (int64, error) {
	amount, err := integer(unit, 0, 1e9)
	if err != nil || qty < 1 || qty > 1e9 {
		return 0, errInvalidAmount
	}
	basis, err := integer(fee, 0, 10000)
	if err != nil {
		return 0, err
	}
	gross, net := amount*qty, 10000-basis
	result := gross/10000*net + (gross%10000*net+5000)/10000
	if result > maxSafe {
		return 0, errInvalidAmount
	}
	return result, nil
}

type input struct {
	metric, key              string
	qty, occurred, journaled int64
}

func (g goal) delta(in input, now int64) (int64, error) {
	if in.journaled < g.CreatedAt || g.Mode == "current" || in.occurred < g.StartsAt || in.occurred > now ||
		g.Mode == "fixed" && in.occurred >= g.EndsAt || g.Mode == "rolling" && in.occurred <= now-g.WindowSeconds*1000 {
		return 0, nil
	}
	if g.Metric == in.metric {
		return in.qty, nil
	}
	if g.Metric != "currency" {
		return 0, nil
	}
	switch in.metric {
	case "bits":
		return weighted(g.Currency["bitValue"], in.qty, 0)
	case "subs":
		return weighted(g.Currency["subscriptionValue"], in.qty, 0)
	case "custom":
		for _, item := range doc.Array(g.Currency, "items") {
			if doc.String(item, "key") == in.key {
				return weighted(doc.Get(item, "unitAmount"), in.qty, doc.Get(item, "feeBasisPoints"))
			}
		}
	}
	return 0, nil
}

func Channel(ctx context.Context, env *core.Env, e domain.Event) error {
	if e.Source != "twitch-eventsub" || e.ChannelID == "" || e.ExpiresAt.UnixMilli() <= env.Clock.Now().UnixMilli() {
		return nil
	}
	db, err := env.Mongo.Database(ctx, "goals-events")
	if err != nil {
		return err
	}
	return open(db, env).channel(ctx, e)
}

func (s *store) channel(ctx context.Context, e domain.Event) error {
	raw := doc.Map(e.Payload, "event")
	if raw == nil {
		return errors.New("expected a goal event object")
	}
	in := input{qty: 1, occurred: e.OccurredAt.UnixMilli(), journaled: e.JournaledAt.UnixMilli()}
	var err error
	switch e.Type {
	case "channel.follow.received":
		in.metric = "follows"
	case "channel.subscription.received":
		if doc.Truthy(raw["is_gift"]) {
			return nil
		}
		in.metric = "subs"
	case "channel.subscription.gifted":
		in.metric = "subs"
		in.qty, err = integer(raw["total"], 1, 1e9)
	case "channel.bits.received":
		switch doc.String(e.Metadata, "originalEventType") {
		case "channel.cheer", "channel.bit.use":
			var canonical bson.M
			lookup := s.subs.FindOne(ctx, bson.M{"channelID": e.ChannelID, "type": "channel.bits.use", "enabled": true},
				options.FindOne().SetSort(bson.M{"created_at": 1}).SetProjection(bson.M{"created_at": 1})).Decode(&canonical)
			if lookup == nil {
				start, ok := doc.ParseISO(doc.String(canonical, "created_at"))
				if !ok || start.UnixMilli() <= in.occurred {
					return nil
				}
			} else if !errors.Is(lookup, mongo.ErrNoDocuments) {
				return lookup
			}
		}
		in.metric = "bits"
		in.qty, err = integer(raw["bits"], 1, 1e9)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	return s.project(ctx, e, in)
}

func Custom(ctx context.Context, env *core.Env, e domain.Event) error {
	if e.Source != "goals-custom" || e.Type != "goal.item.added" || e.Topic != "domain" || e.ChannelID == "" || e.ExpiresAt.UnixMilli() <= env.Clock.Now().UnixMilli() {
		return nil
	}
	qty, err := integer(e.Payload["quantity"], 1, 1e9)
	key := doc.String(e.Payload, "itemKey")
	if err != nil || !itemKey.MatchString(key) || e.EventKey == "" || e.OccurredAt.IsZero() || e.JournaledAt.IsZero() {
		return ErrInvalidContribution
	}
	db, err := env.Mongo.Database(ctx, "goals-custom-events")
	if err != nil {
		return err
	}
	return open(db, env).custom(ctx, e, key, qty)
}

func (s *store) custom(ctx context.Context, e domain.Event, key string, qty int64) error {
	id, fp := pairID(e.ChannelID, e.EventKey), pairID(key, qty)
	var saved bson.M
	err := s.receipts.FindOneAndUpdate(ctx, bson.M{"_id": id, "fingerprint": fp},
		bson.M{"$setOnInsert": bson.M{"channel": e.ChannelID, "fingerprint": fp, "itemKey": key, "quantity": number(qty),
			"occurredAt": number(e.OccurredAt.UnixMilli()), "journaledAt": number(e.JournaledAt.UnixMilli())}},
		options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&saved)
	if mongo.IsDuplicateKeyError(err) {
		err = s.receipts.FindOne(ctx, bson.M{"_id": id}).Decode(&saved)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return ErrConflict
		}
	}
	if err != nil {
		return err
	}
	if saved["fingerprint"] != fp {
		return ErrConflict
	}
	// The permanent receipt survives journal expiry. Never substitute replay
	// timestamps, which could backfill goals created after the original sale.
	occurred, err1 := integer(saved["occurredAt"], -maxSafe, maxSafe)
	journaled, err2 := integer(saved["journaledAt"], -maxSafe, maxSafe)
	if err1 != nil || err2 != nil {
		return errors.New("custom goal receipt has invalid timestamps")
	}
	return s.project(ctx, e, input{metric: "custom", key: key, qty: qty, occurred: occurred, journaled: journaled})
}

func (s *store) project(ctx context.Context, e domain.Event, in input) error {
	current, err := s.state(ctx, e.ChannelID)
	if err != nil {
		return err
	}
	now := s.env.Clock.Now().UnixMilli()
	changed := false
	for _, g := range current.Goals {
		amount, err := g.delta(in, now)
		if err != nil {
			return err
		}
		if amount == 0 {
			continue
		}
		row := bson.M{"channel": e.ChannelID, "goal": g.ID, "occurredAt": number(in.occurred), "amount": number(amount)}
		if g.Mode == "rolling" {
			row["expiresAt"] = time.UnixMilli(in.occurred + g.WindowSeconds*1000).UTC()
		}
		if err := s.insert(ctx, digest(g.ID+":"+e.EventKey), row); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		s.refresh(ctx, e.ChannelID)
	}
	return nil
}

func (s *store) insert(ctx context.Context, id string, row bson.M) error {
	filter := bson.M{"_id": id}
	_, err := s.contributions.UpdateOne(ctx, filter, bson.M{"$setOnInsert": row}, options.UpdateOne().SetUpsert(true))
	if !mongo.IsDuplicateKeyError(err) {
		return err
	}
	var old bson.M
	if lookup := s.contributions.FindOne(ctx, filter).Decode(&old); lookup != nil {
		if errors.Is(lookup, mongo.ErrNoDocuments) {
			return err
		}
		return lookup
	}
	for _, key := range []string{"occurredAt", "amount"} {
		n, invalid := integer(old[key], -maxSafe, maxSafe)
		if invalid != nil || n != doc.Int(row, key) {
			return err
		}
	}
	if old["channel"] != row["channel"] || old["goal"] != row["goal"] {
		return err
	}
	return nil
}
