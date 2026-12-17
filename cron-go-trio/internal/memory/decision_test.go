package memory

import (
	"slices"
	"testing"
)

func TestDecisionEvidenceIsSanitizedAfterValidation(t *testing.T) {
	// stream_summary_schema.ts allows longer evidence arrays, then
	// normalizeAction keeps the first eight nonempty strings. Highlights
	// have a schema limit on the original array instead.
	const items = `[" "," café ","🎬","三","4","5","6","7","8","9"]`
	const prefix = `{"summary":{"headline":"H","recap":"R","highlights":`
	got, err := parseDecision(prefix+`[]},"actions":[{"action":"noop","evidence":`+items+`}]}`, "", 1)
	if err != nil || len(got.actions) != 1 {
		t.Fatal(got, err)
	}
	if evidence := got.actions[0]["evidence"].([]string); !slices.Equal(evidence, []string{"café", "🎬", "三", "4", "5", "6", "7", "8"}) {
		t.Fatal(evidence)
	}
	if _, err := parseDecision(prefix+items+`},"actions":[]}`, "", 1); err == nil {
		t.Fatal("overlong highlights passed schema validation")
	}
	if _, err := parseDecision(prefix+`[]},"actions":[{"action":"noop","evidence":["1","2","3","4","5","6","7","8",9]}]}`, "", 1); err == nil {
		t.Fatal("invalid evidence past the sanitizer limit passed schema validation")
	}
}
