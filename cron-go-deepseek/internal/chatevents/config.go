package chatevents

import (
	"context"
	"errors"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/collections"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"dimacron/internal/eventsub"
)

const (
	eventsubsCollectionName = "eventsubs"
	bitsRulesCollectionName = "bits_rules"
	commandsCollectionName  = "commands"
	usersCollectionName     = "users"
)

func findOneDocument(ctx context.Context, collection *mongo.Collection, filter bson.M, opts ...*options.FindOneOptionsBuilder) (map[string]any, error) {
	findOptions := options.FindOne()
	if len(opts) > 0 && opts[0] != nil {
		findOptions = opts[0]
	}
	var document bson.M
	err := collection.FindOne(ctx, filter, findOptions).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if document == nil {
		return map[string]any{}, nil
	}
	return map[string]any(document), nil
}

func chatEventsubConfigFromDocument(document map[string]any) *domain.ChatEventsubConfig {
	if document == nil {
		return nil
	}
	config := &domain.ChatEventsubConfig{
		Enabled:            jsTruthy(document["enabled"]),
		Message:            doc.String(document, "message"),
		Type:               doc.String(document, "type"),
		TodayFollows:       jsTruthy(document["todayFollows"]),
		ModiversaryMessage: doc.String(document, "modiversaryMessage"),
		Document:           document,
	}
	if idRaw, exists := document["_id"]; exists && jsTruthy(idRaw) {
		config.ID = jsString(idRaw)
	}
	if flag, ok := document["watchStreakEnabled"].(bool); ok {
		value := flag
		config.WatchStreakEnabled = &value
	}
	if flag, ok := document["modiversaryEnabled"].(bool); ok {
		value := flag
		config.ModiversaryEnabled = &value
	}
	if tiers, exists := document["cheerTiers"]; exists {
		config.CheerTiers = tiers
		config.HasCheerTiers = true
	}
	return config
}

func findEventsubConfigDocument(ctx context.Context, database *mongo.Database, channelID, originalEventType string) (map[string]any, error) {
	collection := database.Collection(eventsubsCollectionName)
	if originalEventType == eventsub.CanonicalBitsEventType || eventsub.IsLegacyBitsEventType(originalEventType) {
		canonical, err := findOneDocument(ctx, collection, bson.M{
			"channelID": channelID,
			"type":      eventsub.CanonicalBitsEventType,
		})
		if err != nil {
			return nil, err
		}
		if canonical != nil {
			return canonical, nil
		}
		equivalents := eventsub.GetEquivalentEventsubTypes(originalEventType)
		legacy := make(bson.A, 0, len(equivalents))
		for _, eventType := range equivalents {
			if eventType != eventsub.CanonicalBitsEventType {
				legacy = append(legacy, eventType)
			}
		}
		return findOneDocument(ctx, collection, bson.M{
			"channelID": channelID,
			"type":      bson.M{"$in": legacy},
		})
	}
	return findOneDocument(ctx, collection, bson.M{
		"channelID": channelID,
		"type":      originalEventType,
	})
}

// GetEventsubConfig mirrors the lazy dependency's EventSub lookup, including
// canonical-first bits resolution and legacy type fallback.
func (c *Client) GetEventsubConfig(ctx context.Context, channelID, originalEventType string) (*domain.ChatEventsubConfig, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	database, err := c.database(ctx, "ChatAnnouncements")
	if err != nil {
		return nil, err
	}
	document, err := findEventsubConfigDocument(ctx, database, channelID, originalEventType)
	if err != nil {
		return nil, err
	}
	if document == nil {
		return nil, nil
	}
	return chatEventsubConfigFromDocument(document), nil
}

func parseStoredBitsRules(document map[string]any) []domain.ChatBitsRule {
	if document == nil {
		return []domain.ChatBitsRule{}
	}
	rawRules := doc.Array(document, "rules")
	if rawRules == nil {
		return []domain.ChatBitsRule{}
	}
	out := make([]domain.ChatBitsRule, 0, len(rawRules))
	for _, rawRule := range rawRules {
		ruleDocument := doc.Map(rawRule)
		if ruleDocument == nil {
			continue
		}
		rule := domain.ChatBitsRule{
			ID:      doc.String(ruleDocument, "id"),
			Name:    doc.String(ruleDocument, "name"),
			Enabled: jsTruthy(doc.Get(ruleDocument, "enabled")),
			Alert:   jsTruthy(doc.Get(ruleDocument, "alert")),
		}
		if minNumber := jsNumber(doc.Get(ruleDocument, "min")); isFiniteNumber(minNumber) {
			rule.Min = int64FromNumber(minNumber)
		}
		if rawMax, exists := ruleDocument["max"]; exists && rawMax != nil {
			if maxNumber := jsNumber(rawMax); isFiniteNumber(maxNumber) {
				value := int64FromNumber(maxNumber)
				rule.Max = &value
			}
		}
		mode := "default"
		message := ""
		if chatDocument := doc.Map(ruleDocument, "chat"); chatDocument != nil {
			if rawMode, exists := chatDocument["mode"]; exists {
				if text, ok := rawMode.(string); ok {
					mode = text
				}
			}
			message = doc.String(chatDocument, "message")
		}
		rule.Chat = domain.ChatBitsChat{Mode: mode, Message: message}
		out = append(out, rule)
	}
	return out
}

func findBitsEventsubDocument(ctx context.Context, database *mongo.Database, channelID string) (map[string]any, error) {
	collection := database.Collection(eventsubsCollectionName)
	canonical, err := findOneDocument(ctx, collection, bson.M{
		"channelID": channelID,
		"type":      eventsub.CanonicalBitsEventType,
	})
	if err != nil {
		return nil, err
	}
	if canonical != nil {
		return canonical, nil
	}
	legacy := make(bson.A, 0, len(eventsub.LegacyBitsEventTypes))
	for _, eventType := range eventsub.LegacyBitsEventTypes {
		legacy = append(legacy, eventType)
	}
	return findOneDocument(ctx, collection, bson.M{
		"channelID": channelID,
		"type":      bson.M{"$in": legacy},
	})
}

// GetBitsRules ports loadBitsRules(channelID, config.cheerTiers): stored shared
// rules win, otherwise legacy cheer tiers (or the canonical/legacy EventSub
// document when cheerTiers was absent) are converted.
func (c *Client) GetBitsRules(ctx context.Context, channelID string, config domain.ChatEventsubConfig) ([]domain.ChatBitsRule, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	database, err := c.database(ctx, "bits-rules")
	if err != nil {
		return nil, err
	}
	stored, err := findOneDocument(ctx, database.Collection(bitsRulesCollectionName), bson.M{"_id": channelID})
	if err != nil {
		return nil, err
	}
	if stored != nil {
		return parseStoredBitsRules(stored), nil
	}
	var tiers any
	if config.HasCheerTiers {
		tiers = config.CheerTiers
	} else {
		eventsubDocument, err := findBitsEventsubDocument(ctx, database, channelID)
		if err != nil {
			return nil, err
		}
		if eventsubDocument != nil {
			tiers = doc.Get(eventsubDocument, "cheerTiers")
		}
	}
	return domain.RulesFromLegacyTiers(tiers), nil
}

// ShouldSkipLegacyBits ports the legacy bits suppression check: skip when a
// canonical bits subscription was created at/before the event occurrence (or
// has an invalid created_at).
func (c *Client) ShouldSkipLegacyBits(ctx context.Context, event domain.Envelope, originalEventType string) (bool, error) {
	ctx = normalizeContext(ctx)
	if !eventsub.IsLegacyBitsEventType(originalEventType) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	database, err := c.database(ctx, "ChatAnnouncements")
	if err != nil {
		return false, err
	}
	findOptions := options.FindOne().
		SetSort(bson.D{{Key: "created_at", Value: 1}}).
		SetProjection(bson.M{"created_at": 1})
	canonical, err := findOneDocument(ctx, database.Collection(eventsubsCollectionName), bson.M{
		"channelID": event.ChannelID,
		"type":      eventsub.CanonicalBitsEventType,
		"enabled":   true,
	}, findOptions)
	if err != nil {
		return false, err
	}
	if canonical == nil {
		return false, nil
	}
	createdText := jsTruthyString(doc.Get(canonical, "created_at"))
	createdMs, valid := parseDateMillis(createdText)
	if !valid {
		return true, nil
	}
	return createdMs <= event.OccurredAt.UnixMilli(), nil
}

// HasNewerLifecycleEvent mirrors the baseline newer stream lifecycle guard on
// domain_events rows: non-test stream.started/ended events occurring later, or
// at the same instant with a greater ObjectID.
func (c *Client) HasNewerLifecycleEvent(ctx context.Context, event domain.Envelope) (bool, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	database, err := c.database(ctx, "ChatAnnouncements")
	if err != nil {
		return false, err
	}
	filter := bson.M{
		"channelID": event.ChannelID,
		"source":    bson.M{"$ne": "twitch-eventsub-test"},
		"type":      bson.M{"$in": bson.A{"stream.started", "stream.ended"}},
		"$or": bson.A{
			bson.M{"occurredAt": bson.M{"$gt": event.OccurredAt}},
			bson.M{
				"occurredAt": event.OccurredAt,
				"_id":        bson.M{"$gt": event.ID},
			},
		},
	}
	document, err := findOneDocument(ctx, database.Collection(collections.DomainEvents), filter,
		options.FindOne().SetProjection(bson.M{"_id": 1}))
	if err != nil {
		return false, err
	}
	return document != nil, nil
}

// HasCommands mirrors CommandsSchema.exists({ channelID }).
func (c *Client) HasCommands(ctx context.Context, channelID string) (bool, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	database, err := c.database(ctx, "ChatAnnouncements")
	if err != nil {
		return false, err
	}
	collection := database.Collection(commandsCollectionName)
	err = collection.FindOne(ctx, bson.M{"channelID": channelID},
		options.FindOne().SetProjection(bson.M{"_id": 1})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// GetLanguage mirrors users.findOne({ accounts: { $elemMatch: { id, type:
// 'twitch' } } }, { language: 1 }).lean() and returns es only when stored
// language is exactly 'es'.
func (c *Client) GetLanguage(ctx context.Context, channelID string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	database, err := c.database(ctx, "ChatAnnouncements")
	if err != nil {
		return "", err
	}
	filter := bson.M{
		"accounts": bson.M{
			"$elemMatch": bson.M{"id": channelID, "type": "twitch"},
		},
	}
	user, err := findOneDocument(ctx, database.Collection(usersCollectionName), filter,
		options.FindOne().SetProjection(bson.M{"language": 1, "_id": 0}))
	if err != nil {
		return "", err
	}
	if user != nil && doc.String(user, "language") == "es" {
		return "es", nil
	}
	return "en", nil
}
