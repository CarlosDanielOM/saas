package timers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	availabilityCommandsCollection          = "commands"
	availabilityRedemptionRewardsCollection = "redemptionrewards"
	availabilityCaller                      = "Availability"
	availabilityRewardTimeout               = 15 * time.Second
)

type availabilityCache interface {
	Del(ctx context.Context, key string) error
}

type redisAvailabilityCache struct {
	client redis.UniversalClient
}

func (c redisAvailabilityCache) Del(ctx context.Context, key string) error {
	return c.client.Del(ctx, key).Err()
}

type mongoAvailabilityAdapter struct {
	env            *platform.Env
	kind           string
	collectionName string
	enabledField   string
	cache          func(ctx context.Context) (availabilityCache, error)
	twitch         platform.Twitch
}

func defaultAvailabilityAdapters(env *platform.Env) []AvailabilityAdapter {
	return []AvailabilityAdapter{
		newCommandAvailabilityAdapter(env),
		newRedemptionAvailabilityAdapter(env),
	}
}

func newCommandAvailabilityAdapter(env *platform.Env) *mongoAvailabilityAdapter {
	return &mongoAvailabilityAdapter{
		env:            env,
		kind:           "command",
		collectionName: availabilityCommandsCollection,
		enabledField:   "enabled",
		cache:          defaultAvailabilityCache(env),
	}
}

func newRedemptionAvailabilityAdapter(env *platform.Env) *mongoAvailabilityAdapter {
	adapter := &mongoAvailabilityAdapter{
		env:            env,
		kind:           "redemption",
		collectionName: availabilityRedemptionRewardsCollection,
		enabledField:   "isEnabled",
		cache:          defaultAvailabilityCache(env),
	}
	if env != nil {
		adapter.twitch = env.Twitch
	}
	return adapter
}

func defaultAvailabilityCache(env *platform.Env) func(ctx context.Context) (availabilityCache, error) {
	return func(ctx context.Context) (availabilityCache, error) {
		if env == nil || env.Cache == nil {
			return nil, errors.New("availability cache unavailable")
		}
		client, err := env.Cache.Client(ctx, availabilityCaller)
		if err != nil {
			return nil, err
		}
		if client == nil {
			return nil, errors.New("availability cache unavailable")
		}
		return redisAvailabilityCache{client: client}, nil
	}
}

func (a *mongoAvailabilityAdapter) Name() string {
	return a.kind
}

func (a *mongoAvailabilityAdapter) EnabledField() string {
	return a.enabledField
}

func (a *mongoAvailabilityAdapter) collection(ctx context.Context) (*mongo.Collection, error) {
	if a == nil || a.env == nil || a.env.Mongo == nil {
		return nil, errors.New("availability database unavailable")
	}
	database, err := a.env.Mongo.Database(ctx, availabilityCaller)
	if err != nil {
		return nil, err
	}
	if database == nil {
		return nil, errors.New("availability database unavailable")
	}
	return database.Collection(a.collectionName), nil
}

func availabilityExactPattern(value string) string {
	return "^" + regexp.QuoteMeta(value) + "$"
}

func (a *mongoAvailabilityAdapter) Resolve(ctx context.Context, channelID, name string) (*AvailabilityDocument, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return nil, err
	}
	if a.kind == "command" {
		commandName := name
		if strings.HasPrefix(commandName, "!") {
			commandName = commandName[1:]
		}
		filter := bson.M{
			"channelID":  channelID,
			"activation": bson.M{"$ne": "keyword"},
			"cmd":        bson.Regex{Pattern: availabilityExactPattern(commandName), Options: "i"},
		}
		cursor, err := collection.Find(ctx, filter, options.Find().SetLimit(2))
		if err != nil {
			return nil, err
		}
		defer cursor.Close(context.Background())
		var matches []bson.M
		if err := cursor.All(ctx, &matches); err != nil {
			return nil, err
		}
		if len(matches) != 1 {
			if len(matches) > 0 {
				return nil, errors.New("Command name is ambiguous")
			}
			return nil, errors.New("Command not found")
		}
		return a.documentFromRaw(matches[0]), nil
	}
	var byID bson.M
	err = collection.FindOne(ctx, bson.M{"channelID": channelID, "rewardID": name}).Decode(&byID)
	if err == nil {
		return a.documentFromRaw(byID), nil
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, err
	}
	cursor, err := collection.Find(ctx,
		bson.M{
			"channelID": channelID,
			"title":     bson.Regex{Pattern: availabilityExactPattern(name), Options: "i"},
		},
		options.Find().SetLimit(2),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var matches []bson.M
	if err := cursor.All(ctx, &matches); err != nil {
		return nil, err
	}
	if len(matches) != 1 {
		if len(matches) > 0 {
			return nil, errors.New("Redemption name is ambiguous; use its reward ID")
		}
		return nil, errors.New("Redemption not found")
	}
	return a.documentFromRaw(matches[0]), nil
}

func (a *mongoAvailabilityAdapter) documentFromRaw(raw bson.M) *AvailabilityDocument {
	document := &AvailabilityDocument{
		ID:         raw["_id"],
		IDString:   availabilityIDString(raw["_id"]),
		ChannelID:  doc.String(raw, "channelID"),
		Cmd:        doc.String(raw, "cmd"),
		RewardID:   doc.String(raw, "rewardID"),
		Title:      doc.String(raw, "title"),
		CreatedFor: doc.String(raw, "createdFor"),
		EnabledRaw: raw[a.enabledField],
	}
	document.Enabled = Truthy(document.EnabledRaw)
	if availability := doc.Map(raw, "availability"); availability != nil {
		state := parseAvailabilityState(availability)
		document.Availability = &state
	}
	return document
}

func parseAvailabilityState(raw bson.M) AvailabilityState {
	tokenValue, tokenOK := raw["token"]
	state := AvailabilityState{
		Token:           doc.String(raw, "token"),
		TokenPresent:    tokenOK && tokenValue != nil,
		PreviousEnabled: doc.Bool(raw, "previousEnabled"),
		Pending:         doc.Bool(raw, "pending"),
		NextAt:          doc.Time(raw, "nextAt"),
	}
	if value, ok := raw["restoreAt"]; ok {
		state.RestoreAt = optionalAvailabilityTime(value)
	}
	return state
}

func optionalAvailabilityTime(value any) *time.Time {
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case time.Time:
		copyValue := typed
		return &copyValue
	case *time.Time:
		if typed == nil {
			return nil
		}
		copyValue := *typed
		return &copyValue
	case bson.DateTime:
		copyValue := typed.Time()
		return &copyValue
	default:
		return nil
	}
}

func availabilityIDString(value any) string {
	switch typed := value.(type) {
	case bson.ObjectID:
		return typed.Hex()
	case string:
		return typed
	case nil:
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

func availabilityIDFilter(id string) any {
	if objectID, err := bson.ObjectIDFromHex(id); err == nil {
		return objectID
	}
	return id
}

func availabilityStateBSON(state AvailabilityState) bson.M {
	var restoreAt any
	if state.RestoreAt != nil {
		restoreAt = *state.RestoreAt
	}
	return bson.M{
		"token":           state.Token,
		"previousEnabled": state.PreviousEnabled,
		"restoreAt":       restoreAt,
		"pending":         state.Pending,
		"nextAt":          state.NextAt,
	}
}

func (a *mongoAvailabilityAdapter) Sync(ctx context.Context, document *AvailabilityDocument) error {
	if a.kind == "command" {
		if a.cache == nil {
			return errors.New("availability cache unavailable")
		}
		cache, err := a.cache(ctx)
		if err != nil {
			return err
		}
		if cache == nil {
			return errors.New("availability cache unavailable")
		}
		return cache.Del(ctx, document.ChannelID+":commands:"+document.Cmd)
	}
	if document.CreatedFor != "twitch" {
		return errors.New("Only Twitch redemptions are supported")
	}
	twitchClient := a.twitch
	if twitchClient == nil && a.env != nil {
		twitchClient = a.env.Twitch
	}
	if twitchClient == nil {
		return errors.New("Twitch streamer header unavailable")
	}
	requestCtx, cancel := context.WithTimeout(ctx, availabilityRewardTimeout)
	defer cancel()
	query := url.Values{}
	query.Set("broadcaster_id", document.ChannelID)
	query.Set("id", document.RewardID)
	response, err := twitchClient.Helix(
		requestCtx,
		platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: document.ChannelID},
		"PATCH",
		"channel_points/custom_rewards",
		query,
		map[string]any{"is_enabled": document.Enabled},
	)
	if err != nil {
		return err
	}
	var result struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Data    []struct {
			IsEnabled *bool `json:"is_enabled"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body, &result); err != nil {
		return err
	}
	if response.Status < 200 || response.Status > 299 || result.Error != "" {
		message := result.Message
		if message == "" {
			message = "Twitch rejected the reward update"
		}
		return errors.New(message)
	}
	if len(result.Data) == 0 || result.Data[0].IsEnabled == nil || *result.Data[0].IsEnabled != document.Enabled {
		return errors.New("Twitch did not confirm the reward state")
	}
	return nil
}

func (a *mongoAvailabilityAdapter) SetState(ctx context.Context, document *AvailabilityDocument, channelID string, enabled bool, state AvailabilityState) (bool, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return false, err
	}
	filter := bson.M{
		"_id":          document.ID,
		"channelID":    channelID,
		a.enabledField: document.EnabledRaw,
	}
	if document.Availability != nil && document.Availability.TokenPresent {
		filter["availability.token"] = document.Availability.Token
	} else {
		filter["availability.token"] = bson.M{"$exists": false}
	}
	result, err := collection.UpdateOne(ctx, filter, bson.M{
		"$set": bson.M{
			a.enabledField: enabled,
			"availability": availabilityStateBSON(state),
		},
	})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (a *mongoAvailabilityAdapter) AcquireLease(ctx context.Context, id, channelID, owner string, until, now time.Time) (bool, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return false, err
	}
	filter := bson.M{
		"_id":       availabilityIDFilter(id),
		"channelID": channelID,
		"$or": bson.A{
			bson.M{"availabilityLease.until": bson.M{"$exists": false}},
			bson.M{"availabilityLease.until": bson.M{"$lte": now}},
		},
	}
	result, err := collection.UpdateOne(ctx, filter, bson.M{
		"$set": bson.M{
			"availabilityLease": bson.M{"token": owner, "until": until},
		},
	})
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (a *mongoAvailabilityAdapter) RenewLease(ctx context.Context, id, channelID, owner string, until time.Time) (bool, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return false, err
	}
	result, err := collection.UpdateOne(ctx,
		bson.M{"_id": availabilityIDFilter(id), "channelID": channelID, "availabilityLease.token": owner},
		bson.M{"$set": bson.M{"availabilityLease.until": until}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (a *mongoAvailabilityAdapter) Load(ctx context.Context, id, channelID string) (*AvailabilityDocument, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return nil, err
	}
	var raw bson.M
	err = collection.FindOne(ctx, bson.M{"_id": availabilityIDFilter(id), "channelID": channelID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return a.documentFromRaw(raw), nil
}

func (a *mongoAvailabilityAdapter) Restore(ctx context.Context, id, channelID, token string, previousEnabled bool, state AvailabilityState) (bool, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return false, err
	}
	result, err := collection.UpdateOne(ctx,
		bson.M{"_id": availabilityIDFilter(id), "channelID": channelID, "availability.token": token},
		bson.M{"$set": bson.M{
			a.enabledField: previousEnabled,
			"availability": availabilityStateBSON(state),
		}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (a *mongoAvailabilityAdapter) UpdateNextAt(ctx context.Context, id, channelID, token string, nextAt time.Time) (bool, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return false, err
	}
	result, err := collection.UpdateOne(ctx,
		bson.M{"_id": availabilityIDFilter(id), "channelID": channelID, "availability.token": token},
		bson.M{"$set": bson.M{"availability.nextAt": nextAt}},
	)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (a *mongoAvailabilityAdapter) MarkSynced(ctx context.Context, id, channelID, token string, restoreAt *time.Time) (bool, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return false, err
	}
	filter := bson.M{"_id": availabilityIDFilter(id), "channelID": channelID, "availability.token": token}
	var update bson.M
	if restoreAt != nil {
		update = bson.M{"$set": bson.M{
			"availability.pending": false,
			"availability.nextAt":  *restoreAt,
		}}
	} else {
		update = bson.M{"$unset": bson.M{"availability": 1}}
	}
	result, err := collection.UpdateOne(ctx, filter, update)
	if err != nil {
		return false, err
	}
	return result.MatchedCount > 0, nil
}

func (a *mongoAvailabilityAdapter) ReleaseLease(ctx context.Context, id, channelID, owner string) error {
	collection, err := a.collection(ctx)
	if err != nil {
		return err
	}
	_, err = collection.UpdateOne(ctx,
		bson.M{"_id": availabilityIDFilter(id), "channelID": channelID, "availabilityLease.token": owner},
		bson.M{"$unset": bson.M{"availabilityLease": 1}},
	)
	return err
}

func (a *mongoAvailabilityAdapter) FindDue(ctx context.Context, now time.Time, limit int64) ([]AvailabilityDue, error) {
	collection, err := a.collection(ctx)
	if err != nil {
		return nil, err
	}
	cursor, err := collection.Find(ctx,
		bson.M{"availability.nextAt": bson.M{"$lte": now}},
		options.Find().
			SetProjection(bson.M{"_id": 1, "channelID": 1}).
			SetLimit(limit),
	)
	if err != nil {
		return nil, err
	}
	defer cursor.Close(context.Background())
	var rows []bson.M
	if err := cursor.All(ctx, &rows); err != nil {
		return nil, err
	}
	due := make([]AvailabilityDue, 0, len(rows))
	for _, row := range rows {
		due = append(due, AvailabilityDue{
			IDString:  availabilityIDString(row["_id"]),
			ChannelID: doc.String(row, "channelID"),
		})
	}
	return due, nil
}
