package widgets

import (
	"fmt"
	"sort"
	"strings"

	"dimacron/internal/doc"
)

const (
	MAX_PERK_COPIES     = 5
	MAX_PERK_WEIGHT     = 10
	MAX_SUB_WHEELS      = 10
	MIN_SUB_WHEEL_PERKS = 2
	MIN_WHEEL_PERKS     = 4
	SUB_WHEEL_PREFIX    = "wheel:"
	subWheelSlotPrefix  = SUB_WHEEL_PREFIX
)

// Phase is one persisted widget run phase.
type Phase string

const (
	PhaseIdle            Phase = "idle"
	PhaseCharacterSpin   Phase = "character-spin"
	PhaseCharacterResult Phase = "character-result"
	PhasePollStarting    Phase = "poll-starting"
	PhasePolling         Phase = "polling"
	PhasePollError       Phase = "poll-error"
	PhaseReveal          Phase = "reveal"
	PhasePerkSpin        Phase = "perk-spin"
	PhasePerkResult      Phase = "perk-result"
	PhaseComplete        Phase = "complete"
)

// Sequence is the frozen per-run operation sequence.
type Sequence struct {
	Character        bool    `bson:"character" json:"character"`
	FixedCharacterID *string `bson:"fixedCharacterId" json:"fixedCharacterId"`
	Poll             bool    `bson:"poll" json:"poll"`
	Perks            bool    `bson:"perks" json:"perks"`
	PerkCount        int     `bson:"perkCount" json:"perkCount"`
}

// Layout is the widget overlay layout.
type Layout struct {
	CameraCorner             string `bson:"cameraCorner" json:"cameraCorner"`
	CameraWidth              int    `bson:"cameraWidth" json:"cameraWidth"`
	CameraHeight             int    `bson:"cameraHeight" json:"cameraHeight"`
	LoadoutMode              string `bson:"loadoutMode" json:"loadoutMode"`
	AutoCompact              bool   `bson:"autoCompact" json:"autoCompact"`
	ProgressStyle            string `bson:"progressStyle" json:"progressStyle"`
	ShowActive               bool   `bson:"showActive" json:"showActive"`
	ShowInfo                 bool   `bson:"showInfo" json:"showInfo"`
	ShowProgress             bool   `bson:"showProgress" json:"showProgress"`
	HideActiveDuringGameplay bool   `bson:"hideActiveDuringGameplay" json:"hideActiveDuringGameplay"`
}

// PerkTuning customizes one perk's wheel slots and weight.
type PerkTuning struct {
	Copies int `bson:"copies" json:"copies"`
	Weight int `bson:"weight" json:"weight"`
}

// SubWheel is a mini roulette slice on its role's perk wheel.
type SubWheel struct {
	ID      string   `bson:"id" json:"id"`
	Role    Role     `bson:"role" json:"role"`
	Name    string   `bson:"name" json:"name"`
	PerkIDs []string `bson:"perkIds" json:"perkIds"`
	Copies  int      `bson:"copies" json:"copies"`
	Weight  int      `bson:"weight" json:"weight"`
}

// Config is the persisted widget channel configuration.
type Config struct {
	PerkTuning           map[string]PerkTuning `bson:"perkTuning" json:"perkTuning"`
	SubWheels            []SubWheel            `bson:"subWheels" json:"subWheels"`
	Sequences            map[string]Sequence   `bson:"sequences" json:"sequences"`
	Layout               Layout                `bson:"layout" json:"layout"`
	Targets              map[string]int        `bson:"targets" json:"targets"`
	Language             string                `bson:"language" json:"language"`
	CharacterDesign      CharacterDesign       `bson:"characterDesign" json:"characterDesign"`
	SpinSeconds          int                   `bson:"spinSeconds" json:"spinSeconds"`
	PollSeconds          int                   `bson:"pollSeconds" json:"pollSeconds"`
	ChannelPointsVoting  bool                  `bson:"channelPointsVoting" json:"channelPointsVoting"`
	ChannelPointsPerVote int                   `bson:"channelPointsPerVote" json:"channelPointsPerVote"`
	JokerChance          int                   `bson:"jokerChance" json:"jokerChance"`
	JokerPointsPerVote   int                   `bson:"jokerPointsPerVote" json:"jokerPointsPerVote"`
	IncludeUnavailable   bool                  `bson:"includeUnavailable" json:"includeUnavailable"`
	ExcludedIDs          []string              `bson:"excludedIds" json:"excludedIds"`
}

// Draw is one character or perk wheel draw.
type Draw struct {
	ID        string          `bson:"id" json:"id"`
	Kind      string          `bson:"kind" json:"kind"`
	Design    CharacterDesign `bson:"design" json:"design"`
	ItemID    string          `bson:"itemId" json:"itemId"`
	PoolIDs   []string        `bson:"poolIds" json:"poolIds"`
	Slot      int             `bson:"slot" json:"slot"`
	WheelID   *string         `bson:"wheelId,omitempty" json:"wheelId,omitempty"`
	StartedAt int64           `bson:"startedAt" json:"startedAt"`
	EndsAt    int64           `bson:"endsAt" json:"endsAt"`
}

// Run is one widget challenge/poll/perk run.
type Run struct {
	Operation          *Operation `bson:"operation,omitempty" json:"operation,omitempty"`
	Sequence           *Sequence  `bson:"sequence,omitempty" json:"sequence,omitempty"`
	ID                 string     `bson:"id" json:"id"`
	CharacterID        *string    `bson:"characterId" json:"characterId"`
	PerkIDs            []string   `bson:"perkIds" json:"perkIds"`
	Draw               *Draw      `bson:"draw" json:"draw"`
	Cards              []int      `bson:"cards" json:"cards"`
	Votes              []int      `bson:"votes" json:"votes"`
	ChannelPointsVotes []int      `bson:"channelPointsVotes,omitempty" json:"channelPointsVotes,omitempty"`
	WinningCard        *int       `bson:"winningCard" json:"winningCard"`
	PerkCount          *int       `bson:"perkCount" json:"perkCount"`
	PollID             *string    `bson:"pollId" json:"pollId"`
	ChoiceIDs          []string   `bson:"choiceIds" json:"choiceIds"`
	PollTitle          string     `bson:"pollTitle" json:"pollTitle"`
	PollEndsAt         *int64     `bson:"pollEndsAt" json:"pollEndsAt"`
	Joker              *bool      `bson:"joker,omitempty" json:"joker,omitempty"`
	Error              *string    `bson:"error" json:"error"`
}

// Loadout is the last known role loadout.
type Loadout struct {
	CharacterID *string  `bson:"characterId" json:"characterId"`
	PerkIDs     []string `bson:"perkIds" json:"perkIds"`
}

// State is the persisted widget state document field.
type State struct {
	Wins     map[string]int     `bson:"wins" json:"wins"`
	Loadouts map[string]Loadout `bson:"loadouts" json:"loadouts"`
	PackID   string             `bson:"packId" json:"packId"`
	Config   Config             `bson:"config" json:"config"`
	Visible  bool               `bson:"visible" json:"visible"`
	Phase    Phase              `bson:"phase" json:"phase"`
	Run      *Run               `bson:"run" json:"run"`
	NextAt   *int64             `bson:"nextAt" json:"nextAt"`
}

func ptrString(value string) *string { return &value }
func ptrInt(value int) *int          { return &value }
func ptrInt64(value int64) *int64    { return &value }
func ptrBool(value bool) *bool       { return &value }

func copyStringPtr(value *string) *string {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func copyInt64Ptr(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func copyStringSlice(values []string) []string {
	if values == nil {
		return []string{}
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
}

func copyIntSlice(values []int) []int {
	if values == nil {
		return []int{}
	}
	out := make([]int, len(values))
	copy(out, values)
	return out
}

// DefaultSequence mirrors defaultSequence().
func DefaultSequence() Sequence {
	return Sequence{Character: true, FixedCharacterID: nil, Poll: true, Perks: true, PerkCount: 4}
}

// DefaultLayout mirrors defaultLayout().
func DefaultLayout() Layout {
	return Layout{
		CameraCorner:             "bottom-right",
		CameraWidth:              512,
		CameraHeight:             288,
		LoadoutMode:              "detailed",
		AutoCompact:              true,
		ProgressStyle:            "badges",
		ShowActive:               true,
		ShowInfo:                 true,
		ShowProgress:             true,
		HideActiveDuringGameplay: true,
	}
}

func defaultSequences() map[string]Sequence {
	return map[string]Sequence{
		string(RoleKiller):   DefaultSequence(),
		string(RoleSurvivor): DefaultSequence(),
	}
}

func defaultTargets() map[string]int {
	return map[string]int{string(RoleKiller): 3, string(RoleSurvivor): 4}
}

func defaultLoadouts() map[string]Loadout {
	return map[string]Loadout{
		string(RoleKiller):   {CharacterID: nil, PerkIDs: []string{}},
		string(RoleSurvivor): {CharacterID: nil, PerkIDs: []string{}},
	}
}

func defaultConfig() Config {
	return Config{
		PerkTuning:           map[string]PerkTuning{},
		SubWheels:            []SubWheel{},
		Sequences:            defaultSequences(),
		Layout:               DefaultLayout(),
		Targets:              defaultTargets(),
		Language:             "en",
		CharacterDesign:      DesignCards,
		SpinSeconds:          4,
		PollSeconds:          30,
		ChannelPointsVoting:  false,
		ChannelPointsPerVote: 100,
		JokerChance:          0,
		JokerPointsPerVote:   100,
		IncludeUnavailable:   false,
		ExcludedIDs:          []string{},
	}
}

// Initial mirrors initial() from widgets/model.ts.
func Initial() State {
	return State{
		PackID:   "dbd-killer-challenge",
		Config:   defaultConfig(),
		Visible:  false,
		Phase:    PhaseIdle,
		Run:      nil,
		NextAt:   nil,
		Wins:     map[string]int{string(RoleKiller): 0, string(RoleSurvivor): 0},
		Loadouts: defaultLoadouts(),
	}
}

func (state *State) ensureConfigDefaults() {
	if state == nil {
		return
	}
	if state.Config.Language == "" {
		state.Config.Language = "en"
	}
	if state.Config.CharacterDesign == "" {
		state.Config.CharacterDesign = DesignCards
	}
	if state.Config.SpinSeconds == 0 {
		state.Config.SpinSeconds = 4
	}
	if state.Config.PollSeconds == 0 {
		state.Config.PollSeconds = 30
	}
	if state.Config.ChannelPointsPerVote == 0 {
		state.Config.ChannelPointsPerVote = 100
	}
	if state.Config.JokerPointsPerVote == 0 {
		state.Config.JokerPointsPerVote = 100
	}
	if state.Config.Sequences == nil {
		state.Config.Sequences = defaultSequences()
	} else {
		for _, role := range []string{string(RoleKiller), string(RoleSurvivor)} {
			if _, ok := state.Config.Sequences[role]; !ok {
				state.Config.Sequences[role] = DefaultSequence()
			}
		}
	}
	if state.Config.Layout == (Layout{}) {
		state.Config.Layout = DefaultLayout()
	}
	if state.Config.Targets == nil {
		state.Config.Targets = defaultTargets()
	} else {
		if _, ok := state.Config.Targets[string(RoleKiller)]; !ok {
			state.Config.Targets[string(RoleKiller)] = 3
		}
		if _, ok := state.Config.Targets[string(RoleSurvivor)]; !ok {
			state.Config.Targets[string(RoleSurvivor)] = 4
		}
	}
	if state.Config.PerkTuning == nil {
		state.Config.PerkTuning = map[string]PerkTuning{}
	}
	if state.Config.SubWheels == nil {
		state.Config.SubWheels = []SubWheel{}
	}
	if state.Config.ExcludedIDs == nil {
		state.Config.ExcludedIDs = []string{}
	}
}

// Normalize mirrors normalize(state) in widgets/model.ts, filling defaults for
// legacy channel documents in memory while keeping active runs intact.
func Normalize(state *State) {
	normalizeState(state)
}

func normalizeState(state *State) {
	if state == nil {
		return
	}
	state.ensureConfigDefaults()
	if state.Wins == nil {
		state.Wins = map[string]int{string(RoleKiller): 0, string(RoleSurvivor): 0}
	} else {
		if _, ok := state.Wins[string(RoleKiller)]; !ok {
			state.Wins[string(RoleKiller)] = 0
		}
		if _, ok := state.Wins[string(RoleSurvivor)]; !ok {
			state.Wins[string(RoleSurvivor)] = 0
		}
	}
	if state.Loadouts == nil {
		state.Loadouts = defaultLoadouts()
		if state.Run != nil {
			if pack, err := lookupPack(state.PackID); err == nil {
				state.Loadouts[string(pack.Role)] = Loadout{
					CharacterID: copyStringPtr(state.Run.CharacterID),
					PerkIDs:     copyStringSlice(state.Run.PerkIDs),
				}
			}
		}
	} else {
		for _, role := range []string{string(RoleKiller), string(RoleSurvivor)} {
			loadout, ok := state.Loadouts[role]
			if !ok {
				state.Loadouts[role] = Loadout{PerkIDs: []string{}}
				continue
			}
			if loadout.PerkIDs == nil {
				loadout.PerkIDs = []string{}
				state.Loadouts[role] = loadout
			}
		}
	}
}

// Tuning returns the perk tuning or the implicit {copies:1,weight:1}.
func Tuning(state *State, id string) PerkTuning {
	if state != nil {
		if tuning, ok := state.Config.PerkTuning[id]; ok {
			return tuning
		}
	}
	return PerkTuning{Copies: 1, Weight: 1}
}

// SubWheelSlot mirrors subWheelSlot(id).
func SubWheelSlot(id string) string {
	return subWheelSlotPrefix + id
}

func subWheelsForRole(state *State, role Role) []SubWheel {
	out := make([]SubWheel, 0)
	for _, wheel := range state.Config.SubWheels {
		if wheel.Role == role {
			out = append(out, wheel)
		}
	}
	return out
}

// SubWheels returns the mini roulettes configured for one role.
func SubWheels(state *State, role Role) []SubWheel {
	if state == nil {
		return []SubWheel{}
	}
	return subWheelsForRole(state, role)
}

func slotWeight(state *State, id string) int {
	if strings.HasPrefix(id, SUB_WHEEL_PREFIX) {
		for _, wheel := range state.Config.SubWheels {
			if SubWheelSlot(wheel.ID) == id {
				return wheel.Weight
			}
		}
		return 1
	}
	return Tuning(state, id).Weight
}

type slotPosition struct {
	id string
	at float64
}

// Slots spreads each perk's slots evenly around the wheel.
func Slots(state *State, entries []Entry, wheels []SubWheel) []string {
	type slotItem struct {
		id     string
		copies int
	}
	items := make([]slotItem, 0, len(entries)+len(wheels))
	for _, entry := range entries {
		copies := 1
		if entry.Kind == "perk" {
			copies = Tuning(state, entry.ID).Copies
		}
		items = append(items, slotItem{id: entry.ID, copies: copies})
	}
	for _, wheel := range wheels {
		items = append(items, slotItem{id: SubWheelSlot(wheel.ID), copies: wheel.Copies})
	}
	n := len(items)
	positions := make([]slotPosition, 0)
	if n == 0 {
		return []string{}
	}
	for index, item := range items {
		if item.copies <= 0 {
			continue
		}
		for copyIndex := 0; copyIndex < item.copies; copyIndex++ {
			at := (float64(copyIndex) + (float64(index)+0.5)/float64(n)) / float64(item.copies)
			positions = append(positions, slotPosition{id: item.id, at: at})
		}
	}
	sort.SliceStable(positions, func(i, j int) bool { return positions[i].at < positions[j].at })
	out := make([]string, len(positions))
	for index, position := range positions {
		out[index] = position.id
	}
	return out
}

// Pool returns the enabled entries for a pack role and kind.
func Pool(state *State, kind string) []Entry {
	if state == nil {
		return []Entry{}
	}
	pack, err := lookupPack(state.PackID)
	if err != nil {
		return []Entry{}
	}
	out := make([]Entry, 0)
	for _, entry := range catalogData.Entries {
		if entry.Role != string(pack.Role) || entry.Kind != kind {
			continue
		}
		if !state.Config.IncludeUnavailable && !entry.Available {
			continue
		}
		if containsString(state.Config.ExcludedIDs, entry.ID) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

// Active mirrors active(state).
func Active(state *State) bool {
	if state == nil {
		return false
	}
	switch state.Phase {
	case PhaseIdle, PhaseComplete, PhasePollError:
		return false
	default:
		return true
	}
}

// Idle mirrors idle(state): fail with busy 409 unless idle/complete (or reset
// from poll-error).
func Idle(state *State) error {
	if Active(state) || state.Phase == PhasePollError {
		return fail("busy", "Finish or reset the challenge first", 409)
	}
	return nil
}

func subWheelConfig(input any) ([]SubWheel, error) {
	if input == nil {
		return nil, fail("invalid", fmt.Sprintf("Use at most %d mini roulettes per role", MAX_SUB_WHEELS))
	}
	rawArray := docArrayOf(input)
	if rawArray == nil || len(rawArray) > MAX_SUB_WHEELS*2 {
		return nil, fail("invalid", fmt.Sprintf("Use at most %d mini roulettes per role", MAX_SUB_WHEELS))
	}
	ids := map[string]bool{}
	perks := map[string]bool{}
	out := make([]SubWheel, 0, len(rawArray))
	for _, value := range rawArray {
		row, err := objectValue(value)
		if err != nil {
			return nil, err
		}
		for key := range row {
			if !allowedKey(key, "id", "role", "name", "perkIds", "copies", "weight") {
				return nil, fail("invalid", "Unknown mini roulette setting")
			}
		}
		id, err := textValue(row["id"], "Mini roulette ID", 40)
		if err != nil {
			return nil, err
		}
		if !validMiniRouletteID(id) || ids[id] {
			return nil, fail("invalid", "Mini roulette IDs must be unique letters, numbers, - or _")
		}
		ids[id] = true
		roleValue, ok := row["role"].(string)
		if !ok || (roleValue != string(RoleKiller) && roleValue != string(RoleSurvivor)) {
			return nil, fail("invalid", "Choose killer or survivor for the mini roulette")
		}
		role := Role(roleValue)
		name, err := textValue(row["name"], "Mini roulette name", 40)
		if err != nil {
			return nil, err
		}
		perkArray := docArrayOf(row["perkIds"])
		if perkArray == nil || len(perkArray) < MIN_SUB_WHEEL_PERKS || len(perkArray) > len(catalogData.Entries) {
			return nil, fail("invalid", fmt.Sprintf("A mini roulette needs at least %d perks", MIN_SUB_WHEEL_PERKS))
		}
		perkIDs := make([]string, 0, len(perkArray))
		for _, rawPerk := range perkArray {
			perk, ok := rawPerk.(string)
			if !ok || !catalogEntryForRole(perk, role, "perk") {
				return nil, fail("invalid", "Mini roulettes only hold perks of their role")
			}
			if perks[perk] {
				return nil, fail("invalid", "A perk can only be in one mini roulette")
			}
			perks[perk] = true
			perkIDs = append(perkIDs, perk)
		}
		copies, err := integerValue(row["copies"], "slots", 1, MAX_PERK_COPIES)
		if err != nil {
			return nil, err
		}
		weight, err := integerValue(row["weight"], "weight", 1, MAX_PERK_WEIGHT)
		if err != nil {
			return nil, err
		}
		out = append(out, SubWheel{ID: id, Role: role, Name: name, PerkIDs: perkIDs, Copies: copies, Weight: weight})
	}
	for _, role := range []Role{RoleKiller, RoleSurvivor} {
		count := 0
		for _, wheel := range out {
			if wheel.Role == role {
				count++
			}
		}
		if count > MAX_SUB_WHEELS {
			return nil, fail("invalid", fmt.Sprintf("Use at most %d mini roulettes per role", MAX_SUB_WHEELS))
		}
	}
	return out, nil
}

func validMiniRouletteID(id string) bool {
	if id == "" {
		return false
	}
	for index := 0; index < len(id); index++ {
		c := id[index]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func perkTuningConfig(input any) (map[string]PerkTuning, error) {
	data, err := objectValue(input)
	if err != nil {
		return nil, err
	}
	out := make(map[string]PerkTuning)
	for id, value := range data {
		if !catalogPerk(id) {
			return nil, fail("invalid", "Slots and weight only apply to perks")
		}
		row, err := objectValue(value)
		if err != nil {
			return nil, err
		}
		for key := range row {
			if key != "copies" && key != "weight" {
				return nil, fail("invalid", "Unknown perk tuning setting")
			}
		}
		copies, err := integerValue(row["copies"], "slots", 1, MAX_PERK_COPIES)
		if err != nil {
			return nil, err
		}
		weight, err := integerValue(row["weight"], "weight", 1, MAX_PERK_WEIGHT)
		if err != nil {
			return nil, err
		}
		// Defaults stay implicit so the document only grows with real changes.
		if copies != 1 || weight != 1 {
			out[id] = PerkTuning{Copies: copies, Weight: weight}
		}
	}
	return out, nil
}

func parseLayoutValue(input any) (Layout, error) {
	data, err := objectValue(input)
	if err != nil {
		return Layout{}, err
	}
	allowed := map[string]bool{
		"cameraCorner": true, "cameraWidth": true, "cameraHeight": true,
		"loadoutMode": true, "autoCompact": true, "progressStyle": true,
		"showActive": true, "showInfo": true, "showProgress": true,
		"hideActiveDuringGameplay": true,
	}
	for key := range data {
		if !allowed[key] {
			return Layout{}, fail("invalid", "Unknown layout setting")
		}
	}
	cameraCorner, _ := data["cameraCorner"].(string)
	switch cameraCorner {
	case "top-left", "top-right", "bottom-left", "bottom-right":
	default:
		return Layout{}, fail("invalid", "Choose a camera corner")
	}
	loadoutMode, _ := data["loadoutMode"].(string)
	progressStyle, _ := data["progressStyle"].(string)
	if (loadoutMode != "detailed" && loadoutMode != "compact") || (progressStyle != "badges" && progressStyle != "bar") {
		return Layout{}, fail("invalid", "Invalid loadout or progress style")
	}
	boolNames := []string{"autoCompact", "showActive", "showInfo", "showProgress", "hideActiveDuringGameplay"}
	boolValues := make(map[string]bool, len(boolNames))
	for _, key := range boolNames {
		value, ok := data[key].(bool)
		if !ok {
			return Layout{}, fail("invalid", key+" must be a boolean")
		}
		boolValues[key] = value
	}
	cameraWidth, err := integerValue(data["cameraWidth"], "cameraWidth", 320, 800)
	if err != nil {
		return Layout{}, err
	}
	cameraHeight, err := integerValue(data["cameraHeight"], "cameraHeight", 180, 640)
	if err != nil {
		return Layout{}, err
	}
	return Layout{
		CameraCorner:             cameraCorner,
		CameraWidth:              cameraWidth,
		CameraHeight:             cameraHeight,
		LoadoutMode:              loadoutMode,
		AutoCompact:              boolValues["autoCompact"],
		ProgressStyle:            progressStyle,
		ShowActive:               boolValues["showActive"],
		ShowInfo:                 boolValues["showInfo"],
		ShowProgress:             boolValues["showProgress"],
		HideActiveDuringGameplay: boolValues["hideActiveDuringGameplay"],
	}, nil
}

// ParseLayout validates layout settings.
func ParseLayout(input any) (Layout, error) {
	return parseLayoutValue(input)
}

func parseSequenceValue(input any, role Role) (Sequence, error) {
	data, err := objectValue(input)
	if err != nil {
		return Sequence{}, err
	}
	for key := range data {
		if !allowedKey(key, "character", "fixedCharacterId", "poll", "perks", "perkCount") {
			return Sequence{}, fail("invalid", "Unknown sequence setting")
		}
	}
	bools := make(map[string]bool, 3)
	for _, key := range []string{"character", "poll", "perks"} {
		value, ok := data[key].(bool)
		if !ok {
			return Sequence{}, fail("invalid", key+" must be a boolean")
		}
		bools[key] = value
	}
	fixedValue, hasFixed := data["fixedCharacterId"]
	if !hasFixed {
		return Sequence{}, fail("invalid", "Choose a character for this role")
	}
	var fixed *string
	if fixedValue != nil {
		text, ok := fixedValue.(string)
		if !ok || !catalogEntryForRole(text, role, "character") {
			return Sequence{}, fail("invalid", "Choose a character for this role")
		}
		fixed = ptrString(text)
	}
	if !bools["character"] && fixed == nil {
		return Sequence{}, fail("invalid", "A skipped character draw needs a fixed character")
	}
	perkCount, err := integerValue(data["perkCount"], "perkCount", 0, 4)
	if err != nil {
		return Sequence{}, err
	}
	return Sequence{
		Character:        bools["character"],
		FixedCharacterID: fixed,
		Poll:             bools["poll"],
		Perks:            bools["perks"],
		PerkCount:        perkCount,
	}, nil
}

// ParseConfig validates the merged widget configuration payload.
func ParseConfig(input any) (Config, error) {
	data, err := objectValue(input)
	if err != nil {
		return Config{}, err
	}
	allowed := []string{
		"language", "characterDesign", "spinSeconds", "pollSeconds",
		"channelPointsVoting", "channelPointsPerVote", "jokerChance",
		"jokerPointsPerVote", "includeUnavailable", "excludedIds",
		"perkTuning", "subWheels", "sequences", "layout", "targets",
	}
	for key := range data {
		if !allowedKey(key, allowed...) {
			return Config{}, fail("invalid", "Unknown widget setting")
		}
	}
	language, ok := data["language"].(string)
	if !ok || (language != "en" && language != "es") {
		return Config{}, fail("invalid", "Choose English or Spanish")
	}
	design := DesignCards
	if designValue, exists := data["characterDesign"]; exists {
		text, ok := designValue.(string)
		if !ok {
			return Config{}, fail("invalid", "Choose cards, reel, wheel, or last one standing for the character roulette")
		}
		switch CharacterDesign(text) {
		case DesignCards, DesignReel, DesignWheel, DesignElimination:
			design = CharacterDesign(text)
		default:
			return Config{}, fail("invalid", "Choose cards, reel, wheel, or last one standing for the character roulette")
		}
	}
	includeUnavailable, ok := data["includeUnavailable"].(bool)
	if !ok {
		return Config{}, fail("invalid", "includeUnavailable must be a boolean")
	}
	channelPointsVoting := false
	if votingValue, exists := data["channelPointsVoting"]; exists {
		flag, ok := votingValue.(bool)
		if !ok {
			return Config{}, fail("invalid", "channelPointsVoting must be a boolean")
		}
		channelPointsVoting = flag
	}
	excludedRaw, ok := data["excludedIds"]
	if !ok || excludedRaw == nil {
		return Config{}, fail("invalid", "Unknown excluded entry")
	}
	excludedArray := docArrayOf(excludedRaw)
	if excludedArray == nil || len(excludedArray) > len(catalogData.Entries) {
		return Config{}, fail("invalid", "Unknown excluded entry")
	}
	excluded := make([]string, 0, len(excludedArray))
	excludedSeen := map[string]bool{}
	for _, rawID := range excludedArray {
		id, ok := rawID.(string)
		if !ok {
			return Config{}, fail("invalid", "Unknown excluded entry")
		}
		if _, exists := catalogEntry(id); !exists {
			return Config{}, fail("invalid", "Unknown excluded entry")
		}
		if !excludedSeen[id] {
			excludedSeen[id] = true
			excluded = append(excluded, id)
		}
	}
	sequences := defaultSequences()
	if rawSequences, exists := data["sequences"]; exists {
		m := docMapOf(rawSequences)
		if m == nil {
			return Config{}, fail("invalid", "Expected an object")
		}
		for key := range m {
			if key != string(RoleKiller) && key != string(RoleSurvivor) {
				return Config{}, fail("invalid", "Unknown sequence role")
			}
		}
		killerRaw, killerOK := m[string(RoleKiller)]
		survivorRaw, survivorOK := m[string(RoleSurvivor)]
		if !killerOK || !survivorOK {
			return Config{}, fail("invalid", "Expected an object")
		}
		killerSequence, err := parseSequenceValue(killerRaw, RoleKiller)
		if err != nil {
			return Config{}, err
		}
		survivorSequence, err := parseSequenceValue(survivorRaw, RoleSurvivor)
		if err != nil {
			return Config{}, err
		}
		sequences = map[string]Sequence{
			string(RoleKiller):   killerSequence,
			string(RoleSurvivor): survivorSequence,
		}
	}
	targets := defaultTargets()
	if rawTargets, exists := data["targets"]; exists {
		m := docMapOf(rawTargets)
		if m == nil {
			return Config{}, fail("invalid", "Expected an object")
		}
		for key := range m {
			if key != string(RoleKiller) && key != string(RoleSurvivor) {
				return Config{}, fail("invalid", "Unknown progress role")
			}
		}
		killerRaw, killerOK := m[string(RoleKiller)]
		survivorRaw, survivorOK := m[string(RoleSurvivor)]
		if !killerOK || !survivorOK {
			return Config{}, fail("invalid", "Expected an object")
		}
		killerTarget, err := integerValue(killerRaw, "killer target", 1, 20)
		if err != nil {
			return Config{}, err
		}
		survivorTarget, err := integerValue(survivorRaw, "survivor target", 1, 20)
		if err != nil {
			return Config{}, err
		}
		targets = map[string]int{
			string(RoleKiller):   killerTarget,
			string(RoleSurvivor): survivorTarget,
		}
	}
	spinSeconds, err := integerValue(data["spinSeconds"], "spinSeconds", 1, 15)
	if err != nil {
		return Config{}, err
	}
	pollSeconds, err := integerValue(data["pollSeconds"], "pollSeconds", 15, 180)
	if err != nil {
		return Config{}, err
	}
	channelPointsPerVoteValue := any(100)
	if value, exists := data["channelPointsPerVote"]; exists {
		if value == nil {
			channelPointsPerVoteValue = nil
		} else {
			channelPointsPerVoteValue = value
		}
	}
	channelPointsPerVote, err := integerValue(channelPointsPerVoteValue, "channelPointsPerVote", 1, 1_000_000)
	if err != nil {
		return Config{}, err
	}
	jokerChanceValue := any(0)
	if value, exists := data["jokerChance"]; exists {
		jokerChanceValue = value
	}
	jokerChance, err := integerValue(jokerChanceValue, "jokerChance", 0, 100)
	if err != nil {
		return Config{}, err
	}
	jokerPointsValue := any(100)
	if value, exists := data["jokerPointsPerVote"]; exists {
		jokerPointsValue = value
	}
	jokerPointsPerVote, err := integerValue(jokerPointsValue, "jokerPointsPerVote", 1, 1_000_000)
	if err != nil {
		return Config{}, err
	}
	perkTuningInput := any(map[string]any{})
	if value, exists := data["perkTuning"]; exists && value != nil {
		perkTuningInput = value
	}
	perkTuning, err := perkTuningConfig(perkTuningInput)
	if err != nil {
		return Config{}, err
	}
	subWheelsInput := any([]any{})
	if value, exists := data["subWheels"]; exists && value != nil {
		subWheelsInput = value
	}
	subWheels, err := subWheelConfig(subWheelsInput)
	if err != nil {
		return Config{}, err
	}
	layout := DefaultLayout()
	if rawLayout, exists := data["layout"]; exists {
		layout, err = parseLayoutValue(rawLayout)
		if err != nil {
			return Config{}, err
		}
	}
	return Config{
		PerkTuning:           perkTuning,
		SubWheels:            subWheels,
		Sequences:            sequences,
		Layout:               layout,
		Targets:              targets,
		Language:             language,
		CharacterDesign:      design,
		SpinSeconds:          spinSeconds,
		PollSeconds:          pollSeconds,
		ChannelPointsVoting:  channelPointsVoting,
		ChannelPointsPerVote: channelPointsPerVote,
		JokerChance:          jokerChance,
		JokerPointsPerVote:   jokerPointsPerVote,
		IncludeUnavailable:   includeUnavailable,
		ExcludedIDs:          excluded,
	}, nil
}

func allowedKey(key string, allowed ...string) bool {
	for _, candidate := range allowed {
		if candidate == key {
			return true
		}
	}
	return false
}

func docMap(value any) map[string]any { return doc.Map(value) }
func docArray(value any) []any        { return doc.Array(value) }

func docMapOf(value any) map[string]any {
	return docMap(value)
}

func configToMap(config Config) map[string]any {
	tuning := make(map[string]any, len(config.PerkTuning))
	for id, value := range config.PerkTuning {
		tuning[id] = map[string]any{"copies": value.Copies, "weight": value.Weight}
	}
	wheels := make([]any, 0, len(config.SubWheels))
	for _, wheel := range config.SubWheels {
		wheels = append(wheels, map[string]any{
			"id":      wheel.ID,
			"role":    string(wheel.Role),
			"name":    wheel.Name,
			"perkIds": copyStringSlice(wheel.PerkIDs),
			"copies":  wheel.Copies,
			"weight":  wheel.Weight,
		})
	}
	sequences := make(map[string]any, len(config.Sequences))
	for role, sequence := range config.Sequences {
		sequences[role] = map[string]any{
			"character":        sequence.Character,
			"fixedCharacterId": nullableString(sequence.FixedCharacterID),
			"poll":             sequence.Poll,
			"perks":            sequence.Perks,
			"perkCount":        sequence.PerkCount,
		}
	}
	targets := make(map[string]any, len(config.Targets))
	for role, target := range config.Targets {
		targets[role] = target
	}
	excluded := make([]any, 0, len(config.ExcludedIDs))
	for _, id := range config.ExcludedIDs {
		excluded = append(excluded, id)
	}
	return map[string]any{
		"language":             config.Language,
		"characterDesign":      string(config.CharacterDesign),
		"spinSeconds":          config.SpinSeconds,
		"pollSeconds":          config.PollSeconds,
		"channelPointsVoting":  config.ChannelPointsVoting,
		"channelPointsPerVote": config.ChannelPointsPerVote,
		"jokerChance":          config.JokerChance,
		"jokerPointsPerVote":   config.JokerPointsPerVote,
		"includeUnavailable":   config.IncludeUnavailable,
		"excludedIds":          excluded,
		"perkTuning":           tuning,
		"subWheels":            wheels,
		"sequences":            sequences,
		"layout": map[string]any{
			"cameraCorner":             config.Layout.CameraCorner,
			"cameraWidth":              config.Layout.CameraWidth,
			"cameraHeight":             config.Layout.CameraHeight,
			"loadoutMode":              config.Layout.LoadoutMode,
			"autoCompact":              config.Layout.AutoCompact,
			"progressStyle":            config.Layout.ProgressStyle,
			"showActive":               config.Layout.ShowActive,
			"showInfo":                 config.Layout.ShowInfo,
			"showProgress":             config.Layout.ShowProgress,
			"hideActiveDuringGameplay": config.Layout.HideActiveDuringGameplay,
		},
		"targets": targets,
	}
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableInt(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableInt64(value *int64) any {
	if value == nil {
		return nil
	}
	return *value
}

func nullableBool(value *bool) any {
	if value == nil {
		return nil
	}
	return *value
}

func poolForRole(state *State, role Role, kind string) []Entry {
	out := make([]Entry, 0)
	for _, entry := range catalogData.Entries {
		if entry.Role != string(role) || entry.Kind != kind {
			continue
		}
		if !state.Config.IncludeUnavailable && !entry.Available {
			continue
		}
		if containsString(state.Config.ExcludedIDs, entry.ID) {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func drawWithRand(state *State, kind string, now int64, wheelID *string, rng randomSource) error {
	if state.Run == nil {
		return fail("invalid", "No active widget run")
	}
	pack, err := lookupPack(state.PackID)
	if err != nil {
		return err
	}
	options := poolForRole(state, pack.Role, kind)
	filtered := make([]Entry, 0, len(options))
	for _, entry := range options {
		if containsString(state.Run.PerkIDs, entry.ID) {
			continue
		}
		filtered = append(filtered, entry)
	}
	options = filtered
	wheels := make([]SubWheel, 0)
	if kind == "perk" {
		all := subWheelsForRole(state, pack.Role)
		var inner *SubWheel
		if wheelID != nil {
			for index := range all {
				if all[index].ID == *wheelID {
					candidate := all[index]
					inner = &candidate
					break
				}
			}
		}
		insideAny := map[string]bool{}
		for _, wheel := range all {
			for _, perkID := range wheel.PerkIDs {
				insideAny[perkID] = true
			}
		}
		if inner != nil {
			hasOption := false
			for _, entry := range options {
				if containsString(inner.PerkIDs, entry.ID) {
					hasOption = true
					break
				}
			}
			if hasOption {
				restricted := make([]Entry, 0)
				for _, entry := range options {
					if containsString(inner.PerkIDs, entry.ID) {
						restricted = append(restricted, entry)
					}
				}
				options = restricted
			} else {
				wheelID = nil
				wheels = subWheelsCoveringOptions(all, options)
				options = optionsOutsideAny(options, insideAny)
			}
		} else {
			wheelID = nil
			wheels = subWheelsCoveringOptions(all, options)
			options = optionsOutsideAny(options, insideAny)
		}
	}
	if len(options) == 0 && len(wheels) == 0 {
		return fail("empty_pool", "Select more entries before starting")
	}
	poolIDs := Slots(state, options, wheels)
	weights := make([]int, len(poolIDs))
	totalWeight := 0
	for index, id := range poolIDs {
		weight := 1
		if kind == "perk" {
			weight = slotWeight(state, id)
		}
		weights[index] = weight
		totalWeight += weight
	}
	if totalWeight <= 0 {
		return fail("empty_pool", "Select more entries before starting")
	}
	ticket := rng.Intn(totalWeight)
	slot := 0
	for slot < len(weights)-1 && ticket >= weights[slot] {
		ticket -= weights[slot]
		slot++
	}
	design := CharacterDesign(DesignWheel)
	if kind != "perk" {
		design = state.Config.CharacterDesign
		if design == "" {
			design = DesignCards
		}
	}
	draw := &Draw{
		ID:        rng.UUID(),
		Kind:      kind,
		Design:    design,
		ItemID:    poolIDs[slot],
		PoolIDs:   copyStringSlice(poolIDs),
		Slot:      slot,
		StartedAt: now,
		EndsAt:    now + int64(state.Config.SpinSeconds)*1000,
	}
	if wheelID != nil {
		draw.WheelID = ptrString(*wheelID)
	}
	state.Run.Draw = draw
	if kind == "character" {
		state.Phase = PhaseCharacterSpin
	} else {
		state.Phase = PhasePerkSpin
	}
	state.NextAt = ptrInt64(draw.EndsAt)
	return nil
}

func subWheelsCoveringOptions(all []SubWheel, options []Entry) []SubWheel {
	out := make([]SubWheel, 0)
	for _, wheel := range all {
		for _, entry := range options {
			if containsString(wheel.PerkIDs, entry.ID) {
				out = append(out, wheel)
				break
			}
		}
	}
	return out
}

func optionsOutsideAny(options []Entry, insideAny map[string]bool) []Entry {
	out := make([]Entry, 0, len(options))
	for _, entry := range options {
		if !insideAny[entry.ID] {
			out = append(out, entry)
		}
	}
	return out
}

func finishRun(state *State) {
	state.Phase = PhaseComplete
	state.NextAt = nil
}

func afterCharacter(state *State, now int64, rng randomSource) error {
	run := state.Run
	if run == nil {
		return fail("invalid", "No active widget run")
	}
	pack, err := lookupPack(state.PackID)
	if err != nil {
		return err
	}
	mode := Operation(pack.Mode)
	if run.Operation != nil {
		mode = *run.Operation
	}
	if mode == OperationCharacters {
		finishRun(state)
		return nil
	}
	pollSkipped := run.Sequence != nil && !run.Sequence.Poll
	if mode == OperationPoll || !pollSkipped {
		state.Phase = PhasePollStarting
		state.NextAt = ptrInt64(now + 30000)
		return nil
	}
	if run.Sequence != nil && run.Sequence.Perks && run.PerkCount != nil && *run.PerkCount > 0 {
		return drawWithRand(state, "perk", now, nil, rng)
	}
	finishRun(state)
	return nil
}

func shuffleCards(cards []int, rng randomSource) []int {
	out := append([]int{}, cards...)
	for index := len(out) - 1; index > 0; index-- {
		swap := rng.Intn(index + 1)
		out[index], out[swap] = out[swap], out[index]
	}
	return out
}

// Start mirrors start(state, now, operation).
func Start(state *State, now int64, operation *Operation) error {
	return startWithRand(state, now, operation, defaultRandom)
}

func startWithRand(state *State, now int64, operation *Operation, rng randomSource) error {
	if state == nil {
		return fail("invalid", "Widget state is missing")
	}
	if err := Idle(state); err != nil {
		return err
	}
	normalizeState(state)
	pack, err := lookupPack(state.PackID)
	if err != nil {
		return err
	}
	role := pack.Role
	mode := Operation(pack.Mode)
	if operation != nil {
		mode = *operation
	}
	switch mode {
	case OperationChallenge, OperationCharacters, OperationPerks, OperationPoll:
	default:
		return fail("invalid", "Unknown widget operation")
	}
	sequence := state.Config.Sequences[string(role)]
	needsCharacter := mode == OperationCharacters || (mode == OperationChallenge && sequence.Character)
	requiredPerks := 0
	if mode == OperationPerks {
		requiredPerks = 1
	} else if mode == OperationChallenge && sequence.Perks {
		if sequence.Poll {
			requiredPerks = 4
		} else {
			requiredPerks = sequence.PerkCount
		}
	}
	if needsCharacter && len(poolForRole(state, role, "character")) == 0 {
		return fail("empty_pool", "Select at least one character")
	}
	if len(poolForRole(state, role, "perk")) < requiredPerks {
		return fail("empty_pool", "Select more perks for this sequence")
	}
	if mode == OperationChallenge && !sequence.Character {
		fixedEnabled := false
		if sequence.FixedCharacterID != nil {
			for _, entry := range poolForRole(state, role, "character") {
				if entry.ID == *sequence.FixedCharacterID {
					fixedEnabled = true
					break
				}
			}
		}
		if !fixedEnabled {
			return fail("empty_pool", "The fixed character must be enabled")
		}
	}
	packSuffix := string(mode)
	if mode == OperationPoll {
		packSuffix = string(PackModeChallenge)
	}
	state.PackID = "dbd-" + string(role) + "-" + packSuffix
	id := rng.UUID()
	previous := state.Loadouts[string(role)]
	var characterID *string
	if mode == OperationChallenge && !sequence.Character {
		characterID = copyStringPtr(sequence.FixedCharacterID)
	} else if needsCharacter {
		characterID = nil
	} else {
		characterID = copyStringPtr(previous.CharacterID)
	}
	perkIDs := []string{}
	if mode != OperationChallenge {
		perkIDs = copyStringSlice(previous.PerkIDs)
	}
	var perkCount *int
	if mode == OperationChallenge && !sequence.Poll {
		perkCount = ptrInt(sequence.PerkCount)
	}
	label := "DBD: Choose a card"
	if state.Config.Language == "es" {
		label = "DBD: Elige una carta"
	}
	pollTitle := label + " (" + doc.LimitRunes(id, 8) + ")"
	operationCopy := mode
	sequenceCopy := sequence
	run := &Run{
		Operation:          &operationCopy,
		Sequence:           &sequenceCopy,
		ID:                 id,
		CharacterID:        characterID,
		PerkIDs:            perkIDs,
		Draw:               nil,
		Cards:              shuffleCards([]int{0, 1, 2, 3, 4}, rng),
		Votes:              []int{0, 0, 0, 0, 0},
		ChannelPointsVotes: []int{0, 0, 0, 0, 0},
		WinningCard:        nil,
		PerkCount:          perkCount,
		PollID:             nil,
		ChoiceIDs:          []string{},
		PollTitle:          pollTitle,
		PollEndsAt:         nil,
		Error:              nil,
	}
	polls := mode == OperationPoll || (mode == OperationChallenge && sequence.Poll)
	if polls && state.Config.JokerChance > 0 {
		joker := rng.Intn(100) < state.Config.JokerChance
		run.Joker = ptrBool(joker)
	}
	state.Run = run
	if mode == OperationChallenge {
		state.Loadouts[string(role)] = Loadout{CharacterID: copyStringPtr(run.CharacterID), PerkIDs: []string{}}
	}
	if mode == OperationPerks && len(run.PerkIDs) >= 4 {
		run.PerkIDs = []string{}
		loadout := state.Loadouts[string(role)]
		loadout.PerkIDs = []string{}
		state.Loadouts[string(role)] = loadout
	}
	state.Visible = true
	if needsCharacter {
		return drawWithRand(state, "character", now, nil, rng)
	}
	if mode == OperationPerks {
		return drawWithRand(state, "perk", now, nil, rng)
	}
	return afterCharacter(state, now, rng)
}

// PollPointsPerVote returns Channel Points per extra vote for this run's poll.
func PollPointsPerVote(state *State) int {
	if state == nil {
		return 0
	}
	if state.Run != nil && state.Run.Joker != nil && *state.Run.Joker {
		return state.Config.JokerPointsPerVote
	}
	if state.Config.ChannelPointsVoting {
		return state.Config.ChannelPointsPerVote
	}
	return 0
}

// Settle mirrors the pure timed transitions in settle(state, now).
func Settle(state *State, now int64) (bool, error) {
	return settleWithRand(state, now, defaultRandom)
}

func settleWithRand(state *State, now int64, rng randomSource) (bool, error) {
	if state == nil || state.NextAt == nil || *state.NextAt > now || state.Run == nil {
		return false, nil
	}
	normalizeState(state)
	run := state.Run
	pack, err := lookupPack(state.PackID)
	if err != nil {
		return false, err
	}
	mode := Operation(pack.Mode)
	if run.Operation != nil {
		mode = *run.Operation
	}
	role := string(pack.Role)
	loadout := state.Loadouts[role]
	switch state.Phase {
	case PhaseCharacterSpin:
		if run.Draw == nil {
			return false, fail("invalid", "Widget draw is missing")
		}
		run.CharacterID = ptrString(run.Draw.ItemID)
		loadout.CharacterID = copyStringPtr(run.CharacterID)
		state.Loadouts[role] = loadout
		if mode == OperationChallenge {
			state.Phase = PhaseCharacterResult
			state.NextAt = ptrInt64(now + 3000)
		} else {
			finishRun(state)
		}
	case PhaseCharacterResult:
		if err := afterCharacter(state, now, rng); err != nil {
			return false, err
		}
	case PhasePerkSpin:
		if run.Draw == nil {
			return false, fail("invalid", "Widget draw is missing")
		}
		if strings.HasPrefix(run.Draw.ItemID, SUB_WHEEL_PREFIX) {
			state.Phase = PhasePerkResult
			state.NextAt = ptrInt64(now + 3000)
			return true, nil
		}
		run.PerkIDs = append(run.PerkIDs, run.Draw.ItemID)
		loadout.PerkIDs = copyStringSlice(run.PerkIDs)
		state.Loadouts[role] = loadout
		if mode == OperationChallenge {
			state.Phase = PhasePerkResult
			state.NextAt = ptrInt64(now + 3000)
		} else {
			finishRun(state)
		}
	case PhasePerkResult:
		if run.Draw != nil && strings.HasPrefix(run.Draw.ItemID, SUB_WHEEL_PREFIX) {
			innerID := strings.TrimPrefix(run.Draw.ItemID, SUB_WHEEL_PREFIX)
			if err := drawWithRand(state, "perk", now, &innerID, rng); err != nil {
				return false, err
			}
			return true, nil
		}
		if run.PerkCount != nil && len(run.PerkIDs) < *run.PerkCount {
			if err := drawWithRand(state, "perk", now, nil, rng); err != nil {
				return false, err
			}
			return true, nil
		}
		state.Phase = PhaseComplete
		state.NextAt = nil
	case PhaseReveal:
		noPerks := run.Sequence != nil && !run.Sequence.Perks
		zeroPerks := run.PerkCount != nil && *run.PerkCount == 0
		if mode == OperationPoll || noPerks || zeroPerks {
			finishRun(state)
			return true, nil
		}
		if err := drawWithRand(state, "perk", now, nil, rng); err != nil {
			return false, err
		}
	default:
		return false, nil
	}
	return true, nil
}

// Reveal mirrors reveal(state, votes, now).
func Reveal(state *State, votes []int, now int64) {
	revealWithRand(state, votes, now, defaultRandom)
}

func revealWithRand(state *State, votes []int, now int64, rng randomSource) {
	if state == nil || state.Run == nil || len(votes) == 0 {
		return
	}
	run := state.Run
	best := votes[0]
	for _, vote := range votes[1:] {
		if vote > best {
			best = vote
		}
	}
	tied := make([]int, 0, len(votes))
	for index, vote := range votes {
		if vote == best {
			tied = append(tied, index)
		}
	}
	winningCard := tied[rng.Intn(len(tied))]
	run.Votes = copyIntSlice(votes)
	run.WinningCard = ptrInt(winningCard)
	perkCount := 0
	if winningCard >= 0 && winningCard < len(run.Cards) {
		perkCount = run.Cards[winningCard]
	}
	run.PerkCount = ptrInt(perkCount)
	run.Error = nil
	state.Phase = PhaseReveal
	state.NextAt = ptrInt64(now + 3500)
}

func drawPublicMap(draw *Draw) any {
	if draw == nil {
		return nil
	}
	out := map[string]any{
		"id":        draw.ID,
		"kind":      draw.Kind,
		"design":    string(draw.Design),
		"itemId":    draw.ItemID,
		"poolIds":   copyStringSlice(draw.PoolIDs),
		"slot":      draw.Slot,
		"startedAt": draw.StartedAt,
		"endsAt":    draw.EndsAt,
	}
	if draw.WheelID != nil {
		out["wheelId"] = *draw.WheelID
	}
	return out
}

func runPublicMap(run *Run) any {
	if run == nil {
		return nil
	}
	out := map[string]any{
		"id":          run.ID,
		"characterId": nullableString(run.CharacterID),
		"perkIds":     copyStringSlice(run.PerkIDs),
		"draw":        drawPublicMap(run.Draw),
		"votes":       copyIntSlice(run.Votes),
		"winningCard": nullableInt(run.WinningCard),
		"perkCount":   nullableInt(run.PerkCount),
		"pollId":      nullableString(run.PollID),
		"pollTitle":   run.PollTitle,
		"pollEndsAt":  nullableInt64(run.PollEndsAt),
		"error":       nullableString(run.Error),
	}
	if run.Operation != nil {
		out["operation"] = string(*run.Operation)
	}
	if run.Sequence != nil {
		out["sequence"] = sequenceMap(*run.Sequence)
	}
	if run.Joker != nil {
		out["joker"] = *run.Joker
	}
	cards := make([]any, len(run.Cards))
	if run.WinningCard == nil {
		for index := range run.Cards {
			cards[index] = nil
		}
	} else {
		for index, card := range run.Cards {
			cards[index] = card
		}
	}
	out["cards"] = cards
	if run.ChannelPointsVotes == nil {
		out["channelPointsVotes"] = []int{0, 0, 0, 0, 0}
	} else {
		out["channelPointsVotes"] = copyIntSlice(run.ChannelPointsVotes)
	}
	return out
}

func sequenceMap(sequence Sequence) map[string]any {
	return map[string]any{
		"character":        sequence.Character,
		"fixedCharacterId": nullableString(sequence.FixedCharacterID),
		"poll":             sequence.Poll,
		"perks":            sequence.Perks,
		"perkCount":        sequence.PerkCount,
	}
}

// PublicState mirrors publicState(state): hides unrevealed card values,
// preserves the legacy OBS spin phase names beside resultPhase, and
// normalizes legacy documents.
func PublicState(state *State) map[string]any {
	if state == nil {
		return map[string]any{}
	}
	normalizeState(state)
	resultPhase := ""
	phase := string(state.Phase)
	switch state.Phase {
	case PhaseCharacterResult:
		resultPhase = string(PhaseCharacterResult)
		phase = string(PhaseCharacterSpin)
	case PhasePerkResult:
		resultPhase = string(PhasePerkResult)
		phase = string(PhasePerkSpin)
	}
	wins := make(map[string]int, len(state.Wins))
	for role, count := range state.Wins {
		wins[role] = count
	}
	loadouts := make(map[string]any, len(state.Loadouts))
	for role, loadout := range state.Loadouts {
		loadouts[role] = map[string]any{
			"characterId": nullableString(loadout.CharacterID),
			"perkIds":     copyStringSlice(loadout.PerkIDs),
		}
	}
	out := map[string]any{
		"packId":   state.PackID,
		"config":   configToMap(state.Config),
		"visible":  state.Visible,
		"phase":    phase,
		"run":      runPublicMap(state.Run),
		"nextAt":   nullableInt64(state.NextAt),
		"wins":     wins,
		"loadouts": loadouts,
	}
	if resultPhase != "" {
		out["resultPhase"] = resultPhase
	}
	return out
}

func docArrayOf(value any) []any {
	return doc.Array(value)
}
