package widgets

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

func clonePlainMap(t *testing.T, value map[string]any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func configWith(t *testing.T, base Config, overrides map[string]any) Config {
	t.Helper()
	merged := configToMap(base)
	for key, value := range overrides {
		merged[key] = value
	}
	parsed, err := ParseConfig(merged)
	if err != nil {
		t.Fatalf("ParseConfig override failed: %v", err)
	}
	return parsed
}

func opPtr(operation Operation) *Operation { return &operation }

func firstPoolID(role Role, kind string) string {
	state := Initial()
	return poolForRole(&state, role, kind)[0].ID
}

func defaultKillerPerks() []string {
	state := Initial()
	entries := poolForRole(&state, RoleKiller, "perk")
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

func defaultSurvivorPerks() []string {
	state := Initial()
	entries := poolForRole(&state, RoleSurvivor, "perk")
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.ID)
	}
	return ids
}

func TestCharacterResultHoldAndLegacyPhase(t *testing.T) {
	rolePacks := map[Role]string{RoleKiller: "dbd-killer-challenge", RoleSurvivor: "dbd-survivor-challenge"}
	designs := []CharacterDesign{DesignCards, DesignReel, DesignWheel, DesignElimination}
	for role, packID := range rolePacks {
		_ = role
		for _, design := range designs {
			state := Initial()
			state.PackID = packID
			state.Config.CharacterDesign = design
			rng := &testRandom{}
			if err := startWithRand(&state, 1000, nil, rng); err != nil {
				t.Fatalf("start: %v", err)
			}
			draw := state.Run.Draw
			if draw == nil || draw.Kind != "character" || draw.Design != design {
				t.Fatalf("draw = %+v design=%q", draw, design)
			}
			if ok, _ := Settle(&state, draw.EndsAt-1); ok {
				t.Fatal("settled before deadline")
			}
			if ok, err := Settle(&state, draw.EndsAt); !ok || err != nil {
				t.Fatalf("settle at deadline = %v %v", ok, err)
			}
			if state.Phase != PhaseCharacterResult {
				t.Fatalf("phase = %s", state.Phase)
			}
			if state.Run.CharacterID == nil || *state.Run.CharacterID != draw.ItemID {
				t.Fatalf("characterId = %v want %s", state.Run.CharacterID, draw.ItemID)
			}
			if state.NextAt == nil || *state.NextAt != draw.EndsAt+3000 {
				t.Fatalf("nextAt = %v want %d", state.NextAt, draw.EndsAt+3000)
			}
			public := PublicState(&state)
			if public["phase"] != string(PhaseCharacterSpin) || public["resultPhase"] != string(PhaseCharacterResult) {
				t.Fatalf("public phase = %v resultPhase = %v", public["phase"], public["resultPhase"])
			}
			if code := testErrorCode(Idle(&state)); code != "busy" {
				t.Fatalf("idle code = %q", code)
			}
			if ok, _ := Settle(&state, draw.EndsAt+2999); ok {
				t.Fatal("settled during result hold")
			}
			if ok, err := Settle(&state, draw.EndsAt+3000); !ok || err != nil {
				t.Fatalf("settle after hold = %v %v", ok, err)
			}
			if state.Phase != PhasePollStarting {
				t.Fatalf("phase after hold = %s", state.Phase)
			}
		}
	}
}

func TestPerkResultHoldsAndLoadouts(t *testing.T) {
	state := Initial()
	state.Config = configWith(t, state.Config, map[string]any{"spinSeconds": 1})
	rng := &testRandom{}
	if err := startWithRand(&state, 1000, nil, rng); err != nil {
		t.Fatalf("start: %v", err)
	}
	state.Run.Cards = []int{0, 1, 2, 3, 4}
	Reveal(&state, []int{0, 0, 0, 0, 1}, 6000)
	if state.Phase != PhaseReveal || state.Run.WinningCard == nil || *state.Run.WinningCard != 4 || state.Run.PerkCount == nil || *state.Run.PerkCount != 4 {
		t.Fatalf("reveal = phase %s winner %v count %v", state.Phase, state.Run.WinningCard, state.Run.PerkCount)
	}
	if ok, _ := Settle(&state, 9499); ok {
		t.Fatal("settled before reveal hold")
	}
	if ok, err := Settle(&state, 9500); !ok || err != nil {
		t.Fatalf("settle reveal = %v %v", ok, err)
	}
	if state.Phase != PhasePerkSpin || state.Run.Draw == nil {
		t.Fatalf("phase after reveal = %s", state.Phase)
	}
	for n := 1; n <= 4; n++ {
		draw := state.Run.Draw
		if draw == nil || draw.Kind != "perk" || draw.Design != DesignWheel {
			t.Fatalf("perk draw = %+v", draw)
		}
		if ok, _ := Settle(&state, draw.EndsAt-1); ok {
			t.Fatal("perk settled early")
		}
		if ok, err := Settle(&state, draw.EndsAt); !ok || err != nil {
			t.Fatalf("settle perk = %v %v", ok, err)
		}
		if state.Phase != PhasePerkResult || len(state.Run.PerkIDs) != n {
			t.Fatalf("phase=%s perks=%d want %d", state.Phase, len(state.Run.PerkIDs), n)
		}
		public := PublicState(&state)
		if public["phase"] != string(PhasePerkSpin) || public["resultPhase"] != string(PhasePerkResult) {
			t.Fatalf("public result phase = %v %v", public["phase"], public["resultPhase"])
		}
		if state.NextAt == nil || *state.NextAt != draw.EndsAt+3000 {
			t.Fatalf("perk result nextAt = %v", state.NextAt)
		}
		if ok, _ := Settle(&state, draw.EndsAt+2999); ok {
			t.Fatal("perk result settled early")
		}
		if ok, err := Settle(&state, draw.EndsAt+3000); !ok || err != nil {
			t.Fatalf("settle perk hold = %v %v", ok, err)
		}
		if n < 4 {
			if state.Phase != PhasePerkSpin || state.Run.Draw == nil || state.Run.Draw.ID == draw.ID {
				t.Fatalf("expected next perk spin, got %s draw %+v", state.Phase, state.Run.Draw)
			}
		}
	}
	if state.Phase != PhaseComplete {
		t.Fatalf("phase = %s", state.Phase)
	}
	if len(state.Run.PerkIDs) != 4 || len(uniqueStrings(state.Run.PerkIDs)) != 4 {
		t.Fatalf("perks = %v", state.Run.PerkIDs)
	}
	loadout := state.Loadouts[string(RoleKiller)]
	if len(loadout.PerkIDs) != 4 {
		t.Fatalf("loadout perks = %v", loadout.PerkIDs)
	}
}

func uniqueStrings(values []string) map[string]bool {
	out := map[string]bool{}
	for _, value := range values {
		out[value] = true
	}
	return out
}

func TestPartialPollTiesAndZeroVotes(t *testing.T) {
	for _, testCase := range []struct {
		tieIndex int
		card     int
	}{{0, 1}, {1, 3}} {
		state := Initial()
		if err := Start(&state, 1000, nil); err != nil {
			t.Fatal(err)
		}
		state.Run.Cards = []int{0, 1, 2, 3, 4}
		Reveal(&state, []int{3, 12, 4, 12, 0}, 2000)
		_ = testCase
		if state.Run.WinningCard == nil {
			t.Fatal("no winner")
		}
		if state.Run.WinningCard != nil && *state.Run.WinningCard != 1 && *state.Run.WinningCard != 3 {
			t.Fatalf("tied winner = %d", *state.Run.WinningCard)
		}
		expectedPerkCount := state.Run.Cards[*state.Run.WinningCard]
		if state.Run.PerkCount == nil || *state.Run.PerkCount != expectedPerkCount {
			t.Fatalf("perkCount = %v want %d", state.Run.PerkCount, expectedPerkCount)
		}
	}
	for n := 0; n < 5; n++ {
		state := Initial()
		if err := Start(&state, 1000, nil); err != nil {
			t.Fatal(err)
		}
		state.Run.Cards = []int{0, 1, 2, 3, 4}
		rng := &testRandom{ints: []int{n}}
		state.Config.SpinSeconds = 1
		// Reveal uses the lib default when called publicly, so exercise the
		// direct helper with the deterministic source.
		revealWithRand(&state, []int{0, 0, 0, 0, 0}, 2000, rng)
		if state.Run.WinningCard == nil || *state.Run.WinningCard != n {
			t.Fatalf("zero-vote winner = %v want %d", state.Run.WinningCard, n)
		}
		if ok, _ := Settle(&state, 5500); !ok {
			t.Fatal("reveal did not settle")
		}
		if n == 0 {
			if state.Phase != PhaseComplete {
				t.Fatalf("n=0 phase = %s", state.Phase)
			}
		} else if state.Phase != PhasePerkSpin {
			t.Fatalf("n=%d phase = %s", n, state.Phase)
		}
	}
}

func TestSequencesSkipPollsPerksOrBoth(t *testing.T) {
	for _, character := range []bool{true, false} {
		for _, poll := range []bool{true, false} {
			for _, perks := range []bool{true, false} {
				for _, perkCount := range []int{0, 2, 4} {
					state := Initial()
					state.Config = configWith(t, state.Config, map[string]any{"spinSeconds": 1})
					fixed := poolForRole(&state, RoleKiller, "character")[0].ID
					state.Config.Sequences[string(RoleKiller)] = Sequence{
						Character: character, FixedCharacterID: ptrString(fixed), Poll: poll, Perks: perks, PerkCount: perkCount,
					}
					if err := Start(&state, 1000, opPtr(OperationChallenge)); err != nil {
						t.Fatalf("start char=%v poll=%v perks=%v count=%d: %v", character, poll, perks, perkCount, err)
					}
					if character {
						if ok, err := Settle(&state, *state.NextAt); !ok || err != nil {
							t.Fatal(err)
						}
						if state.Phase != PhaseCharacterResult {
							t.Fatalf("phase = %s", state.Phase)
						}
						if ok, err := Settle(&state, *state.NextAt); !ok || err != nil {
							t.Fatal(err)
						}
					}
					expectedPhase := PhaseComplete
					if poll {
						expectedPhase = PhasePollStarting
					} else if perks && perkCount > 0 {
						expectedPhase = PhasePerkSpin
					}
					if state.Phase != expectedPhase {
						t.Fatalf("char=%v poll=%v perks=%v count=%d phase=%s want=%s", character, poll, perks, perkCount, state.Phase, expectedPhase)
					}
					if poll {
						state.Run.Cards = []int{0, 1, 2, 3, 4}
						Reveal(&state, []int{0, 0, 0, 0, 1}, 10000)
						if ok, err := Settle(&state, 13500); !ok || err != nil {
							t.Fatal(err)
						}
					}
					count := 0
					if perks {
						if poll {
							count = 4
						} else {
							count = perkCount
						}
					}
					for index := 0; index < count; index++ {
						if state.Phase != PhasePerkSpin {
							t.Fatalf("index %d phase=%s want perk-spin", index, state.Phase)
						}
						if ok, err := Settle(&state, *state.NextAt); !ok || err != nil {
							t.Fatal(err)
						}
						if state.Phase != PhasePerkResult {
							t.Fatalf("index %d phase=%s want perk-result", index, state.Phase)
						}
						if ok, err := Settle(&state, *state.NextAt); !ok || err != nil {
							t.Fatal(err)
						}
					}
					if state.Phase != PhaseComplete || len(state.Run.PerkIDs) != count {
						t.Fatalf("final phase=%s perks=%d want %d", state.Phase, len(state.Run.PerkIDs), count)
					}
				}
			}
		}
	}
}

func TestStandalonePollsRevealAndPerkLoadout(t *testing.T) {
	state := Initial()
	state.Config = configWith(t, state.Config, map[string]any{"spinSeconds": 1})
	if err := Start(&state, 1000, opPtr(OperationCharacters)); err != nil {
		t.Fatal(err)
	}
	if ok, err := Settle(&state, *state.NextAt); !ok || err != nil {
		t.Fatal(err)
	}
	if state.Phase != PhaseComplete || state.Run.CharacterID == nil {
		t.Fatalf("characters phase=%s", state.Phase)
	}
	character := *state.Run.CharacterID
	if err := Start(&state, 6000, opPtr(OperationPerks)); err != nil {
		t.Fatal(err)
	}
	if ok, err := Settle(&state, *state.NextAt); !ok || err != nil {
		t.Fatal(err)
	}
	if state.Phase != PhaseComplete || len(state.Run.PerkIDs) != 1 {
		t.Fatalf("perks phase=%s run=%+v", state.Phase, state.Run.PerkIDs)
	}
	firstPerk := state.Run.PerkIDs[0]
	if state.Run.CharacterID == nil || *state.Run.CharacterID != character {
		t.Fatalf("character changed = %v", state.Run.CharacterID)
	}
	if err := Start(&state, 11000, opPtr(OperationPoll)); err != nil {
		t.Fatal(err)
	}
	if state.Phase != PhasePollStarting || state.Run.Draw != nil {
		t.Fatalf("poll start phase=%s draw=%+v", state.Phase, state.Run.Draw)
	}
	state.Run.Cards = []int{0, 1, 2, 3, 4}
	Reveal(&state, []int{0, 0, 0, 0, 100}, 12000)
	if state.Run.PerkCount == nil || *state.Run.PerkCount != 4 {
		t.Fatalf("poll perkCount = %v", state.Run.PerkCount)
	}
	if ok, err := Settle(&state, 15500); !ok || err != nil {
		t.Fatal(err)
	}
	if state.Phase != PhaseComplete || len(state.Run.PerkIDs) != 1 || state.Run.PerkIDs[0] != firstPerk {
		t.Fatalf("standalone poll phase=%s perks=%v", state.Phase, state.Run.PerkIDs)
	}
	if state.Loadouts[string(RoleKiller)].CharacterID == nil || *state.Loadouts[string(RoleKiller)].CharacterID != character {
		t.Fatalf("loadout character = %v", state.Loadouts[string(RoleKiller)].CharacterID)
	}
	if err := Start(&state, 16000, opPtr(OperationPerks)); err != nil {
		t.Fatal(err)
	}
	if ok, err := Settle(&state, *state.NextAt); !ok || err != nil {
		t.Fatal(err)
	}
	if len(state.Run.PerkIDs) != 2 || len(uniqueStrings(state.Run.PerkIDs)) != 2 {
		t.Fatalf("second perks run = %v", state.Run.PerkIDs)
	}
}

func TestJokerPollsAndLegacyConfig(t *testing.T) {
	base := Initial()
	assertPollPoints := func(state *State, want int) {
		t.Helper()
		if got := PollPointsPerVote(state); got != want {
			t.Fatalf("poll points = %d want %d", got, want)
		}
	}
	assertPollPoints(&base, 0)
	config := configWith(t, base.Config, map[string]any{"jokerChance": 10, "jokerPointsPerVote": 50})
	for _, testCase := range []struct {
		roll   int
		joker  bool
		points int
	}{{9, true, 50}, {10, false, 0}} {
		state := Initial()
		state.Config = config
		rng := &testRandom{ints: []int{0, 0, 0, 0, testCase.roll}}
		if err := startWithRand(&state, 1000, opPtr(OperationPoll), rng); err != nil {
			t.Fatal(err)
		}
		if state.Run.Joker == nil || *state.Run.Joker != testCase.joker {
			t.Fatalf("roll %d joker = %v", testCase.roll, state.Run.Joker)
		}
		assertPollPoints(&state, testCase.points)
		state.Config.ChannelPointsVoting = true
		state.Config.ChannelPointsPerVote = 200
		want := 0
		if testCase.joker {
			want = 50
		} else {
			want = 200
		}
		assertPollPoints(&state, want)
	}
	perksState := Initial()
	perksState.Config = configWith(t, perksState.Config, map[string]any{"jokerChance": 100})
	if err := Start(&perksState, 1000, opPtr(OperationPerks)); err != nil {
		t.Fatal(err)
	}
	if perksState.Run.Joker != nil {
		t.Fatal("perks run rolled joker")
	}
	skipped := Initial()
	skipped.Config = configWith(t, skipped.Config, map[string]any{"jokerChance": 100})
	skipped.Config.Sequences[string(RoleKiller)] = Sequence{Character: true, Poll: false, Perks: true, PerkCount: 4}
	if err := Start(&skipped, 1000, opPtr(OperationChallenge)); err != nil {
		t.Fatal(err)
	}
	if skipped.Run.Joker != nil {
		t.Fatal("poll-skipped challenge rolled joker")
	}
	legacyRaw := clonePlainMap(t, configToMap(Initial().Config))
	delete(legacyRaw, "jokerChance")
	delete(legacyRaw, "jokerPointsPerVote")
	legacy := stateFromMap(map[string]any{"packId": "dbd-killer-challenge", "config": legacyRaw})
	Normalize(&legacy)
	if legacy.Config.JokerChance != 0 || legacy.Config.JokerPointsPerVote != 100 {
		t.Fatalf("legacy joker defaults = %d/%d", legacy.Config.JokerChance, legacy.Config.JokerPointsPerVote)
	}
	valid := configWith(t, Initial().Config, map[string]any{"jokerChance": 100, "jokerPointsPerVote": 1})
	if valid.JokerPointsPerVote != 1 {
		t.Fatalf("jokerPointsPerVote = %d", valid.JokerPointsPerVote)
	}
}

func TestInvalidConfigSequencesLayoutAndTargets(t *testing.T) {
	baseMap := func() map[string]any { return clonePlainMap(t, configToMap(Initial().Config)) }
	invalid := []func() map[string]any{
		func() map[string]any { m := baseMap(); m["characterDesign"] = "invalid"; return m },
		func() map[string]any { m := baseMap(); m["characterDesign"] = nil; return m },
		func() map[string]any { m := baseMap(); m["characterDesign"] = 42; return m },
		func() map[string]any { m := baseMap(); m["channelPointsVoting"] = "true"; return m },
		func() map[string]any { m := baseMap(); m["excludedIds"] = []any{"fake-id"}; return m },
		func() map[string]any { m := baseMap(); m["unexpected"] = true; return m },
		func() map[string]any {
			m := baseMap()
			layout := m["layout"].(map[string]any)
			layout["cameraWidth"] = 801
			return m
		},
		func() map[string]any {
			m := baseMap()
			layout := m["layout"].(map[string]any)
			layout["cameraHeight"] = 179
			return m
		},
		func() map[string]any {
			m := baseMap()
			layout := m["layout"].(map[string]any)
			layout["unexpected"] = true
			return m
		},
		func() map[string]any {
			m := baseMap()
			layout := m["layout"].(map[string]any)
			layout["toString"] = "unknown"
			return m
		},
		func() map[string]any {
			m := baseMap()
			targets := m["targets"].(map[string]any)
			targets["killer"] = 0
			return m
		},
		func() map[string]any {
			m := baseMap()
			targets := m["targets"].(map[string]any)
			targets["extra"] = 2
			return m
		},
		func() map[string]any {
			m := baseMap()
			seq := m["sequences"].(map[string]any)
			killer := seq["killer"].(map[string]any)
			killer["character"] = false
			return m
		},
		func() map[string]any {
			m := baseMap()
			valid := firstPoolID(RoleKiller, "character")
			seq := m["sequences"].(map[string]any)
			survivor := seq["survivor"].(map[string]any)
			survivor["character"] = false
			survivor["fixedCharacterId"] = valid
			return m
		},
		func() map[string]any {
			m := baseMap()
			seq := m["sequences"].(map[string]any)
			killer := seq["killer"].(map[string]any)
			killer["poll"] = "yes"
			return m
		},
		func() map[string]any { m := baseMap(); m["jokerChance"] = 101; return m },
		func() map[string]any { m := baseMap(); m["jokerChance"] = -1; return m },
		func() map[string]any { m := baseMap(); m["jokerChance"] = 5.5; return m },
		func() map[string]any { m := baseMap(); m["jokerChance"] = nil; return m },
		func() map[string]any { m := baseMap(); m["jokerPointsPerVote"] = 0; return m },
		func() map[string]any { m := baseMap(); m["channelPointsPerVote"] = 0; return m },
		func() map[string]any { m := baseMap(); m["channelPointsPerVote"] = 1.5; return m },
		func() map[string]any { m := baseMap(); m["includeUnavailable"] = "yes"; return m },
		func() map[string]any { m := baseMap(); m["spinSeconds"] = 1.5; return m },
		func() map[string]any {
			m := baseMap()
			m["perkTuning"] = map[string]any{defaultKillerPerks()[0]: map[string]any{"copies": 6, "weight": 1}}
			return m
		},
		func() map[string]any {
			m := baseMap()
			m["perkTuning"] = map[string]any{defaultKillerPerks()[0]: map[string]any{"copies": 1, "weight": 11}}
			return m
		},
		func() map[string]any {
			m := baseMap()
			m["perkTuning"] = map[string]any{firstPoolID(RoleKiller, "character"): map[string]any{"copies": 2, "weight": 1}}
			return m
		},
		func() map[string]any {
			m := baseMap()
			m["perkTuning"] = map[string]any{defaultKillerPerks()[0]: map[string]any{"copies": 1, "weight": 1, "odds": 2}}
			return m
		},
	}
	for index, build := range invalid {
		if _, err := ParseConfig(build()); testErrorCode(err) != "invalid" {
			t.Fatalf("invalid config case %d error = %v", index, err)
		}
	}
	fixed := firstPoolID(RoleKiller, "character")
	state := Initial()
	state.Config.Sequences[string(RoleKiller)] = Sequence{Character: false, FixedCharacterID: ptrString(fixed), Poll: true, Perks: true, PerkCount: 4}
	state.Config.ExcludedIDs = []string{fixed}
	if err := Start(&state, 1000, opPtr(OperationChallenge)); testErrorCode(err) != "empty_pool" {
		t.Fatalf("excluded fixed character error = %v", err)
	}
}

func TestSequenceFixedCharacterRole(t *testing.T) {
	survivorCharacter := firstPoolID(RoleSurvivor, "character")
	state := Initial()
	state.Config = configWith(t, state.Config, map[string]any{
		"sequences": map[string]any{
			"killer":   map[string]any{"character": true, "fixedCharacterId": nil, "poll": true, "perks": true, "perkCount": 4},
			"survivor": map[string]any{"character": false, "fixedCharacterId": survivorCharacter, "poll": true, "perks": true, "perkCount": 4},
		},
	})
	state.PackID = "dbd-survivor-challenge"
	if err := Start(&state, 1000, opPtr(OperationChallenge)); err != nil {
		t.Fatal(err)
	}
	if state.Phase != PhasePollStarting || state.Run.Draw != nil || state.Run.CharacterID == nil || *state.Run.CharacterID != survivorCharacter {
		t.Fatalf("survivor fixed start phase=%s draw=%+v character=%v", state.Phase, state.Run.Draw, state.Run.CharacterID)
	}
	if state.Loadouts[string(RoleSurvivor)].CharacterID == nil || *state.Loadouts[string(RoleSurvivor)].CharacterID != survivorCharacter {
		t.Fatal("survivor loadout missing fixed character")
	}
	if state.Config.Sequences[string(RoleKiller)].Character != true {
		t.Fatal("killer sequence mutated")
	}
	state.Phase = PhaseComplete
	state.NextAt = nil
	state.PackID = "dbd-killer-challenge"
	if err := Start(&state, 2000, opPtr(OperationChallenge)); err != nil {
		t.Fatal(err)
	}
	if state.Phase != PhaseCharacterSpin {
		t.Fatal("killer should spin character")
	}
	if state.Loadouts[string(RoleSurvivor)].CharacterID == nil || *state.Loadouts[string(RoleSurvivor)].CharacterID != survivorCharacter {
		t.Fatal("survivor loadout lost")
	}
}

func TestLegacyDocumentsKeepActiveDrawsAndLoadOuts(t *testing.T) {
	state := Initial()
	if err := Start(&state, 1000, nil); err != nil {
		t.Fatal(err)
	}
	drawID := state.Run.Draw.ID
	encoded, _ := json.Marshal(state)
	var legacyRaw map[string]any
	_ = json.Unmarshal(encoded, &legacyRaw)
	configMap := legacyRaw["config"].(map[string]any)
	delete(configMap, "layout")
	delete(configMap, "sequences")
	delete(configMap, "targets")
	delete(legacyRaw, "wins")
	delete(legacyRaw, "loadouts")
	runMap := legacyRaw["run"].(map[string]any)
	delete(runMap, "operation")
	delete(runMap, "sequence")
	legacy := stateFromMap(legacyRaw)
	Normalize(&legacy)
	if legacy.Run == nil || legacy.Run.Draw == nil || legacy.Run.Draw.ID != drawID {
		t.Fatalf("legacy draw = %+v", legacy.Run)
	}
	if legacy.PackID != "dbd-killer-challenge" {
		t.Fatalf("packId = %s", legacy.PackID)
	}
	if ok, err := Settle(&legacy, *legacy.NextAt); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, err := Settle(&legacy, *legacy.NextAt); !ok || err != nil {
		t.Fatal(err)
	}
	if legacy.Phase != PhasePollStarting {
		t.Fatalf("legacy phase = %s", legacy.Phase)
	}

	completed := Initial()
	completed.Config = configWith(t, completed.Config, map[string]any{"spinSeconds": 1})
	if err := Start(&completed, 1000, opPtr(OperationCharacters)); err != nil {
		t.Fatal(err)
	}
	if ok, err := Settle(&completed, *completed.NextAt); !ok || err != nil {
		t.Fatal(err)
	}
	character := *completed.Run.CharacterID
	completed.Loadouts = nil
	Normalize(&completed)
	if completed.Loadouts[string(RoleKiller)].CharacterID == nil || *completed.Loadouts[string(RoleKiller)].CharacterID != character {
		t.Fatalf("completed legacy loadout = %+v", completed.Loadouts[string(RoleKiller)])
	}
}

func TestPerkSlotsAndWeightedTickets(t *testing.T) {
	state := Initial()
	perks := defaultKillerPerks()
	newPerks := map[string]any{
		perks[0]: map[string]any{"copies": 5, "weight": 1},
		perks[1]: map[string]any{"copies": 1, "weight": 4},
	}
	fullState := Initial()
	fullState.Config = configWith(t, fullState.Config, map[string]any{"perkTuning": newPerks})
	fullSlots := Slots(&fullState, poolForRole(&fullState, RoleKiller, "perk"), nil)
	if len(fullSlots) != len(perks)+4 {
		t.Fatalf("tuned full slots len = %d", len(fullSlots))
	}
	fullCounts := map[string]int{}
	for _, id := range fullSlots {
		fullCounts[id]++
	}
	if fullCounts[perks[0]] != 5 || fullCounts[perks[1]] != 1 {
		t.Fatalf("full slot counts perk0=%d perk1=%d", fullCounts[perks[0]], fullCounts[perks[1]])
	}
	for index := range fullSlots {
		if fullSlots[index] == fullSlots[(index+1)%len(fullSlots)] {
			t.Fatalf("adjacent duplicate slot at %d", index)
		}
	}
	excluded := make([]any, 0, len(perks)-3)
	for _, id := range perks[3:] {
		excluded = append(excluded, id)
	}
	state.Config = configWith(t, state.Config, map[string]any{
		"perkTuning":  newPerks,
		"excludedIds": excluded,
	})
	if len(state.Config.PerkTuning) != 2 {
		t.Fatalf("perkTuning = %+v", state.Config.PerkTuning)
	}
	if tuning := Tuning(&state, perks[2]); tuning.Copies != 1 || tuning.Weight != 1 {
		t.Fatalf("implicit tuning = %+v", tuning)
	}
	entries := poolForRole(&state, RoleKiller, "perk")
	slots := Slots(&state, entries, nil)
	if len(slots) != 7 {
		t.Fatalf("slots len = %d", len(slots))
	}
	counts := map[string]int{}
	for _, id := range slots {
		counts[id]++
	}
	if counts[perks[0]] != 5 || counts[perks[1]] != 1 || counts[perks[2]] != 1 {
		t.Fatalf("slot counts = %v", counts)
	}
	won := map[string]int{}
	for ticket := 0; ticket < 10; ticket++ {
		fresh := Initial()
		fresh.Config = state.Config
		rng := &testRandom{ints: []int{0, 0, 0, 0, ticket}}
		if err := startWithRand(&fresh, 1000, opPtr(OperationPerks), rng); err != nil {
			t.Fatal(err)
		}
		draw := fresh.Run.Draw
		if len(rng.bounds) == 0 || rng.bounds[len(rng.bounds)-1] != 10 {
			t.Fatalf("ticket bound = %v want 10", rng.bounds)
		}
		if draw.PoolIDs[draw.Slot] != draw.ItemID {
			t.Fatalf("slot %d item %s pool[slot]=%s", draw.Slot, draw.ItemID, draw.PoolIDs[draw.Slot])
		}
		won[draw.ItemID]++
	}
	if won[perks[0]] != 5 || won[perks[1]] != 4 || won[perks[2]] != 1 {
		t.Fatalf("won = %v", won)
	}
}

func TestMiniRoulettesAndInnerWheel(t *testing.T) {
	base := Initial()
	perks := defaultKillerPerks()
	inside := append([]string{}, perks[:4]...)
	config := configWith(t, base.Config, map[string]any{
		"subWheels": []any{
			map[string]any{"id": "bad", "role": "killer", "name": " Bad roulette ", "perkIds": inside, "copies": 2, "weight": 3},
		},
	})
	if config.SubWheels[0].Name != "Bad roulette" || config.SubWheels[0].Copies != 2 || config.SubWheels[0].Weight != 3 {
		t.Fatalf("subWheel = %+v", config.SubWheels[0])
	}
	state := Initial()
	state.Config = config
	rng := &testRandom{ints: []int{0, 0, 0, 0, 0}}
	if err := startWithRand(&state, 1000, opPtr(OperationPerks), rng); err != nil {
		t.Fatal(err)
	}
	draw := state.Run.Draw
	if draw == nil || len(draw.PoolIDs) != len(perks)-4+2 {
		t.Fatalf("poolIds len = %d want %d (%v)", len(draw.PoolIDs), len(perks)-4+2, draw.PoolIDs)
	}
	wheelCount := 0
	for _, id := range draw.PoolIDs {
		if id == "wheel:bad" {
			wheelCount++
		}
		if containsString(inside, id) {
			t.Fatalf("inner perk %s left the main wheel", id)
		}
	}
	if wheelCount != 2 {
		t.Fatalf("wheel slots = %d", wheelCount)
	}
	if len(rng.bounds) == 0 || rng.bounds[len(rng.bounds)-1] != len(perks)-4+2*3 {
		t.Fatalf("bound = %v want %d", rng.bounds, len(perks)-4+2*3)
	}

	// Only the slice is left on the main wheel, so it always wins and opens
	// its own inner wheel on the next due transition.
	excluded := make([]any, 0, len(perks)-4)
	for _, id := range perks {
		if !containsString(inside, id) {
			excluded = append(excluded, id)
		}
	}
	only := Initial()
	only.Config = configWith(t, only.Config, map[string]any{
		"excludedIds": excluded,
		"subWheels": []any{
			map[string]any{"id": "bad", "role": "killer", "name": "Bad", "perkIds": inside, "copies": 2, "weight": 1},
		},
	})
	if err := Start(&only, 1000, opPtr(OperationPerks)); err != nil {
		t.Fatal(err)
	}
	if !equalStrings(only.Run.Draw.PoolIDs, []string{"wheel:bad", "wheel:bad"}) || only.Run.Draw.ItemID != "wheel:bad" {
		t.Fatalf("only slice draw = %+v", only.Run.Draw)
	}
	if ok, _ := Settle(&only, only.Run.Draw.EndsAt); !ok || only.Phase != PhasePerkResult || len(only.Run.PerkIDs) != 0 {
		t.Fatalf("slice settle phase=%s perks=%v", only.Phase, only.Run.PerkIDs)
	}
	if only.NextAt == nil || *only.NextAt != only.Run.Draw.EndsAt+3000 {
		t.Fatalf("slice result nextAt = %v", only.NextAt)
	}
	if ok, _ := Settle(&only, *only.NextAt-1); ok {
		t.Fatal("slice result settled early")
	}
	if ok, err := Settle(&only, *only.NextAt); !ok || err != nil {
		t.Fatal(err)
	}
	inner := only.Run.Draw
	if only.Phase != PhasePerkSpin || inner == nil || inner.WheelID == nil || *inner.WheelID != "bad" {
		t.Fatalf("inner draw = %+v phase=%s", inner, only.Phase)
	}
	for _, id := range inner.PoolIDs {
		if !containsString(inside, id) {
			t.Fatalf("inner pool leaked %s", id)
		}
	}
	if ok, err := Settle(&only, inner.EndsAt); !ok || err != nil {
		t.Fatal(err)
	}
	if only.Phase != PhaseComplete || len(only.Run.PerkIDs) != 1 || !containsString(inside, only.Run.PerkIDs[0]) {
		t.Fatalf("inner settle phase=%s perks=%v", only.Phase, only.Run.PerkIDs)
	}

	// A full challenge draws four distinct perks through the slice.
	full := Initial()
	full.Config = configWith(t, full.Config, map[string]any{
		"spinSeconds": 1,
		"excludedIds": excluded,
		"subWheels": []any{
			map[string]any{"id": "bad", "role": "killer", "name": "Bad", "perkIds": inside, "copies": 1, "weight": 1},
		},
		"sequences": map[string]any{
			"killer":   map[string]any{"character": true, "fixedCharacterId": nil, "poll": false, "perks": true, "perkCount": 4},
			"survivor": map[string]any{"character": true, "fixedCharacterId": nil, "poll": true, "perks": true, "perkCount": 4},
		},
	})
	if err := Start(&full, 1000, opPtr(OperationChallenge)); err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 80 && full.Phase != PhaseComplete; step++ {
		if full.NextAt == nil {
			t.Fatalf("stalled phase=%s", full.Phase)
		}
		if ok, err := Settle(&full, *full.NextAt); err != nil {
			t.Fatal(err)
		} else if !ok {
			t.Fatalf("did not settle phase=%s", full.Phase)
		}
	}
	if full.Phase != PhaseComplete {
		t.Fatalf("full challenge phase=%s", full.Phase)
	}
	sortedPerks := append([]string{}, full.Run.PerkIDs...)
	sortedInside := append([]string{}, inside...)
	sort.Strings(sortedPerks)
	sort.Strings(sortedInside)
	if !equalStrings(sortedPerks, sortedInside) {
		t.Fatalf("full perks = %v want %v", sortedPerks, sortedInside)
	}

	// An emptied mini roulette falls back to the main wheel.
	fallback := Initial()
	fallback.Config = config
	if err := Start(&fallback, 1000, opPtr(OperationPerks)); err != nil {
		t.Fatal(err)
	}
	fallback.Phase = PhasePerkResult
	fallback.Run.Draw.ItemID = "wheel:bad"
	fallback.NextAt = ptrInt64(5000)
	fallback.Config.ExcludedIDs = append(fallback.Config.ExcludedIDs, inside...)
	if ok, err := Settle(&fallback, 5000); !ok || err != nil {
		t.Fatal(err)
	}
	if fallback.Phase != PhasePerkSpin || fallback.Run.Draw == nil || fallback.Run.Draw.WheelID != nil {
		t.Fatalf("fallback draw = %+v phase=%s", fallback.Run.Draw, fallback.Phase)
	}
	for _, id := range fallback.Run.Draw.PoolIDs {
		if id == "wheel:bad" || containsString(inside, id) {
			t.Fatalf("fallback pool leaked %s", id)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

func TestMiniRouletteValidation(t *testing.T) {
	base := Initial()
	perks := defaultKillerPerks()
	survivorPerks := defaultSurvivorPerks()
	wheel := func(over map[string]any) map[string]any {
		out := map[string]any{"id": "w", "role": "killer", "name": "Bad", "perkIds": []any{perks[0], perks[1]}, "copies": 1, "weight": 1}
		for key, value := range over {
			out[key] = value
		}
		return out
	}
	invalid := [][]any{
		{wheel(map[string]any{"perkIds": []any{perks[0]}})},
		{wheel(map[string]any{"perkIds": []any{perks[0], survivorPerks[0]}})},
		{wheel(map[string]any{"id": "x"}), wheel(map[string]any{})},
		{wheel(map[string]any{"id": "bad id"})},
		{wheel(map[string]any{"name": "   "})},
		{wheel(map[string]any{"name": strings.Repeat("x", 41)})},
		{wheel(map[string]any{"copies": 6})},
		{wheel(map[string]any{"weight": 11})},
		{wheel(map[string]any{"role": "both"})},
		{wheel(map[string]any{"extra": true})},
	}
	eleven := make([]any, 0, 11)
	for index := 0; index < 11; index++ {
		eleven = append(eleven, wheel(map[string]any{
			"id":      "w" + string(rune('a'+index)),
			"perkIds": []any{perks[index*2], perks[index*2+1]},
		}))
	}
	invalid = append(invalid, eleven)
	for index, wheels := range invalid {
		m := configToMap(base.Config)
		m["subWheels"] = wheels
		if _, err := ParseConfig(m); testErrorCode(err) != "invalid" {
			t.Fatalf("subWheels case %d err = %v", index, err)
		}
	}
	ten := make([]any, 0, 10)
	for index := 0; index < 10; index++ {
		ten = append(ten, wheel(map[string]any{
			"id":      "w" + string(rune('a'+index)),
			"perkIds": []any{perks[index*2], perks[index*2+1]},
		}))
	}
	m := configToMap(base.Config)
	m["subWheels"] = ten
	parsed, err := ParseConfig(m)
	if err != nil || len(parsed.SubWheels) != 10 {
		t.Fatalf("ten wheels = %d err=%v", len(parsed.SubWheels), err)
	}
	legacyMap := clonePlainMap(t, configToMap(base.Config))
	delete(legacyMap, "subWheels")
	legacy := stateFromMap(map[string]any{"packId": "dbd-killer-challenge", "config": legacyMap})
	Normalize(&legacy)
	if legacy.Config.SubWheels == nil || len(legacy.Config.SubWheels) != 0 {
		t.Fatalf("legacy subWheels = %v", legacy.Config.SubWheels)
	}
}

func TestPublicStateMasksCardsAndOmitsChoiceIDs(t *testing.T) {
	state := Initial()
	if err := Start(&state, 1000, nil); err != nil {
		t.Fatal(err)
	}
	state.Run.ChoiceIDs = []string{"c1", "c2"}
	hidden := PublicState(&state)
	if _, exists := hidden["run"].(map[string]any)["choiceIds"]; exists {
		t.Fatal("public run leaked choiceIds")
	}
	cards := hidden["run"].(map[string]any)["cards"].([]any)
	if len(cards) != 5 {
		t.Fatalf("hidden cards len = %d", len(cards))
	}
	for _, card := range cards {
		if card != nil {
			t.Fatalf("hidden card = %v", card)
		}
	}
	state.Run.Cards = []int{0, 1, 2, 3, 4}
	Reveal(&state, []int{1, 2, 3, 4, 5}, 2000)
	revealed := PublicState(&state)
	visibleCards := revealed["run"].(map[string]any)["cards"].([]any)
	expected := []int{0, 1, 2, 3, 4}
	for index, card := range visibleCards {
		if card != expected[index] {
			t.Fatalf("visible card[%d] = %v", index, card)
		}
	}
	if revealed["run"].(map[string]any)["winningCard"] != 4 {
		t.Fatalf("winningCard = %v", revealed["run"].(map[string]any)["winningCard"])
	}
}

func TestUTF8TextValidationAndPollTitle(t *testing.T) {
	if _, err := textValue(strings.Repeat("é", 64), "field", 64); err != nil {
		t.Fatalf("64 multibyte runes rejected: %v", err)
	}
	if _, err := textValue(strings.Repeat("é", 65), "field", 64); err == nil {
		t.Fatal("65 multibyte runes accepted")
	}
	if _, err := textValue("  ñandú 😀  ", "field", 64); err != nil {
		t.Fatal(err)
	}
	state := Initial()
	state.Config.Language = "es"
	rng := &testRandom{uuids: []string{"ñ😀café-1234-5678-9abc-def012345678"}}
	if err := startWithRand(&state, 1000, nil, rng); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(state.Run.PollTitle, "Elige una carta") {
		t.Fatalf("spanish poll title = %q", state.Run.PollTitle)
	}
	if !strings.HasPrefix(state.Run.PollTitle, "DBD: Elige una carta (ñ😀café-") {
		t.Fatalf("poll title id prefix = %q", state.Run.PollTitle)
	}
	if !strings.Contains(state.Run.PollTitle, "ñ😀") {
		t.Fatalf("poll title lost multibyte bytes: %q", state.Run.PollTitle)
	}
}
