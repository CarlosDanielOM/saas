package widgets

import (
	_ "embed"
	"encoding/json"
)

//go:embed dbd.json
var dbdJSON []byte

// Role is a Dead by Daylight side.
type Role string

const (
	RoleKiller   Role = "killer"
	RoleSurvivor Role = "survivor"
)

// Operation is a widget run/action operation.
type Operation string

const (
	OperationChallenge  Operation = "challenge"
	OperationCharacters Operation = "characters"
	OperationPerks      Operation = "perks"
	OperationPoll       Operation = "poll"
)

// PackMode is the default operation of a widget pack.
type PackMode string

const (
	PackModeChallenge  PackMode = "challenge"
	PackModeCharacters PackMode = "characters"
	PackModePerks      PackMode = "perks"
)

// CharacterDesign selects the character roulette presentation.
type CharacterDesign string

const (
	DesignCards       CharacterDesign = "cards"
	DesignReel        CharacterDesign = "reel"
	DesignWheel       CharacterDesign = "wheel"
	DesignElimination CharacterDesign = "elimination"
)

// Entry is one catalog character or perk.
type Entry struct {
	ID        string `json:"id" bson:"id"`
	English   string `json:"english" bson:"english"`
	Spanish   string `json:"spanish" bson:"spanish"`
	ImageURL  string `json:"image_url" bson:"image_url"`
	Role      string `json:"role" bson:"role"`
	Kind      string `json:"kind" bson:"kind"`
	Available bool   `json:"available" bson:"available"`
}

// Pack is one legacy-compatible widget pack ID.
type Pack struct {
	ID   string   `json:"id" bson:"id"`
	Game string   `json:"game" bson:"game"`
	Role Role     `json:"role" bson:"role"`
	Mode PackMode `json:"mode" bson:"mode"`
}

// WidgetSummary is one catalog widget entry.
type WidgetSummary struct {
	ID    string   `json:"id"`
	Game  string   `json:"game"`
	Roles []string `json:"roles,omitempty"`
}

// CatalogData mirrors widgets/catalog.ts catalog: packs, entries and widgets
// plus researchedAt from dbd.json.
type CatalogData struct {
	Widgets      []WidgetSummary `json:"widgets"`
	Packs        []Pack          `json:"packs"`
	Entries      []Entry         `json:"entries"`
	ResearchedAt string          `json:"researchedAt"`
}

type dbdFile struct {
	ResearchedAt string  `json:"researched_at"`
	Entries      []Entry `json:"entries"`
}

var catalogData = loadCatalog()

func loadCatalog() CatalogData {
	var file dbdFile
	if err := json.Unmarshal(dbdJSON, &file); err != nil {
		panic("widgets: invalid embedded dbd.json: " + err.Error())
	}
	roles := []Role{RoleKiller, RoleSurvivor}
	modes := []PackMode{PackModeChallenge, PackModeCharacters, PackModePerks}
	packs := make([]Pack, 0, len(roles)*len(modes))
	for _, role := range roles {
		for _, mode := range modes {
			packs = append(packs, Pack{
				ID:   "dbd-" + string(role) + "-" + string(mode),
				Game: "Dead by Daylight",
				Role: role,
				Mode: mode,
			})
		}
	}
	return CatalogData{
		Widgets: []WidgetSummary{
			{ID: "dbd-challenge", Game: "Dead by Daylight", Roles: []string{"killer", "survivor"}},
			{ID: "duel", Game: "Chat duel"},
		},
		Packs:        packs,
		Entries:      file.Entries,
		ResearchedAt: file.ResearchedAt,
	}
}

// Catalog returns the read-only widget catalog. Callers must not mutate the
// returned slices or elements.
func Catalog() CatalogData {
	return catalogData
}

func lookupPack(id string) (Pack, error) {
	for _, candidate := range catalogData.Packs {
		if candidate.ID == id {
			return candidate, nil
		}
	}
	return Pack{}, fail("invalid", "Unknown widget pack")
}

// LookupPack returns the pack metadata for id or a WidgetError.
func LookupPack(id string) (Pack, error) {
	return lookupPack(id)
}

func catalogEntry(id string) (Entry, bool) {
	for _, entry := range catalogData.Entries {
		if entry.ID == id {
			return entry, true
		}
	}
	return Entry{}, false
}

func catalogEntryForRole(id string, role Role, kind string) bool {
	for _, entry := range catalogData.Entries {
		if entry.ID == id && entry.Role == string(role) && entry.Kind == kind {
			return true
		}
	}
	return false
}

func catalogPerk(id string) bool {
	for _, entry := range catalogData.Entries {
		if entry.ID == id && entry.Kind == "perk" {
			return true
		}
	}
	return false
}
