package widgets

import (
	"dimacron/internal/doc"
	"dimacron/internal/domain"
)

type EventRole string

const (
	EventRoleCurrent  EventRole = "current"
	EventRoleKiller   EventRole = "killer"
	EventRoleSurvivor EventRole = "survivor"
	EventRoleBoth     EventRole = "both"
)

// DbdEventAction is one validated widget event rule action.
type DbdEventAction struct {
	Type    string    `bson:"type" json:"type"`
	Role    string    `bson:"role" json:"role"`
	Amount  *int      `bson:"amount,omitempty" json:"amount,omitempty"`
	PerkIDs *[]string `bson:"perkIds,omitempty" json:"perkIds,omitempty"`
}

// DbdEventRule is one channel Bits event rule.
type DbdEventRule struct {
	ID      string         `bson:"id" json:"id"`
	Enabled bool           `bson:"enabled" json:"enabled"`
	Event   string         `bson:"event" json:"event"`
	MinBits int            `bson:"minBits" json:"minBits"`
	MaxBits *int           `bson:"maxBits" json:"maxBits"`
	Action  DbdEventAction `bson:"action" json:"action"`
}

// DbdEventSettings is the stored widget event rule configuration.
type DbdEventSettings struct {
	Enabled         bool           `bson:"enabled" json:"enabled"`
	Active          bool           `bson:"active" json:"active"`
	ActiveSince     *int64         `bson:"activeSince" json:"activeSince"`
	AllowTestEvents bool           `bson:"allowTestEvents" json:"allowTestEvents"`
	Rules           []DbdEventRule `bson:"rules" json:"rules"`
}

// DefaultEventSettings mirrors defaultEventSettings().
func DefaultEventSettings() DbdEventSettings {
	return DbdEventSettings{Rules: []DbdEventRule{}}
}

var dbdRoleActions = map[string]bool{
	"remove-wins":    true,
	"set-win-target": true,
	"add-win-target": true,
}

func eventSettingsFields(data map[string]any, allowed ...string) error {
	for key := range data {
		if !allowedKey(key, allowed...) {
			return fail("invalid", "Unknown widget event setting")
		}
	}
	return nil
}

// ParseEventSettings mirrors eventSettings(input, now) from event-model.ts.
func ParseEventSettings(input any, now int64) (DbdEventSettings, error) {
	data, err := objectValue(input)
	if err != nil {
		return DbdEventSettings{}, err
	}
	if err := eventSettingsFields(data, "enabled", "active", "allowTestEvents", "rules"); err != nil {
		return DbdEventSettings{}, err
	}
	enabled, err := booleanValue(data["enabled"], "enabled")
	if err != nil {
		return DbdEventSettings{}, err
	}
	active, err := booleanValue(data["active"], "active")
	if err != nil {
		return DbdEventSettings{}, err
	}
	allowTestEvents, err := booleanValue(data["allowTestEvents"], "allowTestEvents")
	if err != nil {
		return DbdEventSettings{}, err
	}
	rawRules := docArrayOf(data["rules"])
	if rawRules == nil || len(rawRules) > 100 {
		return DbdEventSettings{}, fail("invalid", "Use at most 100 widget event rules")
	}
	rules := make([]DbdEventRule, 0, len(rawRules))
	for _, rawRule := range rawRules {
		rule, err := objectValue(rawRule)
		if err != nil {
			return DbdEventSettings{}, err
		}
		if err := eventSettingsFields(rule, "id", "enabled", "event", "minBits", "maxBits", "action"); err != nil {
			return DbdEventSettings{}, err
		}
		eventType, ok := rule["event"].(string)
		if !ok || eventType != "channel.bits.received" {
			return DbdEventSettings{}, fail("invalid", "Unsupported DBD event")
		}
		minBits, err := integerValue(rule["minBits"], "minBits", 1, maxSafeInteger)
		if err != nil {
			return DbdEventSettings{}, err
		}
		var maxBits *int
		if value, exists := rule["maxBits"]; exists {
			if value == nil {
				maxBits = nil
			} else {
				parsed, err := integerValue(value, "maxBits", int64(minBits), maxSafeInteger)
				if err != nil {
					return DbdEventSettings{}, err
				}
				maxBits = ptrInt(parsed)
			}
		} else {
			if _, err := integerValue(nil, "maxBits", int64(minBits), maxSafeInteger); err != nil {
				return DbdEventSettings{}, err
			}
		}
		actionData, err := objectValue(rule["action"])
		if err != nil {
			return DbdEventSettings{}, err
		}
		roleValue, ok := actionData["role"].(string)
		if !ok || !allowedKey(roleValue, "current", "killer", "survivor", "both") {
			return DbdEventSettings{}, fail("invalid", "Invalid event action role")
		}
		actionType, typeIsString := actionData["type"].(string)
		var parsedAction DbdEventAction
		if typeIsString && actionType == "reset-wins" {
			if err := eventSettingsFields(actionData, "type", "role"); err != nil {
				return DbdEventSettings{}, err
			}
			parsedAction = DbdEventAction{Type: actionType, Role: roleValue}
		} else if typeIsString && dbdRoleActions[actionType] {
			if err := eventSettingsFields(actionData, "type", "role", "amount"); err != nil {
				return DbdEventSettings{}, err
			}
			amount, err := integerValue(actionData["amount"], "amount", 1, 20)
			if err != nil {
				return DbdEventSettings{}, err
			}
			parsedAction = DbdEventAction{Type: actionType, Role: roleValue, Amount: ptrInt(amount)}
		} else if typeIsString && (actionType == "add-perks" || actionType == "remove-perks") {
			if err := eventSettingsFields(actionData, "type", "role", "amount", "perkIds"); err != nil {
				return DbdEventSettings{}, err
			}
			rawPerkIDs := docArrayOf(actionData["perkIds"])
			if rawPerkIDs == nil || len(rawPerkIDs) > 20 {
				return DbdEventSettings{}, fail("invalid", "Choose at most 20 perks")
			}
			perkIDs := make([]string, 0, len(rawPerkIDs))
			seen := map[string]bool{}
			for _, rawID := range rawPerkIDs {
				id, ok := rawID.(string)
				if !ok || !catalogPerk(id) {
					return DbdEventSettings{}, fail("invalid", "Unknown perk")
				}
				if !seen[id] {
					seen[id] = true
					perkIDs = append(perkIDs, id)
				}
			}
			maxAmount := int64(10)
			if len(perkIDs) > 0 {
				maxAmount = MAX_PERK_COPIES
			}
			amount, err := integerValue(actionData["amount"], "amount", 1, maxAmount)
			if err != nil {
				return DbdEventSettings{}, err
			}
			perkCopy := perkIDs
			parsedAction = DbdEventAction{Type: actionType, Role: roleValue, Amount: ptrInt(amount), PerkIDs: &perkCopy}
		} else {
			return DbdEventSettings{}, fail("invalid", "Unsupported DBD event action")
		}
		ruleID, err := textValue(rule["id"], "rule ID", 64)
		if err != nil {
			return DbdEventSettings{}, err
		}
		ruleEnabled, err := booleanValue(rule["enabled"], "rule enabled")
		if err != nil {
			return DbdEventSettings{}, err
		}
		rules = append(rules, DbdEventRule{
			ID:      ruleID,
			Enabled: ruleEnabled,
			Event:   eventType,
			MinBits: minBits,
			MaxBits: maxBits,
			Action:  parsedAction,
		})
	}
	seenIDs := map[string]bool{}
	for _, rule := range rules {
		if seenIDs[rule.ID] {
			return DbdEventSettings{}, fail("invalid", "Rule IDs must be unique")
		}
		seenIDs[rule.ID] = true
	}
	var activeSince *int64
	if enabled && active {
		activeSince = ptrInt64(now)
	}
	return DbdEventSettings{
		Enabled:         enabled,
		Active:          active,
		ActiveSince:     activeSince,
		AllowTestEvents: allowTestEvents,
		Rules:           rules,
	}, nil
}

func perksForRole(role string) []Entry {
	out := make([]Entry, 0)
	for _, entry := range catalogData.Entries {
		if entry.Kind == "perk" && entry.Role == role {
			out = append(out, entry)
		}
	}
	return out
}

func eligibleEntry(state *State, id string) bool {
	if state.Config.IncludeUnavailable {
		return true
	}
	entry, ok := catalogEntry(id)
	return ok && entry.Available
}

func onWheel(state *State, id string) bool {
	return eligibleEntry(state, id) && !containsString(state.Config.ExcludedIDs, id)
}

func drawRandomEntries(items []Entry, amount int, rng randomSource) []Entry {
	pool := append([]Entry{}, items...)
	out := make([]Entry, 0)
	for len(out) < amount && len(pool) > 0 {
		index := rng.Intn(len(pool))
		out = append(out, pool[index])
		pool = append(pool[:index], pool[index+1:]...)
	}
	return out
}

func drawRandomStrings(items []string, amount int, rng randomSource) []string {
	pool := append([]string{}, items...)
	out := make([]string, 0)
	for len(out) < amount && len(pool) > 0 {
		index := rng.Intn(len(pool))
		out = append(out, pool[index])
		pool = append(pool[:index], pool[index+1:]...)
	}
	return out
}

func removeString(values []string, target string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != target {
			out = append(out, value)
		}
	}
	return out
}

func setPerkCopies(state *State, id string, copies int) {
	tuned := Tuning(state, id)
	tuned.Copies = copies
	rest := make(map[string]PerkTuning, len(state.Config.PerkTuning))
	for key, value := range state.Config.PerkTuning {
		if key != id {
			rest[key] = value
		}
	}
	if tuned.Copies == 1 && tuned.Weight == 1 {
		state.Config.PerkTuning = rest
		return
	}
	rest[id] = tuned
	state.Config.PerkTuning = rest
}

func addPerks(state *State, role string, amount int, chosen []string, rng randomSource) {
	rolePerks := perksForRole(role)
	if len(chosen) == 0 {
		candidates := make([]Entry, 0)
		for _, entry := range rolePerks {
			if eligibleEntry(state, entry.ID) && !onWheel(state, entry.ID) {
				candidates = append(candidates, entry)
			}
		}
		for _, entry := range drawRandomEntries(candidates, amount, rng) {
			state.Config.ExcludedIDs = removeString(state.Config.ExcludedIDs, entry.ID)
			setPerkCopies(state, entry.ID, 1)
		}
		return
	}
	rolePerkIDs := make([]string, 0, len(rolePerks))
	for _, entry := range rolePerks {
		rolePerkIDs = append(rolePerkIDs, entry.ID)
	}
	for _, id := range chosen {
		if !containsString(rolePerkIDs, id) {
			continue
		}
		was := 0
		if onWheel(state, id) {
			was = Tuning(state, id).Copies
		}
		state.Config.ExcludedIDs = removeString(state.Config.ExcludedIDs, id)
		copies := was + amount
		if copies > MAX_PERK_COPIES {
			copies = MAX_PERK_COPIES
		}
		setPerkCopies(state, id, copies)
	}
}

func removePerks(state *State, role string, amount int, chosen []string, rng randomSource) {
	rolePerks := perksForRole(role)
	onWheelIDs := make([]string, 0)
	for _, entry := range rolePerks {
		if onWheel(state, entry.ID) {
			onWheelIDs = append(onWheelIDs, entry.ID)
		}
	}
	room := len(onWheelIDs) - MIN_WHEEL_PERKS
	if room < 0 {
		room = 0
	}
	targets := make([]string, 0)
	if len(chosen) > 0 {
		for _, id := range chosen {
			if len(targets) >= room {
				break
			}
			if containsString(onWheelIDs, id) {
				targets = append(targets, id)
			}
		}
	} else {
		count := amount
		if count > room {
			count = room
		}
		targets = drawRandomStrings(onWheelIDs, count, rng)
	}
	for _, id := range targets {
		state.Config.ExcludedIDs = append(state.Config.ExcludedIDs, id)
		setPerkCopies(state, id, 1)
	}
}

// ApplyDbdEventRules mirrors applyDbdEventRules(state, rules, event).
func ApplyDbdEventRules(state *State, rules []DbdEventRule, event domain.Envelope) (bool, error) {
	return applyDbdEventRulesWithRand(state, rules, event, defaultRandom)
}

func applyDbdEventRulesWithRand(state *State, rules []DbdEventRule, event domain.Envelope, rng randomSource) (bool, error) {
	if state == nil || event.Type != "channel.bits.received" {
		return false, nil
	}
	raw := doc.Map(event.Payload, "event")
	if raw == nil {
		return false, nil
	}
	bitsValue, exists := raw["bits"]
	if !exists {
		return false, nil
	}
	bits, ok := safeIntegerValue(bitsValue)
	if !ok || bits < 1 {
		return false, nil
	}
	matched := false
	for _, rule := range rules {
		if !rule.Enabled || rule.Event != event.Type || bits < int64(rule.MinBits) || (rule.MaxBits != nil && bits > int64(*rule.MaxBits)) {
			continue
		}
		normalizeState(state)
		action := rule.Action
		chosen := (action.Type == "add-perks" || action.Type == "remove-perks") && action.PerkIDs != nil && len(*action.PerkIDs) > 0
		roles := make([]string, 0, 2)
		if chosen || action.Role == string(EventRoleBoth) {
			roles = append(roles, string(RoleKiller), string(RoleSurvivor))
		} else if action.Role == string(EventRoleCurrent) {
			pack, err := lookupPack(state.PackID)
			if err != nil {
				return false, err
			}
			roles = append(roles, string(pack.Role))
		} else {
			roles = append(roles, action.Role)
		}
		amount := 0
		if action.Amount != nil {
			amount = *action.Amount
		}
		perkIDs := []string{}
		if action.PerkIDs != nil {
			perkIDs = *action.PerkIDs
		}
		for _, role := range roles {
			switch action.Type {
			case "add-perks":
				addPerks(state, role, amount, perkIDs, rng)
			case "remove-perks":
				removePerks(state, role, amount, perkIDs, rng)
			case "add-win-target":
				targets := state.Config.Targets[role] + amount
				if targets > 20 {
					targets = 20
				}
				state.Config.Targets[role] = targets
			case "remove-wins":
				wins := state.Wins[role] - amount
				if wins < 0 {
					wins = 0
				}
				state.Wins[role] = wins
			case "reset-wins":
				state.Wins[role] = 0
			default: // set-win-target
				state.Config.Targets[role] = amount
				if state.Wins[role] > amount {
					state.Wins[role] = amount
				}
			}
		}
		matched = true
	}
	return matched, nil
}
