package duels

import (
	"errors"
	"regexp"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

var channelIDPattern = regexp.MustCompile(`^[0-9]{1,30}$`)

// ValidateChannelID mirrors channelId(id) from duel/service.ts.
func ValidateChannelID(id string) error {
	if !channelIDPattern.MatchString(id) {
		return errors.New("Invalid channel ID")
	}
	return nil
}

// NormalizeSettings mirrors normalizeSettings(stored): defaults for missing
// fields and a partial rules merge.
func NormalizeSettings(raw bson.M) DuelSettings {
	settings := DefaultSettings()
	if raw == nil {
		return settings
	}
	if value, ok := raw["enabled"]; ok {
		settings.Enabled = truthy(value)
	}
	if value, ok := raw["timeoutEnabled"]; ok {
		settings.TimeoutEnabled = truthy(value)
	}
	if value, ok := raw["timeoutSeconds"]; ok && value != nil && isNumeric(value) {
		settings.TimeoutSeconds = doc.Int(value)
	}
	if value, ok := raw["language"]; ok {
		if text, ok := value.(string); ok {
			settings.Language = text
		}
	}
	if value, ok := raw["leaderboard"]; ok {
		settings.Leaderboard = truthy(value)
	}
	if value, ok := raw["rivalries"]; ok {
		settings.Rivalries = truthy(value)
	}
	if value, ok := raw["quality"]; ok {
		if text, ok := value.(string); ok {
			settings.Quality = text
		}
	}
	if rawRules := doc.Map(raw, "rules"); rawRules != nil {
		settings.Rules = normalizeRules(rawRules)
	}
	return settings
}

func isNumeric(value any) bool {
	switch value.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	default:
		return false
	}
}

func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case float32:
		return typed != 0
	case int:
		return typed != 0
	case int8:
		return typed != 0
	case int16:
		return typed != 0
	case int32:
		return typed != 0
	case int64:
		return typed != 0
	case uint:
		return typed != 0
	case uint8:
		return typed != 0
	case uint16:
		return typed != 0
	case uint32:
		return typed != 0
	case uint64:
		return typed != 0
	default:
		return true
	}
}

func normalizeRules(raw bson.M) DuelRules {
	rules := DefaultRules()
	type ruleField struct {
		key    string
		target *int64
	}
	fields := []ruleField{
		{"hp", &rules.Hp},
		{"damage", &rules.Damage},
		{"extraTurnChance", &rules.ExtraTurnChance},
		{"heavyChance", &rules.HeavyChance},
		{"specialChance", &rules.SpecialChance},
		{"critChance", &rules.CritChance},
		{"defenseChance", &rules.DefenseChance},
		{"healChance", &rules.HealChance},
		{"healCharges", &rules.HealCharges},
		{"healMin", &rules.HealMin},
		{"healMax", &rules.HealMax},
		{"comboHealChance", &rules.ComboHealChance},
		{"streamerBoost", &rules.StreamerBoost},
		{"streamerUltimate", &rules.StreamerUltimate},
		{"ultimate", &rules.Ultimate},
	}
	for _, field := range fields {
		value, ok := raw[field.key]
		if !ok || value == nil {
			continue
		}
		if !isNumeric(value) {
			continue
		}
		*field.target = doc.Int(value)
	}
	return rules
}

// SettingsBSON builds the document written when loadDuel creates a missing
// duel_widgets row. Numbers are float64 like JavaScript Number values.
func SettingsBSON(settings DuelSettings) bson.D {
	return bson.D{
		{Key: "enabled", Value: settings.Enabled},
		{Key: "timeoutEnabled", Value: settings.TimeoutEnabled},
		{Key: "timeoutSeconds", Value: float64(settings.TimeoutSeconds)},
		{Key: "language", Value: settings.Language},
		{Key: "leaderboard", Value: settings.Leaderboard},
		{Key: "rivalries", Value: settings.Rivalries},
		{Key: "rules", Value: bson.D{
			{Key: "hp", Value: float64(settings.Rules.Hp)},
			{Key: "damage", Value: float64(settings.Rules.Damage)},
			{Key: "extraTurnChance", Value: float64(settings.Rules.ExtraTurnChance)},
			{Key: "heavyChance", Value: float64(settings.Rules.HeavyChance)},
			{Key: "specialChance", Value: float64(settings.Rules.SpecialChance)},
			{Key: "critChance", Value: float64(settings.Rules.CritChance)},
			{Key: "defenseChance", Value: float64(settings.Rules.DefenseChance)},
			{Key: "healChance", Value: float64(settings.Rules.HealChance)},
			{Key: "healCharges", Value: float64(settings.Rules.HealCharges)},
			{Key: "healMin", Value: float64(settings.Rules.HealMin)},
			{Key: "healMax", Value: float64(settings.Rules.HealMax)},
			{Key: "comboHealChance", Value: float64(settings.Rules.ComboHealChance)},
			{Key: "streamerBoost", Value: float64(settings.Rules.StreamerBoost)},
			{Key: "streamerUltimate", Value: float64(settings.Rules.StreamerUltimate)},
			{Key: "ultimate", Value: float64(settings.Rules.Ultimate)},
		}},
		{Key: "quality", Value: settings.Quality},
	}
}

// DefaultDuelDocumentBSON matches the fields and defaults Mongoose applies
// when DuelChannel.create({_id, settings: defaultSettings()}) inserts a row.
func DefaultDuelDocumentBSON(channelID string) bson.D {
	return bson.D{
		{Key: "_id", Value: channelID},
		{Key: "revision", Value: float64(0)},
		{Key: "settings", Value: SettingsBSON(DefaultSettings())},
		{Key: "challenge", Value: nil},
		{Key: "run", Value: nil},
		{Key: "tokenHash", Value: nil},
		{Key: "dueAt", Value: nil},
		{Key: "leaseUntil", Value: float64(0)},
		{Key: "statsRevision", Value: float64(0)},
		{Key: "languageConfigured", Value: false},
		{Key: "receipts", Value: bson.A{}},
	}
}

func isNullValue(value any) bool {
	if value == nil {
		return true
	}
	_, ok := value.(bson.Null)
	return ok
}

// ParseDuelDocument decodes a lean duel_widgets document into DuelDocument.
func ParseDuelDocument(raw bson.M) *DuelDocument {
	if raw == nil {
		return nil
	}
	document := &DuelDocument{
		ID:                 doc.String(raw, "_id"),
		Revision:           doc.Int(raw, "revision"),
		Settings:           NormalizeSettings(doc.Map(raw, "settings")),
		LeaseUntil:         doc.Int(raw, "leaseUntil"),
		StatsRevision:      doc.Int(raw, "statsRevision"),
		LanguageConfigured: doc.Bool(raw, "languageConfigured"),
	}
	if dueAt, ok := raw["dueAt"]; ok && !isNullValue(dueAt) && isNumeric(dueAt) {
		value := doc.Int(dueAt)
		document.DueAt = &value
	}
	if rawChallenge := doc.Map(raw, "challenge"); rawChallenge != nil {
		document.Challenge = parseChallenge(rawChallenge)
	}
	if rawRun := doc.Map(raw, "run"); rawRun != nil {
		document.Run = parseRun(rawRun)
	}
	return document
}

func parseChallenge(raw bson.M) *DuelChallenge {
	if raw == nil {
		return nil
	}
	return &DuelChallenge{
		ID:         doc.String(raw, "id"),
		Challenger: doc.String(raw, "challenger"),
		Opponent:   doc.String(raw, "opponent"),
		ExpiresAt:  doc.Int(raw, "expiresAt"),
		Enraged:    doc.String(raw, "enraged"),
		Bot:        doc.String(raw, "bot"),
		Victor:     doc.String(raw, "victor"),
	}
}

func parseRun(raw bson.M) *DuelRun {
	if raw == nil {
		return nil
	}
	run := &DuelRun{
		ID:                    doc.String(raw, "id"),
		Challenger:            doc.String(raw, "challenger"),
		Opponent:              doc.String(raw, "opponent"),
		Winner:                doc.String(raw, "winner"),
		Mode:                  doc.String(raw, "mode"),
		Enraged:               doc.String(raw, "enraged"),
		Bot:                   doc.String(raw, "bot"),
		Victor:                doc.String(raw, "victor"),
		StartedAt:             doc.Int(raw, "startedAt"),
		EndsAt:                doc.Int(raw, "endsAt"),
		TimeoutEnabled:        doc.Bool(raw, "timeoutEnabled"),
		TimeoutSeconds:        doc.Int(raw, "timeoutSeconds"),
		Language:              doc.String(raw, "language"),
		PhraseIndex:           doc.Int(raw, "phraseIndex"),
		AnnouncementAttempted: doc.Bool(raw, "announcementAttempted"),
		TimeoutAttempted:      doc.Bool(raw, "timeoutAttempted"),
		AnnouncementError:     doc.String(raw, "announcementError"),
		TimeoutError:          doc.String(raw, "timeoutError"),
		Record:                doc.Get(raw, "record"),
	}
	if value, ok := raw["completedAt"]; ok {
		run.CompletedAtPresent = true
		if isNullValue(value) {
			run.CompletedAtNull = true
		} else if isNumeric(value) {
			run.CompletedAt = doc.Int(value)
		}
	}
	if value, ok := raw["tracked"]; ok && !isNullValue(value) {
		if flag, ok := value.(bool); ok {
			copied := flag
			run.Tracked = &copied
		}
	}
	if value, ok := raw["maxHp"]; ok && !isNullValue(value) && isNumeric(value) {
		parsed := doc.Int(value)
		run.MaxHp = &parsed
	}
	if value, ok := raw["healCharges"]; ok && !isNullValue(value) && isNumeric(value) {
		parsed := doc.Int(value)
		run.HealCharges = &parsed
	}
	if phrases := doc.Array(raw, "phrases"); phrases != nil {
		run.Phrases = make([]DuelPhrase, 0, len(phrases))
		for _, item := range phrases {
			phrase := doc.Map(item)
			if phrase == nil {
				continue
			}
			run.Phrases = append(run.Phrases, DuelPhrase{
				At:   doc.Int(phrase, "at"),
				Text: doc.String(phrase, "text"),
			})
		}
	}
	if turns := doc.Array(raw, "turns"); turns != nil {
		run.Turns = make([]DuelTurn, 0, len(turns))
		for _, item := range turns {
			turn := doc.Map(item)
			if turn == nil {
				continue
			}
			run.Turns = append(run.Turns, DuelTurn{
				At:        doc.Int(turn, "at"),
				HitAt:     doc.Int(turn, "hitAt"),
				Attacker:  doc.String(turn, "attacker"),
				Move:      doc.String(turn, "move"),
				Damage:    doc.Int(turn, "damage"),
				Raw:       doc.Int(turn, "raw"),
				Crit:      doc.Bool(turn, "crit"),
				Defended:  doc.Bool(turn, "defended"),
				Heal:      doc.Int(turn, "heal"),
				ComboHeal: doc.Int(turn, "comboHeal"),
				Bonus:     doc.Bool(turn, "bonus"),
			})
		}
	}
	return run
}

// ParseRestore decodes a duel_moderator_restores document.
func ParseRestore(raw bson.M) Restore {
	if raw == nil {
		return Restore{}
	}
	return Restore{
		ID:         doc.String(raw, "_id"),
		Channel:    doc.String(raw, "channel"),
		UserID:     doc.String(raw, "userId"),
		DueAt:      doc.Int(raw, "dueAt"),
		LeaseUntil: doc.Int(raw, "leaseUntil"),
	}
}

func lowerLogin(login string) string {
	return strings.ToLower(login)
}
