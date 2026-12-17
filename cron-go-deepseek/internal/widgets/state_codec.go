package widgets

import (
	"dimacron/internal/doc"
)

func mapValueAt(raw map[string]any, key string) (any, bool) {
	if raw == nil {
		return nil, false
	}
	value, ok := raw[key]
	return value, ok
}

func stringValueAt(raw map[string]any, key string) string {
	value, ok := mapValueAt(raw, key)
	if !ok {
		return ""
	}
	text, _ := value.(string)
	return text
}

func boolValueAt(raw map[string]any, key string) bool {
	value, ok := mapValueAt(raw, key)
	if !ok {
		return false
	}
	flag, _ := value.(bool)
	return flag
}

func nullableStringAt(raw map[string]any, key string) *string {
	value, ok := mapValueAt(raw, key)
	if !ok || value == nil {
		return nil
	}
	text, ok := value.(string)
	if !ok {
		return nil
	}
	return ptrString(text)
}

func nullableIntAt(raw map[string]any, key string) *int {
	value, ok := mapValueAt(raw, key)
	if !ok || value == nil {
		return nil
	}
	number, ok := numericValueToInt64(value)
	if !ok {
		return nil
	}
	return ptrInt(int(number))
}

func nullableInt64At(raw map[string]any, key string) *int64 {
	value, ok := mapValueAt(raw, key)
	if !ok || value == nil {
		return nil
	}
	number, ok := numericValueToInt64(value)
	if !ok {
		return nil
	}
	return ptrInt64(number)
}

func intAt(raw map[string]any, key string, fallback int) int {
	value, ok := mapValueAt(raw, key)
	if !ok || value == nil {
		return fallback
	}
	number, ok := numericValueToInt64(value)
	if !ok {
		return fallback
	}
	return int(number)
}

func int64At(raw map[string]any, key string, fallback int64) int64 {
	value, ok := mapValueAt(raw, key)
	if !ok || value == nil {
		return fallback
	}
	number, ok := numericValueToInt64(value)
	if !ok {
		return fallback
	}
	return number
}

func stringsAt(raw map[string]any, key string) []string {
	value, ok := mapValueAt(raw, key)
	if !ok || value == nil {
		return []string{}
	}
	array := doc.Array(value)
	if array == nil {
		return []string{}
	}
	out := make([]string, 0, len(array))
	for _, item := range array {
		if text, ok := item.(string); ok {
			out = append(out, text)
		} else {
			out = append(out, doc.String(item))
		}
	}
	return out
}

func intsAt(raw map[string]any, key string) []int {
	value, ok := mapValueAt(raw, key)
	if !ok || value == nil {
		return []int{}
	}
	array := doc.Array(value)
	if array == nil {
		return []int{}
	}
	out := make([]int, 0, len(array))
	for _, item := range array {
		number, ok := numericValueToInt64(item)
		if !ok {
			out = append(out, 0)
			continue
		}
		out = append(out, int(number))
	}
	return out
}

func decodeSequenceMap(raw map[string]any) Sequence {
	return Sequence{
		Character:        boolValueAt(raw, "character"),
		FixedCharacterID: nullableStringAt(raw, "fixedCharacterId"),
		Poll:             boolValueAt(raw, "poll"),
		Perks:            boolValueAt(raw, "perks"),
		PerkCount:        intAt(raw, "perkCount", 0),
	}
}

func decodeLayoutMap(raw map[string]any) Layout {
	if raw == nil {
		return Layout{}
	}
	return Layout{
		CameraCorner:             stringValueAt(raw, "cameraCorner"),
		CameraWidth:              intAt(raw, "cameraWidth", 0),
		CameraHeight:             intAt(raw, "cameraHeight", 0),
		LoadoutMode:              stringValueAt(raw, "loadoutMode"),
		AutoCompact:              boolValueAt(raw, "autoCompact"),
		ProgressStyle:            stringValueAt(raw, "progressStyle"),
		ShowActive:               boolValueAt(raw, "showActive"),
		ShowInfo:                 boolValueAt(raw, "showInfo"),
		ShowProgress:             boolValueAt(raw, "showProgress"),
		HideActiveDuringGameplay: boolValueAt(raw, "hideActiveDuringGameplay"),
	}
}

func decodeConfigMap(raw map[string]any) Config {
	config := defaultConfig()
	if raw == nil {
		return config
	}
	if value, ok := mapValueAt(raw, "perkTuning"); ok && value != nil {
		tuning := make(map[string]PerkTuning)
		if entries := doc.Map(value); entries != nil {
			for id, rawTuning := range entries {
				row := doc.Map(rawTuning)
				if row == nil {
					continue
				}
				tuning[id] = PerkTuning{
					Copies: intAt(row, "copies", 1),
					Weight: intAt(row, "weight", 1),
				}
			}
		}
		config.PerkTuning = tuning
	}
	if value, ok := mapValueAt(raw, "subWheels"); ok && value != nil {
		wheels := []SubWheel{}
		if array := doc.Array(value); array != nil {
			wheels = make([]SubWheel, 0, len(array))
			for _, rawWheel := range array {
				row := doc.Map(rawWheel)
				if row == nil {
					continue
				}
				wheels = append(wheels, SubWheel{
					ID:      stringValueAt(row, "id"),
					Role:    Role(stringValueAt(row, "role")),
					Name:    stringValueAt(row, "name"),
					PerkIDs: stringsAt(row, "perkIds"),
					Copies:  intAt(row, "copies", 1),
					Weight:  intAt(row, "weight", 1),
				})
			}
		}
		config.SubWheels = wheels
	}
	if value, ok := mapValueAt(raw, "sequences"); ok && value != nil {
		sequences := make(map[string]Sequence)
		if entries := doc.Map(value); entries != nil {
			for role, rawSequence := range entries {
				if row := doc.Map(rawSequence); row != nil {
					sequences[role] = decodeSequenceMap(row)
				}
			}
		}
		config.Sequences = sequences
	}
	if value, ok := mapValueAt(raw, "layout"); ok && value != nil {
		if row := doc.Map(value); row != nil {
			config.Layout = decodeLayoutMap(row)
		}
	}
	if value, ok := mapValueAt(raw, "targets"); ok && value != nil {
		targets := make(map[string]int)
		if entries := doc.Map(value); entries != nil {
			for role, rawTarget := range entries {
				if n, ok := numericValueToInt64(rawTarget); ok {
					targets[role] = int(n)
				}
			}
		}
		config.Targets = targets
	}
	if value, ok := mapValueAt(raw, "language"); ok && value != nil {
		if text, ok := value.(string); ok {
			config.Language = text
		}
	}
	if value, ok := mapValueAt(raw, "characterDesign"); ok && value != nil {
		if text, ok := value.(string); ok {
			config.CharacterDesign = CharacterDesign(text)
		}
	}
	if value, ok := mapValueAt(raw, "spinSeconds"); ok && value != nil {
		config.SpinSeconds = intAt(raw, "spinSeconds", config.SpinSeconds)
	}
	if value, ok := mapValueAt(raw, "pollSeconds"); ok && value != nil {
		config.PollSeconds = intAt(raw, "pollSeconds", config.PollSeconds)
	}
	if value, ok := mapValueAt(raw, "channelPointsVoting"); ok && value != nil {
		if flag, ok := value.(bool); ok {
			config.ChannelPointsVoting = flag
		}
	}
	if value, ok := mapValueAt(raw, "channelPointsPerVote"); ok && value != nil {
		config.ChannelPointsPerVote = intAt(raw, "channelPointsPerVote", config.ChannelPointsPerVote)
	}
	if value, ok := mapValueAt(raw, "jokerChance"); ok && value != nil {
		config.JokerChance = intAt(raw, "jokerChance", config.JokerChance)
	}
	if value, ok := mapValueAt(raw, "jokerPointsPerVote"); ok && value != nil {
		config.JokerPointsPerVote = intAt(raw, "jokerPointsPerVote", config.JokerPointsPerVote)
	}
	if value, ok := mapValueAt(raw, "includeUnavailable"); ok && value != nil {
		if flag, ok := value.(bool); ok {
			config.IncludeUnavailable = flag
		}
	}
	if value, ok := mapValueAt(raw, "excludedIds"); ok && value != nil {
		config.ExcludedIDs = stringsAt(raw, "excludedIds")
	}
	return config
}

func decodeDrawMap(raw map[string]any) *Draw {
	if raw == nil {
		return nil
	}
	return &Draw{
		ID:        stringValueAt(raw, "id"),
		Kind:      stringValueAt(raw, "kind"),
		Design:    CharacterDesign(stringValueAt(raw, "design")),
		ItemID:    stringValueAt(raw, "itemId"),
		PoolIDs:   stringsAt(raw, "poolIds"),
		Slot:      intAt(raw, "slot", 0),
		WheelID:   nullableStringAt(raw, "wheelId"),
		StartedAt: int64At(raw, "startedAt", 0),
		EndsAt:    int64At(raw, "endsAt", 0),
	}
}

func decodeRunMap(raw map[string]any) *Run {
	if raw == nil {
		return nil
	}
	run := &Run{
		ID:          stringValueAt(raw, "id"),
		CharacterID: nullableStringAt(raw, "characterId"),
		PerkIDs:     stringsAt(raw, "perkIds"),
		Cards:       intsAt(raw, "cards"),
		Votes:       intsAt(raw, "votes"),
		WinningCard: nullableIntAt(raw, "winningCard"),
		PerkCount:   nullableIntAt(raw, "perkCount"),
		PollID:      nullableStringAt(raw, "pollId"),
		ChoiceIDs:   stringsAt(raw, "choiceIds"),
		PollTitle:   stringValueAt(raw, "pollTitle"),
		PollEndsAt:  nullableInt64At(raw, "pollEndsAt"),
		Error:       nullableStringAt(raw, "error"),
	}
	if rawJoker, ok := mapValueAt(raw, "joker"); ok && rawJoker != nil {
		if flag, ok := rawJoker.(bool); ok {
			run.Joker = ptrBool(flag)
		}
	}
	if rawOperation, ok := mapValueAt(raw, "operation"); ok && rawOperation != nil {
		if text, ok := rawOperation.(string); ok {
			operation := Operation(text)
			run.Operation = &operation
		}
	}
	if rawSequence, ok := mapValueAt(raw, "sequence"); ok && rawSequence != nil {
		if row := doc.Map(rawSequence); row != nil {
			sequence := decodeSequenceMap(row)
			run.Sequence = &sequence
		}
	}
	if rawDraw, ok := mapValueAt(raw, "draw"); ok && rawDraw != nil {
		if row := doc.Map(rawDraw); row != nil {
			run.Draw = decodeDrawMap(row)
		}
	}
	if rawVotes, ok := mapValueAt(raw, "channelPointsVotes"); ok && rawVotes != nil {
		run.ChannelPointsVotes = intsAt(raw, "channelPointsVotes")
	}
	return run
}

func stateFromMap(raw any) State {
	document := doc.Map(raw)
	if document == nil {
		return Initial()
	}
	state := State{
		PackID:  stringValueAt(document, "packId"),
		Config:  decodeConfigMap(doc.Map(document, "config")),
		Visible: boolValueAt(document, "visible"),
		Phase:   Phase(stringValueAt(document, "phase")),
		NextAt:  nullableInt64At(document, "nextAt"),
	}
	if state.PackID == "" {
		state.PackID = "dbd-killer-challenge"
	}
	if state.Phase == "" {
		state.Phase = PhaseIdle
	}
	if rawRun, ok := mapValueAt(document, "run"); ok && rawRun != nil {
		if row := doc.Map(rawRun); row != nil {
			state.Run = decodeRunMap(row)
		}
	}
	if value, ok := mapValueAt(document, "wins"); ok && value != nil {
		wins := make(map[string]int)
		if entries := doc.Map(value); entries != nil {
			for role, rawCount := range entries {
				if count, ok := numericValueToInt64(rawCount); ok {
					wins[role] = int(count)
				}
			}
		}
		state.Wins = wins
	}
	if value, ok := mapValueAt(document, "loadouts"); ok && value != nil {
		loadouts := make(map[string]Loadout)
		if entries := doc.Map(value); entries != nil {
			for role, rawLoadout := range entries {
				row := doc.Map(rawLoadout)
				if row == nil {
					continue
				}
				loadouts[role] = Loadout{
					CharacterID: nullableStringAt(row, "characterId"),
					PerkIDs:     stringsAt(row, "perkIds"),
				}
			}
		}
		state.Loadouts = loadouts
	}
	return state
}

func decodeEventActionMap(raw map[string]any) DbdEventAction {
	action := DbdEventAction{
		Type: stringValueAt(raw, "type"),
		Role: stringValueAt(raw, "role"),
	}
	if value, ok := mapValueAt(raw, "amount"); ok && value != nil {
		if n, valid := numericValueToInt64(value); valid {
			action.Amount = ptrInt(int(n))
		}
	}
	if value, ok := mapValueAt(raw, "perkIds"); ok && value != nil {
		array := doc.Array(value)
		if array != nil {
			perkIDs := make([]string, 0, len(array))
			for _, item := range array {
				if text, ok := item.(string); ok {
					perkIDs = append(perkIDs, text)
				}
			}
			action.PerkIDs = &perkIDs
		}
	}
	return action
}

func eventSettingsFromMap(raw map[string]any) *DbdEventSettings {
	if raw == nil {
		return nil
	}
	settings := &DbdEventSettings{
		Enabled:         boolValueAt(raw, "enabled"),
		Active:          boolValueAt(raw, "active"),
		ActiveSince:     nullableInt64At(raw, "activeSince"),
		AllowTestEvents: boolValueAt(raw, "allowTestEvents"),
		Rules:           []DbdEventRule{},
	}
	if value, ok := mapValueAt(raw, "rules"); ok && value != nil {
		if array := doc.Array(value); array != nil {
			rules := make([]DbdEventRule, 0, len(array))
			for _, rawRule := range array {
				row := doc.Map(rawRule)
				if row == nil {
					continue
				}
				rule := DbdEventRule{
					ID:      stringValueAt(row, "id"),
					Enabled: boolValueAt(row, "enabled"),
					Event:   stringValueAt(row, "event"),
					MinBits: intAt(row, "minBits", 1),
					MaxBits: nullableIntAt(row, "maxBits"),
					Action:  decodeEventActionMap(doc.Map(row, "action")),
				}
				rules = append(rules, rule)
			}
			settings.Rules = rules
		}
	}
	return settings
}

func decodeReceipts(raw map[string]any) []Receipt {
	receipts := []Receipt{}
	value, ok := mapValueAt(raw, "receipts")
	if !ok || value == nil {
		return receipts
	}
	array := doc.Array(value)
	if array == nil {
		return receipts
	}
	receipts = make([]Receipt, 0, len(array))
	for _, rawReceipt := range array {
		row := doc.Map(rawReceipt)
		if row == nil {
			continue
		}
		receipts = append(receipts, Receipt{
			Key:         stringValueAt(row, "key"),
			Fingerprint: stringValueAt(row, "fingerprint"),
			At:          int64At(row, "at", 0),
		})
	}
	return receipts
}

func decodeEventReceipts(raw map[string]any) []EventReceipt {
	receipts := []EventReceipt{}
	value, ok := mapValueAt(raw, "eventReceipts")
	if !ok || value == nil {
		return receipts
	}
	array := doc.Array(value)
	if array == nil {
		return receipts
	}
	receipts = make([]EventReceipt, 0, len(array))
	for _, rawReceipt := range array {
		row := doc.Map(rawReceipt)
		if row == nil {
			continue
		}
		receipts = append(receipts, EventReceipt{
			Key: stringValueAt(row, "key"),
			At:  int64At(row, "at", 0),
		})
	}
	return receipts
}

func decodeStoredDocument(raw map[string]any) *Stored {
	if raw == nil {
		return nil
	}
	stored := &Stored{
		ID:            stringValueAt(raw, "_id"),
		Revision:      intAt(raw, "revision", 0),
		State:         stateFromMap(doc.Map(raw, "state")),
		TokenHash:     nullableStringAt(raw, "tokenHash"),
		DueAt:         nullableInt64At(raw, "dueAt"),
		Receipts:      decodeReceipts(raw),
		EventReceipts: decodeEventReceipts(raw),
	}
	if value, ok := mapValueAt(raw, "eventSettings"); ok && value != nil {
		stored.EventSettings = eventSettingsFromMap(doc.Map(value))
	}
	return stored
}

func decodeOverlayToken(raw map[string]any) *OverlayTokenDocument {
	if raw == nil {
		return nil
	}
	result := &OverlayTokenDocument{
		TokenHash: nullableStringAt(raw, "tokenHash"),
	}
	if value, ok := mapValueAt(raw, "overlayToken"); ok && value != nil {
		row := doc.Map(value)
		if row != nil {
			result.OverlayToken = &EncryptedOverlayToken{
				IV:      stringValueAt(row, "iv"),
				Content: stringValueAt(row, "content"),
			}
		}
	}
	return result
}
