package functions

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
	roulettepkg "dimacron/internal/roulette"
)

const communityRouletteMongoCaller = "roulette"

type communityRouletteLoaded struct {
	Record   *roulettepkg.ChannelRecord
	State    bson.M
	Actions  bson.A
	Receipts bson.A
	Revision int64
}

func communityRouletteOpenDatabase(ctx context.Context, env *platform.Env) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("MongoDB adapter is not configured")
	}
	database, err := env.Mongo.Database(ctx, communityRouletteMongoCaller)
	if err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("MongoDB database is unavailable")
	}
	return database, nil
}

func communityRouletteLoadChannel(ctx context.Context, store *roulettepkg.MongoStore, channelID string) (*communityRouletteLoaded, error) {
	record, err := store.FindChannel(ctx, channelID)
	if err != nil {
		return nil, err
	}
	if record == nil {
		insertErr := store.InsertChannel(ctx, channelID, roulettepkg.DefaultChannelDocument(channelID))
		if insertErr != nil && !errors.Is(insertErr, roulettepkg.ErrDuplicateChannel) {
			return nil, insertErr
		}
		record, err = store.FindChannel(ctx, channelID)
		if err != nil {
			return nil, err
		}
	}
	if record == nil {
		return nil, errors.New("roulette: channel document unavailable")
	}
	rawDocument := record.Raw
	if rawDocument == nil {
		rawDocument = bson.M{}
	}
	normalizedRaw := communityRouletteNormalizeValue(rawDocument)
	raw, _ := normalizedRaw.(bson.M)
	stateValue := communityRouletteNormalizeValue(record.State)
	if stateValue == nil && raw != nil {
		stateValue = communityRouletteNormalizeValue(raw["state"])
	}
	state, ok := stateValue.(bson.M)
	if !ok || state == nil {
		return nil, errors.New("roulette: channel state unavailable")
	}
	var actions bson.A
	if normalizedActions := communityRouletteNormalizeValue(record.Actions); normalizedActions != nil {
		actions, _ = normalizedActions.(bson.A)
	}
	if actions == nil && raw != nil {
		actions = communityRouletteArray(raw, "actions")
	}
	if actions == nil {
		actions = bson.A{}
	}
	var receipts bson.A
	if raw != nil {
		if values, ok := communityRouletteValueArray(raw["receipts"]); ok {
			receipts = bson.A(values)
		}
	}
	if receipts == nil {
		receipts = bson.A{}
	}
	return &communityRouletteLoaded{
		Record:   record,
		State:    state,
		Actions:  actions,
		Receipts: receipts,
		Revision: record.Revision,
	}, nil
}

func communityRouletteSnapshot(ctx context.Context, env *platform.Env, channelID string) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := communityRouletteTextAny(channelID, "channel", 100); err != nil {
		return nil, err
	}
	database, err := communityRouletteOpenDatabase(ctx, env)
	if err != nil {
		return nil, err
	}
	store := roulettepkg.NewMongoStore(database)
	var clock roulettepkg.Clock
	if env != nil && env.Clock != nil {
		clock = env.Clock
	}
	result, err := roulettepkg.Snapshot(ctx, store, clock, channelID)
	if err != nil {
		var rouletteErr *roulettepkg.RouletteError
		if errors.As(err, &rouletteErr) && rouletteErr != nil {
			return nil, &communityRouletteError{
				Code:    rouletteErr.Code,
				Message: rouletteErr.Message,
				Status:  rouletteErr.Status,
				Row:     rouletteErr.Row,
			}
		}
		return nil, err
	}
	return result, nil
}

func communityRouletteFindByID(state bson.M, id string) bson.M {
	for _, raw := range communityRouletteArray(state, "roulettes") {
		roulette := doc.Map(raw)
		if roulette != nil && doc.String(roulette, "id") == id {
			return roulette
		}
	}
	return nil
}

func communityRouletteFindItem(roulette bson.M, itemID string) bson.M {
	if roulette == nil {
		return nil
	}
	for _, raw := range communityRouletteArray(roulette, "items") {
		item := doc.Map(raw)
		if item != nil && doc.String(item, "id") == itemID {
			return item
		}
	}
	return nil
}

func communityRouletteAppendWinnerAction(state bson.M, actions bson.A, actor *communityRouletteActor) (bson.A, error) {
	draw := doc.Map(state, "draw")
	if draw == nil {
		return actions, nil
	}
	rouletteID := doc.String(draw, "rouletteId")
	winner := doc.Map(draw, "winner")
	winnerItemID := doc.String(winner, "itemId")
	roulette := communityRouletteFindByID(state, rouletteID)
	item := communityRouletteFindItem(roulette, winnerItemID)
	source := doc.String(item, "action")
	if source == "" {
		return actions, nil
	}
	pendingCount := 0
	for _, rawAction := range actions {
		status := doc.String(doc.Map(rawAction), "status")
		if status == "pending" || status == "running" {
			pendingCount++
		}
	}
	if pendingCount >= 100 {
		return nil, communityRouletteErrorStatus("capacity", "Too many pending item actions", 400)
	}
	entry := bson.M{
		"drawId":     doc.String(draw, "id"),
		"rouletteId": rouletteID,
		"itemId":     winnerItemID,
		"label":      doc.String(item, "label"),
		"source":     source,
		"dueAt":      draw["endsAt"],
		"status":     "pending",
	}
	if actor != nil {
		entry["actor"] = bson.M{
			"userId":          actor.UserID,
			"userLogin":       actor.UserLogin,
			"userDisplayName": actor.UserDisplayName,
			"argument":        actor.Argument,
		}
	}
	return append(actions, entry), nil
}

func communityRouletteRetainActions(actions bson.A) bson.A {
	recent := make(bson.A, 0, len(actions))
	retained := make(bson.A, 0, len(actions))
	for _, rawAction := range actions {
		status := doc.String(doc.Map(rawAction), "status")
		if status == "pending" || status == "running" {
			retained = append(retained, rawAction)
		} else {
			recent = append(recent, rawAction)
		}
	}
	if len(recent) > 100 {
		recent = recent[len(recent)-100:]
	}
	out := make(bson.A, 0, len(recent)+len(retained))
	out = append(out, recent...)
	out = append(out, retained...)
	return out
}

func communityRouletteExecute(ctx context.Context, env *platform.Env, channelID string, action communityRouletteAction, actor *communityRouletteActor) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := communityRouletteTextAny(channelID, "channel", 100); err != nil {
		return "", err
	}
	if err := communityRouletteCheckSources(action); err != nil {
		return "", err
	}
	if err := communityRouletteValidateActor(actor); err != nil {
		return "", err
	}
	database, err := communityRouletteOpenDatabase(ctx, env)
	if err != nil {
		return "", err
	}
	store := roulettepkg.NewMongoStore(database)
	collection := database.Collection("roulette_channels")
	for retry := 0; retry < 20; retry++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		loaded, err := communityRouletteLoadChannel(ctx, store, channelID)
		if err != nil {
			return "", err
		}
		now := communityNowMillis(env)
		state := communityRouletteNormalizeValue(loaded.State).(bson.M)
		roulettepkg.Settle(state, now)
		result, err := communityRouletteApply(state, action, now, actor, nil)
		if err != nil {
			return "", err
		}
		actions := make(bson.A, len(loaded.Actions))
		copy(actions, loaded.Actions)
		if action.Operation == "start" {
			actions, err = communityRouletteAppendWinnerAction(state, actions, actor)
			if err != nil {
				return "", err
			}
		}
		savedActions := communityRouletteRetainActions(actions)
		if err := communityRouletteCheckAliases(state); err != nil {
			return "", err
		}
		if len([]byte(communityJSONStringify(state))) > 4*1024*1024 {
			return "", communityRouletteErrorStatus("capacity", "Channel roulette storage limit reached", 400)
		}
		receipts := communityRouletteFilterReceipts(loaded.Receipts, now)
		dueAt := roulettepkg.DueAtForState(state)
		update := bson.M{
			"$set": bson.M{
				"actions":     savedActions,
				"actionDueAt": communityRouletteActionDueRaw(savedActions),
				"state":       state,
				"dueAt":       dueAt,
				"receipts":    receipts,
			},
			"$inc": bson.M{"revision": int32(1)},
		}
		updated, err := collection.UpdateOne(
			ctx,
			bson.M{"_id": channelID, "revision": loaded.Revision},
			update,
		)
		if err != nil {
			return "", err
		}
		if updated.ModifiedCount > 0 {
			return result, nil
		}
	}
	return "", communityRouletteErrorStatus("busy", "Roulette is busy; retry with the same idempotency key", 409)
}
