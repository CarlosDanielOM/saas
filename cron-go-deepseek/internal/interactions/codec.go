package interactions

import (
	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func optionalString(value any) *string {
	text, ok := value.(string)
	if !ok {
		return nil
	}
	copied := text
	return &copied
}

func optionalStringField(raw bson.M, key string) *string {
	if raw == nil {
		return nil
	}
	value, exists := raw[key]
	if !exists || value == nil {
		return nil
	}
	return optionalString(value)
}

func optionalInt64Field(raw bson.M, key string) *int64 {
	if raw == nil {
		return nil
	}
	value, exists := raw[key]
	if !exists || value == nil {
		return nil
	}
	number := doc.Int(raw, key)
	return &number
}

func nullableInt64Float(value *int64) any {
	if value == nil {
		return nil
	}
	return float64(*value)
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func encodeInteractionState(state *InteractionState) bson.M {
	if state == nil {
		return bson.M{}
	}
	choices := make(bson.A, 0, len(state.Choices))
	for _, choice := range state.Choices {
		entry := bson.M{
			"id":     choice.ID,
			"title":  choice.Title,
			"votes":  float64(choice.Votes),
			"users":  float64(choice.Users),
			"points": float64(choice.Points),
		}
		if choice.ChannelPointsVotes != nil {
			entry["channelPointsVotes"] = float64(*choice.ChannelPointsVotes)
		}
		if choice.Color != nil {
			entry["color"] = *choice.Color
		}
		choices = append(choices, entry)
	}
	return bson.M{
		"kind":       string(state.Kind),
		"id":         state.ID,
		"title":      state.Title,
		"phase":      string(state.Phase),
		"choices":    choices,
		"startedAt":  state.StartedAt,
		"deadline":   nullableString(state.Deadline),
		"endedAt":    nullableString(state.EndedAt),
		"winnerId":   nullableString(state.WinnerID),
		"occurredAt": state.OccurredAt,
		"receipt":    state.Receipt,
		"revision":   float64(state.Revision),
	}
}

func decodeInteractionState(raw bson.M) *InteractionState {
	if raw == nil {
		return nil
	}
	state := &InteractionState{
		Kind:       InteractionKind(doc.String(raw, "kind")),
		ID:         doc.String(raw, "id"),
		Title:      doc.String(raw, "title"),
		Phase:      InteractionPhase(doc.String(raw, "phase")),
		Choices:    make([]InteractionChoice, 0),
		StartedAt:  doc.String(raw, "startedAt"),
		Deadline:   optionalStringField(raw, "deadline"),
		EndedAt:    optionalStringField(raw, "endedAt"),
		WinnerID:   optionalStringField(raw, "winnerId"),
		OccurredAt: doc.String(raw, "occurredAt"),
		Receipt:    doc.String(raw, "receipt"),
		Revision:   int(doc.Int(raw, "revision")),
	}
	if choices := doc.Array(raw, "choices"); choices != nil {
		for _, item := range choices {
			record := doc.Map(item)
			if record == nil {
				continue
			}
			choice := InteractionChoice{
				ID:     doc.String(record, "id"),
				Title:  doc.String(record, "title"),
				Votes:  doc.Int(record, "votes"),
				Users:  doc.Int(record, "users"),
				Points: doc.Int(record, "points"),
			}
			if value, exists := record["channelPointsVotes"]; exists && value != nil {
				number := doc.Int(record, "channelPointsVotes")
				choice.ChannelPointsVotes = &number
			}
			if color, ok := record["color"].(string); ok {
				copied := color
				choice.Color = &copied
			}
			state.Choices = append(state.Choices, choice)
		}
	}
	return state
}

func encodeHypeUser(user HypeUser) bson.M {
	return bson.M{"id": user.ID, "login": user.Login, "name": user.Name}
}

func decodeHypeUser(raw bson.M) HypeUser {
	if raw == nil {
		return HypeUser{}
	}
	return HypeUser{
		ID:    doc.String(raw, "id"),
		Login: doc.String(raw, "login"),
		Name:  doc.String(raw, "name"),
	}
}

func encodeStoredHypeTrain(stored *StoredHypeTrain) bson.M {
	if stored == nil {
		return bson.M{}
	}
	var train any
	if stored.Train != nil {
		topContributions := make(bson.A, 0, len(stored.Train.TopContributions))
		for _, contribution := range stored.Train.TopContributions {
			topContributions = append(topContributions, bson.M{
				"user":  encodeHypeUser(contribution.User),
				"type":  contribution.Type,
				"total": float64(contribution.Total),
			})
		}
		participants := make(bson.A, 0, len(stored.Train.SharedParticipants))
		for _, participant := range stored.Train.SharedParticipants {
			participants = append(participants, encodeHypeUser(participant))
		}
		var allTimeHigh any
		if stored.Train.AllTimeHigh != nil {
			allTimeHigh = bson.M{
				"level": float64(stored.Train.AllTimeHigh.Level),
				"total": float64(stored.Train.AllTimeHigh.Total),
			}
		}
		train = bson.M{
			"id":                 stored.Train.ID,
			"phase":              stored.Train.Phase,
			"level":              float64(stored.Train.Level),
			"total":              float64(stored.Train.Total),
			"progress":           nullableInt64Float(stored.Train.Progress),
			"goal":               nullableInt64Float(stored.Train.Goal),
			"topContributions":   topContributions,
			"allTimeHigh":        allTimeHigh,
			"type":               stored.Train.Type,
			"shared":             stored.Train.Shared,
			"sharedParticipants": participants,
			"startedAt":          stored.Train.StartedAt,
			"expiresAt":          nullableString(stored.Train.ExpiresAt),
			"endedAt":            nullableString(stored.Train.EndedAt),
			"cooldownEndsAt":     nullableString(stored.Train.CooldownEndsAt),
		}
	}
	receipts := make(bson.A, 0, len(stored.Receipts))
	for _, receipt := range stored.Receipts {
		receipts = append(receipts, receipt)
	}
	var cleared any
	if stored.Cleared != nil {
		cleared = bson.M{
			"id":        stored.Cleared.ID,
			"startedAt": stored.Cleared.StartedAt,
			"at":        stored.Cleared.At,
		}
	}
	return bson.M{
		"train":      train,
		"occurredAt": stored.OccurredAt,
		"receipts":   receipts,
		"cleared":    cleared,
	}
}

func decodeStoredHypeTrain(raw bson.M) *StoredHypeTrain {
	if raw == nil {
		return nil
	}
	stored := &StoredHypeTrain{
		OccurredAt: doc.String(raw, "occurredAt"),
		Receipts:   make([]string, 0),
	}
	if receipts := doc.Array(raw, "receipts"); receipts != nil {
		for _, item := range receipts {
			if text, ok := item.(string); ok {
				stored.Receipts = append(stored.Receipts, text)
			}
		}
	}
	if trainRaw := doc.Map(raw, "train"); trainRaw != nil {
		train := &HypeTrain{
			ID:                 doc.String(trainRaw, "id"),
			Phase:              doc.String(trainRaw, "phase"),
			Level:              doc.Int(trainRaw, "level"),
			Total:              doc.Int(trainRaw, "total"),
			Progress:           optionalInt64Field(trainRaw, "progress"),
			Goal:               optionalInt64Field(trainRaw, "goal"),
			TopContributions:   make([]HypeContribution, 0),
			Type:               doc.String(trainRaw, "type"),
			Shared:             doc.Bool(trainRaw, "shared"),
			SharedParticipants: make([]HypeUser, 0),
			StartedAt:          doc.String(trainRaw, "startedAt"),
			ExpiresAt:          optionalStringField(trainRaw, "expiresAt"),
			EndedAt:            optionalStringField(trainRaw, "endedAt"),
			CooldownEndsAt:     optionalStringField(trainRaw, "cooldownEndsAt"),
		}
		if highRaw := doc.Map(trainRaw, "allTimeHigh"); highRaw != nil {
			train.AllTimeHigh = &HypeAllTimeHigh{
				Level: doc.Int(highRaw, "level"),
				Total: doc.Int(highRaw, "total"),
			}
		}
		if contributions := doc.Array(trainRaw, "topContributions"); contributions != nil {
			for _, item := range contributions {
				record := doc.Map(item)
				if record == nil {
					continue
				}
				train.TopContributions = append(train.TopContributions, HypeContribution{
					User:  decodeHypeUser(doc.Map(record, "user")),
					Type:  doc.String(record, "type"),
					Total: doc.Int(record, "total"),
				})
			}
		}
		if participants := doc.Array(trainRaw, "sharedParticipants"); participants != nil {
			for _, item := range participants {
				record := doc.Map(item)
				if record != nil {
					train.SharedParticipants = append(train.SharedParticipants, decodeHypeUser(record))
				}
			}
		}
		stored.Train = train
	}
	if clearedRaw := doc.Map(raw, "cleared"); clearedRaw != nil {
		stored.Cleared = &HypeTrainCleared{
			ID:        doc.String(clearedRaw, "id"),
			StartedAt: doc.String(clearedRaw, "startedAt"),
			At:        doc.String(clearedRaw, "at"),
		}
	}
	return stored
}

func encodeStoredAdBreak(stored *StoredAdBreak) bson.M {
	if stored == nil {
		return bson.M{}
	}
	receipts := make(bson.A, 0, len(stored.Receipts))
	for _, receipt := range stored.Receipts {
		receipts = append(receipts, receipt)
	}
	return bson.M{
		"ad": bson.M{
			"startedAt": stored.Ad.StartedAt,
			"duration":  float64(stored.Ad.Duration),
			"automatic": stored.Ad.Automatic,
		},
		"occurredAt": stored.OccurredAt,
		"receipts":   receipts,
	}
}

func decodeStoredAdBreak(raw bson.M) *StoredAdBreak {
	if raw == nil {
		return nil
	}
	adRaw := doc.Map(raw, "ad")
	stored := &StoredAdBreak{
		OccurredAt: doc.String(raw, "occurredAt"),
		Receipts:   make([]string, 0),
	}
	if adRaw != nil {
		stored.Ad = AdBreak{
			StartedAt: doc.String(adRaw, "startedAt"),
			Duration:  doc.Int(adRaw, "duration"),
			Automatic: doc.Bool(adRaw, "automatic"),
		}
	}
	if receipts := doc.Array(raw, "receipts"); receipts != nil {
		for _, item := range receipts {
			if text, ok := item.(string); ok {
				stored.Receipts = append(stored.Receipts, text)
			}
		}
	}
	return stored
}
