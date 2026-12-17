package duels

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func boolPointer(value bool) *bool { return &value }

func TestWinnerMessageEnglishSpanishUpsetAndMultibyte(t *testing.T) {
	base := DuelRun{
		Challenger: "Ána😀",
		Opponent:   "相手",
		Winner:     "left",
		Language:   "en",
	}
	if got := WinnerMessage(&base); got != "@Ána😀 has won the duel against @相手." {
		t.Fatalf("english no turns = %q", got)
	}
	spanish := base
	spanish.Language = "es"
	if got := WinnerMessage(&spanish); got != "@Ána😀 ha ganado el duelo contra @相手." {
		t.Fatalf("spanish no turns = %q", got)
	}
	withTurns := base
	withTurns.Turns = []DuelTurn{
		{Attacker: "left", Damage: 10},
		{Attacker: "right", Damage: 40, ComboHeal: 15},
		{Attacker: "left", Damage: 0, Heal: 5},
	}
	maxHp := int64(100)
	withTurns.MaxHp = &maxHp
	// left HP: 100 -> (left heal? first turn attacker=left heal0) -> right attack 40 => 60 + comboHeal15 = 75 -> left heal5 => 80
	if got := WinnerMessage(&withTurns); got != "@Ána😀 has won the duel against @相手 with 80 HP left." {
		t.Fatalf("english with turns = %q", got)
	}
	// right HP: 100 -> left attack10 => 90 -> right heal0 stays 90 -> left heal0 stays 90
	withTurns.Winner = "right"
	if got := WinnerMessage(&withTurns); got != "@相手 has won the duel against @Ána😀 with 90 HP left." {
		t.Fatalf("english right winner = %q", got)
	}
	withTurns.Language = "es"
	if got := WinnerMessage(&withTurns); got != "@相手 ha ganado el duelo contra @Ána😀 con 90 HP restantes." {
		t.Fatalf("spanish right winner = %q", got)
	}

	upsetEn := DuelRun{
		Challenger: "hero", Opponent: "streamer", Winner: "left", Language: "en", Enraged: "right",
		Turns: []DuelTurn{{Attacker: "left", Damage: 100}},
	}
	if got := WinnerMessage(&upsetEn); got != "UNBELIEVABLE! @hero has defeated the enraged streamer @streamer with 100 HP left!" {
		t.Fatalf("upset en = %q", got)
	}
	upsetEs := DuelRun{
		Challenger: "héroe", Opponent: "streamer", Winner: "left", Language: "es", Enraged: "right",
	}
	if got := WinnerMessage(&upsetEs); got != "¡IMPOSIBLE! @héroe ha derrotado al streamer enfurecido @streamer!" {
		t.Fatalf("upset es no turns = %q", got)
	}
}

func TestRemainingHpClampsAndDefaults(t *testing.T) {
	turns := []DuelTurn{
		{Attacker: "right", Damage: 200},
		{Attacker: "left", Heal: 80},
		{Attacker: "right", Damage: 10, ComboHeal: 80},
	}
	if got := RemainingHp(turns, "left", 100); got != 100 {
		t.Fatalf("left hp = %d", got)
	}
	// right: starts 100; left heal turn attacker=left so right takes damage0 => 100; right heal0 stays 100
	if got := RemainingHp(turns, "right", 100); got != 100 {
		t.Fatalf("right hp = %d", got)
	}
	healTurns := []DuelTurn{{Attacker: "left", Damage: 30}, {Attacker: "left", Heal: 25}}
	if got := RemainingHp(healTurns, "right", 100); got != 70 {
		t.Fatalf("right hp after damage = %d", got)
	}
	// left heals clamp at maxHp and combo heal clamps at maxHp.
	clampTurns := []DuelTurn{{Attacker: "left", Heal: 50}}
	if got := RemainingHp(clampTurns, "left", 100); got != 100 {
		t.Fatalf("clamped heal = %d", got)
	}
}

func TestWinnerLoginsAndNextDeadline(t *testing.T) {
	run := DuelRun{
		Challenger: "challenger", Opponent: "opponent", Winner: "left",
		Phrases:     []DuelPhrase{{At: 100, Text: "a"}, {At: 200, Text: "b"}},
		PhraseIndex: 1, EndsAt: 300,
	}
	if WinnerLogin(&run) != "challenger" || LoserLogin(&run) != "opponent" {
		t.Fatalf("logins wrong")
	}
	if got := NextDeadline(&run); got != 200 {
		t.Fatalf("deadline = %d", got)
	}
	run.PhraseIndex = 2
	if got := NextDeadline(&run); got != 300 {
		t.Fatalf("end deadline = %d", got)
	}
	run.Winner = "right"
	if WinnerLogin(&run) != "opponent" || LoserLogin(&run) != "challenger" {
		t.Fatalf("swapped logins wrong")
	}
	run.PhraseIndex = -1
	if got := NextDeadline(&run); got != 300 {
		t.Fatalf("negative index deadline = %d", got)
	}
}

func TestNormalizeSettingsDefaultsAndPartialRules(t *testing.T) {
	stored := bson.M{
		"enabled":        false,
		"timeoutEnabled": true,
		"timeoutSeconds": float64(120),
		"language":       "es",
		"rules": bson.M{
			"hp":          float64(150),
			"damage":      float64(75),
			"healCharges": float64(2),
		},
	}
	settings := NormalizeSettings(stored)
	if settings.Enabled || !settings.TimeoutEnabled || settings.TimeoutSeconds != 120 || settings.Language != "es" {
		t.Fatalf("settings = %+v", settings)
	}
	if !settings.Leaderboard || !settings.Rivalries || settings.Quality != "low" {
		t.Fatalf("defaults not applied: %+v", settings)
	}
	if settings.Rules.Hp != 150 || settings.Rules.Damage != 75 || settings.Rules.HealCharges != 2 {
		t.Fatalf("rules overrides = %+v", settings.Rules)
	}
	if settings.Rules.CritChance != DefaultRules().CritChance || settings.Rules.Ultimate != DefaultRules().Ultimate {
		t.Fatalf("rules defaults = %+v", settings.Rules)
	}
	if defaults := NormalizeSettings(nil); defaults.Enabled != true || defaults.TimeoutEnabled || defaults.TimeoutSeconds != 60 {
		t.Fatalf("nil defaults = %+v", defaults)
	}
}

func TestParseDuelDocumentRunLegacyShapesAndMultibyte(t *testing.T) {
	raw := bson.M{
		"_id":        "123456",
		"revision":   float64(4),
		"leaseUntil": float64(0),
		"settings":   bson.M{"timeoutEnabled": true},
		"challenge":  nil,
		"run": bson.M{
			"id":                    "run-😀",
			"challenger":            "Ána😀",
			"opponent":              "相手",
			"winner":                "left",
			"mode":                  "overlay",
			"enraged":               nil,
			"startedAt":             float64(1000),
			"endsAt":                float64(5000),
			"timeoutEnabled":        true,
			"timeoutSeconds":        float64(60),
			"language":              "es",
			"phrases":               []any{bson.M{"at": float64(1500), "text": "¡Hola 😀!"}},
			"phraseIndex":           float64(0),
			"announcementAttempted": false,
			"timeoutAttempted":      false,
			"completedAt":           nil,
			"maxHp":                 float64(150),
			"turns": []any{
				bson.M{"attacker": "left", "damage": float64(20), "heal": float64(0), "comboHeal": float64(0)},
				bson.M{"attacker": "right", "damage": float64(0), "heal": float64(30), "comboHeal": float64(0)},
			},
		},
	}
	document := ParseDuelDocument(raw)
	if document == nil || document.ID != "123456" || document.Revision != 4 {
		t.Fatalf("document = %+v", document)
	}
	if !document.Settings.TimeoutEnabled {
		t.Fatalf("settings = %+v", document.Settings)
	}
	run := document.Run
	if run == nil || run.ID != "run-😀" || run.Challenger != "Ána😀" || run.Opponent != "相手" {
		t.Fatalf("run = %+v", run)
	}
	if run.IsCompleted() {
		t.Fatal("completedAt:null must keep the run open")
	}
	if !run.TimeoutEnabled || run.TimeoutSeconds != 60 || run.Language != "es" {
		t.Fatalf("run options = %+v", run)
	}
	if len(run.Phrases) != 1 || run.Phrases[0].Text != "¡Hola 😀!" || run.Phrases[0].At != 1500 {
		t.Fatalf("phrases = %+v", run.Phrases)
	}
	if run.MaxHp == nil || *run.MaxHp != 150 || len(run.Turns) != 2 || run.Turns[1].Heal != 30 {
		t.Fatalf("turns = %+v", run)
	}
	// Legacy run missing tracked counts as overlay; explicit false overrides.
	if !run.TrackedResult() {
		t.Fatal("missing tracked on overlay run must count")
	}
	if msg := WinnerMessage(run); msg != "@Ána😀 ha ganado el duelo contra @相手 con 150 HP restantes." {
		t.Fatalf("message = %q", msg)
	}

	runRaw := raw["run"].(bson.M)
	runRaw["tracked"] = false
	runRaw["mode"] = "overlay"
	runRaw["completedAt"] = float64(5000)
	document = ParseDuelDocument(raw)
	if document.Run.TrackedResult() {
		t.Fatal("tracked false must not count")
	}
	if !document.Run.IsCompleted() {
		t.Fatal("numeric completedAt must be completed")
	}
	delete(runRaw, "completedAt")
	document = ParseDuelDocument(raw)
	if !document.Run.IsCompleted() {
		t.Fatal("missing completedAt matches !== null and is completed")
	}
	delete(runRaw, "tracked")
	runRaw["mode"] = "chat"
	document = ParseDuelDocument(raw)
	if document.Run.TrackedResult() {
		t.Fatal("chat run missing tracked must not count")
	}
}

func TestParseRestoreAndValidateChannelID(t *testing.T) {
	restore := ParseRestore(bson.M{
		"_id": "run-1", "channel": "123", "userId": "999", "dueAt": float64(5000), "leaseUntil": float64(0),
	})
	if restore.ID != "run-1" || restore.Channel != "123" || restore.UserID != "999" || restore.DueAt != 5000 {
		t.Fatalf("restore = %+v", restore)
	}
	if err := ValidateChannelID("1234567890"); err != nil {
		t.Fatalf("valid id error: %v", err)
	}
	for _, invalid := range []string{"", "abc", "1234567890123456789012345678901", "12a", " 123"} {
		if err := ValidateChannelID(invalid); err == nil || err.Error() != "Invalid channel ID" {
			t.Fatalf("id %q error = %v", invalid, err)
		}
	}
}

func TestSettingsBSONUsesJavaScriptNumbers(t *testing.T) {
	encoded, err := bson.Marshal(DefaultDuelDocumentBSON("123"))
	if err != nil {
		t.Fatal(err)
	}
	var raw bson.M
	if err := bson.Unmarshal(encoded, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["revision"] != float64(0) || raw["leaseUntil"] != float64(0) {
		t.Fatalf("numeric defaults = %#v", raw)
	}
	settings := doc.Map(raw, "settings")
	if settings == nil || settings["timeoutSeconds"] != float64(60) || settings["quality"] != "low" {
		t.Fatalf("settings = %#v", settings)
	}
	if rules := doc.Map(settings, "rules"); rules == nil || rules["hp"] != float64(100) {
		t.Fatalf("rules = %#v", doc.Get(settings, "rules"))
	}
}
