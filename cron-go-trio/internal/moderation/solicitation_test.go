package moderation

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestSolicitationQuestions(t *testing.T) {
	standard := []string{"spam", "ads", "self_promotion", "profanity", "insults"}
	for _, model := range []string{ClassifierModel, SemanticModel} {
		d := decision("first_message")
		d["messageText"] = "Best viewers with demo .net"
		semantic := d["rule"].(bson.M)["semantic"].(bson.M)
		semantic["broadcasterInvitation"] = true
		questions := func(categories []string) bson.D {
			semantic["categories"] = categories
			body, _, err := semanticRequest(d, model, "")
			if err != nil {
				t.Fatal(err)
			}
			return body["questions"].(bson.D)
		}
		before := questions(standard)
		solo := questions([]string{solicitation})
		combined := questions(append([]string{solicitation}, standard...))
		if len(solo) != 2 || solo[0].Key != solicitation || solo[1].Key != "solicitation_unsafe" ||
			!strings.Contains(doc.String(solo, "solicitation_unsafe.criteria.true"), "sexting") ||
			!reflect.DeepEqual(combined, append(before, solo...)) {
			t.Fatal("questions leaked across groups", model)
		}
	}
}

func TestIndependentSolicitationGuards(t *testing.T) {
	for _, tc := range []struct {
		name                                    string
		spam, overall, sexual, check, threshold float64
		verdict                                 string
		top, safe                               float64
	}{
		{"raid", .91, .19, 0, 0, 85, "uncertain", .91, .81},
		{"chat", .73, .49, .87, .43, 85, "violation", .87, .57},
		{"custom bar", .73, .49, .87, .43, 90, "uncertain", .87, .57},
		{"other group cannot confirm", .01, 1, .99, .29, 85, "uncertain", .99, .71},
		{"reverse cannot confirm", .99, .29, .01, 1, 85, "uncertain", .99, .71},
		{"passing lower solicitation", .99, .02, .85, .30, 85, "violation", .85, .70},
		{"passing lower spam", .9, .45, .99, .29, 85, "violation", .9, .55},
		{"both pass", .95, .35, .97, .60, 85, "violation", .97, .4},
		{"equal scores", .96, .4, .96, .8, 85, "violation", .96, .6},
		{"safety tie", 0, 0, .5, .5, 50, "uncertain", .5, .5},
		{"contradiction above allow", .88, .05, .86, .25, 85, "uncertain", .86, .75},
		{"uncertain above allow", .82, .1, .7, .5, 85, "uncertain", .7, .5},
		{"safe", .01, 0, .05, .01, 85, "allow", .05, .99},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := solicitationResponse(tc.spam, tc.overall, tc.sexual, tc.check)
			got := ParseResponse(raw, []string{solicitation, "spam"}, tc.threshold)
			if got.Verdict != tc.verdict || doc.Float(got.Scores, "violation") != tc.top || math.Abs(doc.Float(got.Scores, "safe")-tc.safe) > 1e-8 ||
				doc.Float(got.Scores, "standard_safe") != 1-tc.overall || doc.Float(got.Scores, "solicitation_safe") != 1-tc.check || got.InputTokens != 2000 || got.Cost != .001 {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func solicitationResponse(spam, overall, sexual, check float64) bson.M {
	answers := bson.M{}
	for k, v := range map[string]float64{"spam": spam, "unsafe": overall, solicitation: sexual, "solicitation_unsafe": check} {
		answers[k] = bson.M{"type": "noul", "noul": v}
	}
	return bson.M{"answers": answers, "usage": bson.M{"input_tokens": 2000, "cost": .001}}
}

func TestSolicitationAnswerValidation(t *testing.T) {
	d := decision("first_message")
	d["rule"].(bson.M)["semantic"].(bson.M)["categories"] = bson.A{}
	if _, _, err := semanticRequest(d, ClassifierModel, ""); err != errInvalidPolicy {
		t.Fatal("empty category set reached provider")
	}

	for _, key := range []string{"spam", "unsafe", solicitation, "solicitation_unsafe"} {
		for _, bad := range []any{nil, "1", 1.01, -.1} {
			raw := solicitationResponse(1, 1, 1, 1)
			raw["answers"].(bson.M)[key].(bson.M)["noul"] = bad
			got := ParseResponse(raw, []string{"spam", solicitation}, 85)
			if got.Status != "invalid_response" || got.Scores != nil || got.Verdict != "uncertain" {
				t.Fatal(key, bad, got)
			}
		}
	}
	raw := solicitationResponse(0, 0, .87, .43)
	if got := ParseResponse(raw, []string{"spam"}, 85); got.Verdict != "allow" || len(got.Scores) != 3 {
		t.Fatal(got)
	}
	delete(raw["answers"].(bson.M), "unsafe")
	if got := ParseResponse(raw, []string{solicitation}, 85); got.Verdict != "violation" || len(got.Scores) != 4 {
		t.Fatal(got)
	}
}
