package widgets

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestSavePollUpdateIncrementsRevision(t *testing.T) {
	patch := map[string]any{
		"state.phase":      "polling",
		"state.run.error":  nil,
		"state.run.pollId": "poll-ñ😀",
	}
	update := savePollUpdate(patch)
	if len(update) != 2 {
		t.Fatalf("update operators = %#v", update)
	}
	set, ok := update["$set"].(map[string]any)
	if !ok || len(set) != len(patch) || set["state.phase"] != "polling" ||
		set["state.run.error"] != nil || set["state.run.pollId"] != "poll-ñ😀" {
		t.Fatalf("$set = %#v", update["$set"])
	}
	if _, hasRevision := set["revision"]; hasRevision {
		t.Fatalf("$set unexpectedly overwrites revision: %#v", set)
	}
	inc, ok := update["$inc"].(bson.M)
	if !ok || len(inc) != 1 || inc["revision"] != 1 {
		t.Fatalf("$inc = %#v, want revision increment", update["$inc"])
	}
}
