// Package widgets advances durable DBD challenge draws and applies widget events.
// The stored state is mixed BSON shared with the API. Keep unmodified fields
// (including unknown extensions) intact when committing a transition.
package widgets

import (
	"crypto/rand"
	"errors"
	"math/big"
	"strings"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type choose func(int) int

func random(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic(err)
	}
	return int(v.Int64())
}

func initial() bson.M {
	sequence := func() bson.M {
		return bson.M{"character": true, "fixedCharacterId": nil, "poll": true, "perks": true, "perkCount": 4}
	}
	loadout := func() bson.M { return bson.M{"characterId": nil, "perkIds": bson.A{}} }
	return bson.M{
		"packId": "dbd-killer-challenge", "phase": "idle", "visible": false, "run": nil, "nextAt": nil,
		"wins": bson.M{"killer": 0, "survivor": 0}, "loadouts": bson.M{"killer": loadout(), "survivor": loadout()},
		"config": bson.M{
			"language": "en", "characterDesign": "cards", "spinSeconds": 4, "pollSeconds": 30,
			"channelPointsVoting": false, "channelPointsPerVote": 100, "jokerChance": 0, "jokerPointsPerVote": 100,
			"includeUnavailable": false, "excludedIds": bson.A{}, "perkTuning": bson.M{}, "subWheels": bson.A{},
			"targets": bson.M{"killer": 3, "survivor": 4}, "sequences": bson.M{"killer": sequence(), "survivor": sequence()},
			"layout": bson.M{"cameraCorner": "bottom-right", "cameraWidth": 512, "cameraHeight": 288, "loadoutMode": "detailed", "autoCompact": true, "progressStyle": "badges", "showActive": true, "showInfo": true, "showProgress": true, "hideActiveDuringGameplay": true},
		},
	}
}

func pack(state bson.M) (string, string, error) {
	parts := strings.Split(doc.String(state, "packId"), "-")
	if len(parts) != 3 || parts[0] != "dbd" || perks[parts[1]] == nil || (parts[2] != "challenge" && parts[2] != "characters" && parts[2] != "perks") {
		return "", "", errors.New("Unknown widget pack")
	}
	mode := doc.String(state, "run.operation")
	if mode == "" {
		mode = parts[2]
	}
	return parts[1], mode, nil
}

func normalize(state bson.M) error {
	if state == nil {
		return errors.New("missing widget state")
	}
	defaults := initial()
	cfg := doc.Map(defaults, "config")
	for k, v := range doc.Map(state, "config") {
		if v == nil {
			switch k {
			case "sequences", "layout", "targets", "perkTuning", "subWheels":
				continue
			}
		}
		cfg[k] = v
	}
	state["config"] = cfg
	if state["wins"] == nil {
		state["wins"] = defaults["wins"]
	}
	if state["loadouts"] == nil {
		state["loadouts"] = defaults["loadouts"]
		if run := doc.Map(state, "run"); run != nil {
			role, _, err := pack(state)
			if err != nil {
				return err
			}
			doc.Map(state, "loadouts")[role] = bson.M{"characterId": run["characterId"], "perkIds": doc.Clone(run["perkIds"])}
		}
	}
	return nil
}

func phase(state bson.M, name string, next any) { state["phase"], state["nextAt"] = name, next }

// settle runs one timed transition. The caller must win the revision CAS
// before launching a newly requested poll.
func settle(state bson.M, now float64, pick choose) (bool, error) {
	run := doc.Map(state, "run")
	if run == nil || state["nextAt"] == nil || doc.Float(state, "nextAt") > now {
		return false, nil
	}
	role, mode, err := pack(state)
	if err != nil {
		return false, err
	}
	loadout := doc.Map(state, "loadouts", role)
	if loadout == nil {
		return false, errors.New("missing widget loadout")
	}
	item := doc.String(run, "draw.itemId")
	wheel, sub := strings.CutPrefix(item, "wheel:")
	result := func(name string) {
		if mode == "challenge" {
			phase(state, name, now+3000)
		} else {
			phase(state, "complete", nil)
		}
	}
	switch state["phase"] {
	case "character-spin":
		run["characterId"], loadout["characterId"] = item, item
		result("character-result")
	case "character-result":
		switch {
		case mode == "characters":
			phase(state, "complete", nil)
		case mode == "poll" || doc.Get(run, "sequence.poll") != false:
			phase(state, "poll-starting", now+30000)
		case doc.Bool(run, "sequence.perks") && doc.Int(run, "perkCount") > 0:
			err = draw(state, role, "", now, pick)
		default:
			phase(state, "complete", nil)
		}
	case "perk-spin":
		if sub {
			phase(state, "perk-result", now+3000)
		} else {
			ids := append(doc.Array(run, "perkIds"), item)
			run["perkIds"], loadout["perkIds"] = ids, append([]any{}, ids...)
			result("perk-result")
		}
	case "perk-result":
		switch {
		case sub:
			err = draw(state, role, wheel, now, pick)
		case int64(len(doc.Array(run, "perkIds"))) < doc.Int(run, "perkCount"):
			err = draw(state, role, "", now, pick)
		default:
			phase(state, "complete", nil)
		}
	case "reveal":
		if mode == "poll" || doc.Get(run, "sequence.perks") == false || (run["perkCount"] != nil && doc.Int(run, "perkCount") == 0) {
			phase(state, "complete", nil)
		} else {
			err = draw(state, role, "", now, pick)
		}
	default:
		return false, nil
	}
	return err == nil, err
}
