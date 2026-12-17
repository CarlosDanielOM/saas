package moderation

import (
	"encoding/json"
	"strings"
	"testing"
)

func variationMatches(entry GeneratedVariation, text string, allowSpaces bool, mode VariationMode) bool {
	rule := ModerationRule{
		Variations: &ModerationVariations{Mode: mode, Entries: []GeneratedVariation{entry}, AllowSpaces: BoolPtr(allowSpaces)},
	}
	patterns, err := RulePatterns(rule)
	if err != nil {
		return false
	}
	return len(FindBlacklistMatches(text, nil, patterns)) > 0
}

func TestBuildVariationAndCommonSpacing(t *testing.T) {
	entry, err := BuildVariation("Rinn", []any{"rin"})
	if err != nil {
		t.Fatalf("BuildVariation: %v", err)
	}
	if entry.Term != "rinn" || entry.Version != VariationVersion || entry.Pattern.Boundary != BoundaryWholeWord || !entry.Pattern.IgnoreCase {
		t.Fatalf("entry = %+v", entry)
	}
	for _, text := range []string{"Rin", "Riiin", "Rinnnn", "🎉 Rinn!"} {
		if !variationMatches(entry, text, false, VariationCommon) {
			t.Fatalf("common match failed for %q", text)
		}
	}
	for _, text := range []string{"bring", "string", "árinn", "水Rinn"} {
		if variationMatches(entry, text, false, VariationCommon) {
			t.Fatalf("common false positive for %q", text)
		}
	}
	cafe, err := BuildVariation("café", nil)
	if err != nil {
		t.Fatalf("cafe: %v", err)
	}
	if !variationMatches(cafe, "CAAAFE", false, VariationCommon) {
		t.Fatal("accent-folded common variation did not match repeated letters")
	}
	phrase, err := BuildVariation("bad word", nil)
	if err != nil {
		t.Fatalf("phrase: %v", err)
	}
	if !variationMatches(phrase, "baaadd   wooord", false, VariationCommon) {
		t.Fatal("phrase variation did not match whitespace")
	}
	dot, err := BuildVariation("a.b", nil)
	if err != nil {
		t.Fatalf("dot: %v", err)
	}
	if !variationMatches(dot, "a.b", false, VariationCommon) || variationMatches(dot, "axb", false, VariationCommon) {
		t.Fatal("literal punctuation was not escaped")
	}
	short, err := BuildVariation("aa", nil)
	if err != nil {
		t.Fatalf("short: %v", err)
	}
	if variationMatches(short, "a", false, VariationCommon) {
		t.Fatal("short term expanded")
	}
	if _, err := BuildVariation("fuck", []any{".*"}); err == nil {
		t.Fatal("expected far spelling error")
	}
	if _, err := BuildVariation("fuck", []any{"unrelated"}); err == nil {
		t.Fatal("expected far spelling error")
	}
	if _, err := BuildVariation("ab", []any{"ac"}); err == nil {
		t.Fatal("expected short spelling error")
	}
	if _, err := BuildVariation("fuck", make([]any, 9)); err == nil {
		t.Fatal("expected too many suggestions error")
	}
	if _, err := BuildVariation("fuck", []any{42}); err == nil {
		t.Fatal("expected non-string spelling error")
	}
}

func TestBroadVariationsSymbolsSpacingAndOverrides(t *testing.T) {
	entry, err := BuildVariation("rinn", []any{"rin", "r1nn", "r!nn"})
	if err != nil {
		t.Fatalf("BuildVariation: %v", err)
	}
	for _, text := range []string{"r¡nn", "r|nn", "r1!¡|nn"} {
		if !variationMatches(entry, text, false, VariationBroad) {
			t.Fatalf("broad false negative for %q", text)
		}
	}
	for _, text := range []string{"bring", "string", "spring", "r | next", "ár¡nn", "r|nning"} {
		if variationMatches(entry, text, true, VariationBroad) {
			t.Fatalf("broad false positive for %q", text)
		}
	}
	for _, text := range []string{"R ¡ N N", "R | N N", "r 1 ! ¡ | n n"} {
		if !variationMatches(entry, text, true, VariationBroad) {
			t.Fatalf("broad spaces false negative for %q", text)
		}
	}
	commonEntry, err := BuildVariation("rinn", []any{"rin", "r1n", "r!n"})
	if err != nil {
		t.Fatalf("common entry: %v", err)
	}
	for _, mode := range []VariationMode{VariationCommon, VariationBroad} {
		patterns, err := RulePatterns(ModerationRule{Variations: &ModerationVariations{Mode: mode, Entries: []GeneratedVariation{commonEntry}, AllowSpaces: BoolPtr(false)}})
		if err != nil {
			t.Fatalf("spaces off patterns mode %s: %v", mode, err)
		}
		for _, text := range []string{"R I N", "r 1 n", "r ! n", "r i n n", "rr ii n n", "r  i   n", "r\ti\tn"} {
			if len(FindBlacklistMatches(text, nil, patterns)) != 0 {
				t.Fatalf("spaces off matched %q in mode %s", text, mode)
			}
		}
		patterns, err = RulePatterns(ModerationRule{Variations: &ModerationVariations{Mode: mode, Entries: []GeneratedVariation{commonEntry}, AllowSpaces: BoolPtr(true)}})
		if err != nil {
			t.Fatalf("spaces on patterns mode %s: %v", mode, err)
		}
		for _, text := range []string{"R I N", "r 1 n", "r ! n", "r i n n", "rr ii n n", "r  i   n", "r\ti\tn"} {
			if len(FindBlacklistMatches(text, nil, patterns)) == 0 {
				t.Fatalf("spaces on failed %q in mode %s", text, mode)
			}
		}
		if mode == VariationCommon && len(FindBlacklistMatches("r¡nn", nil, patterns)) != 0 {
			t.Fatal("common mode received broad symbol families")
		}
		for _, text := range []string{"bring", "string", "ár i n", "r i ng", "water in", "r i next"} {
			if len(FindBlacklistMatches(text, nil, patterns)) != 0 {
				t.Fatalf("spaces on false positive %q in mode %s", text, mode)
			}
		}
		match := FindBlacklistMatches("🎉 R I N!", nil, patterns)
		if len(match) != 1 || match[0].Text != "R I N" || "🎉 R I N!"[match[0].Start:match[0].End] != "R I N" {
			t.Fatalf("spaced multibyte match = %+v", match)
		}
	}
	phrases, _ := BuildVariation("bad word", nil)
	phraseSpaced, err := WithVariationSpacing(phrases, true, VariationCommon)
	if err != nil {
		t.Fatalf("phrase spacing: %v", err)
	}
	if len(FindBlacklistMatches("b a d   w o r d", nil, []ModerationPattern{phraseSpaced.Pattern})) == 0 ||
		len(FindBlacklistMatches("badword", nil, []ModerationPattern{phraseSpaced.Pattern})) != 0 {
		t.Fatal("phrase spacing compiled wrongly")
	}
	reversed, err := WithVariationSpacing(phraseSpaced, false, VariationCommon)
	if err != nil {
		t.Fatalf("reversed spacing: %v", err)
	}
	if reversed.Pattern.Source != phrases.Pattern.Source {
		t.Fatal("spacing compilation was not reversible")
	}
	reused, err := WithVariationSpacing(phraseSpaced, true, VariationCommon)
	if err != nil {
		t.Fatalf("reused spacing: %v", err)
	}
	if reused.Pattern.Source != phraseSpaced.Pattern.Source {
		t.Fatal("compiled spacing was not reused")
	}
	overrides, err := VariationOverrides([]any{map[string]any{"term": "Rinn", "source": "rinn|rynn"}}, []string{"rinn", "fuck"}, VariationBroad)
	if err != nil {
		t.Fatalf("overrides: %v", err)
	}
	custom, err := RulePatterns(ModerationRule{Variations: &ModerationVariations{Mode: VariationBroad, Entries: []GeneratedVariation{commonEntry}, Overrides: overrides}})
	if err != nil {
		t.Fatalf("custom patterns: %v", err)
	}
	if len(FindBlacklistMatches("RYNN", nil, custom)) == 0 || len(FindBlacklistMatches("rin", nil, custom)) != 0 {
		t.Fatal("override did not replace generated matching")
	}
	for _, source := range []string{"(", ".*", "(?=rinn)rinn", `(rinn)\1`, strings.Repeat("x", 16001)} {
		if _, err := VariationOverrides([]any{map[string]any{"term": "rinn", "source": source}}, []string{"rinn"}, VariationCommon); err == nil {
			t.Fatalf("expected invalid override for %q", source)
		}
	}
	if _, err := VariationOverrides([]any{map[string]any{"term": "other", "source": "other"}}, []string{"rinn"}, VariationBroad); err == nil {
		t.Fatal("foreign override accepted")
	}
	if _, err := VariationOverrides([]any{map[string]any{"term": "rinn", "source": "rinn"}, map[string]any{"term": "Rinn", "source": "rin"}}, []string{"rinn"}, VariationBroad); err == nil {
		t.Fatal("duplicate override accepted")
	}
	if _, err := VariationOverrides([]any{map[string]any{"term": "rinn", "source": "rinn"}}, []string{"rinn"}, VariationOff); err == nil {
		t.Fatal("override in off mode accepted")
	}
}

func TestVariationListsModesPatternsAndRequestShape(t *testing.T) {
	if mode, err := VariationModeValue(nil); err != nil || mode != VariationOff {
		t.Fatalf("nil mode = %v %v", mode, err)
	}
	if _, err := VariationModeValue(map[string]any{"mode": "wildcards"}); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if _, err := VariationTerms(make([]any, 201)); err == nil {
		t.Fatal("201 terms accepted")
	}
	normalized, err := VariationTerms([]any{" Rinn ", "rinn", "fuck"})
	if err != nil || len(normalized) != 2 || normalized[0] != "rinn" || normalized[1] != "fuck" {
		t.Fatalf("VariationTerms = %v, %v", normalized, err)
	}
	if _, err := VariationAllowSpaces("true"); err == nil {
		t.Fatal("string allowSpaces accepted")
	}
	if got, err := VariationAllowSpaces(true); err != nil || !got {
		t.Fatalf("allowSpaces true = %v, %v", got, err)
	}
	entries := make([]GeneratedVariation, 0, 200)
	for i := 0; i < 200; i++ {
		entry, buildErr := BuildVariation("word"+string(rune('a'+i%26))+strings.Repeat("x", i%3), nil)
		if buildErr != nil {
			// Fall back to simple unique words if the synthetic term collided.
			entry, buildErr = BuildVariation("word"+itoaTest(i), nil)
			if buildErr != nil {
				t.Fatalf("build variation %d: %v", i, buildErr)
			}
		}
		entries = append(entries, entry)
	}
	patterns, err := RulePatterns(ModerationRule{Variations: &ModerationVariations{Mode: VariationCommon, Entries: entries}})
	if err != nil {
		t.Fatalf("200 terms patterns: %v", err)
	}
	if len(patterns) != 1 {
		t.Fatalf("200 terms produced %d patterns", len(patterns))
	}
	offPatterns, err := RulePatterns(ModerationRule{Variations: &ModerationVariations{Mode: VariationOff, Entries: entries}})
	if err != nil {
		t.Fatalf("off mode patterns: %v", err)
	}
	if len(offPatterns) != 0 {
		t.Fatal("off mode should emit no generated pattern")
	}
	request := MuseVariationRequest([]string{"fuck", "rinn"})
	if request["model"] != VariationModel {
		t.Fatalf("model = %v", request["model"])
	}
	responseFormat := request["response_format"].(map[string]any)
	if responseFormat["type"] != "json_schema" {
		t.Fatalf("response_format = %#v", responseFormat)
	}
	messages := request["messages"].([]any)
	var user map[string]any
	if err := json.Unmarshal([]byte(messages[1].(map[string]any)["content"].(string)), &user); err != nil {
		t.Fatalf("decode user content: %v", err)
	}
	if len(user["terms"].([]any)) != 2 {
		t.Fatalf("terms = %#v", user)
	}
	if err := ValidateVariations(entries[:1], false, VariationCommon); err != nil {
		t.Fatalf("valid variation failed validation: %v", err)
	}
	longTerm := strings.Repeat("il", 50)
	longVariants := make([]any, 0, 8)
	for i := 1; i <= 8; i++ {
		longVariants = append(longVariants, longTerm[:99]+itoaTest(i))
	}
	longEntry, err := BuildVariation(longTerm, longVariants)
	if err != nil {
		t.Fatalf("long term: %v", err)
	}
	spacedLong, err := WithVariationSpacing(longEntry, true, VariationBroad)
	if err != nil {
		t.Fatalf("long pattern: %v", err)
	}
	if RuneCount(spacedLong.Pattern.Source) > MaxVariationSource {
		t.Fatalf("long pattern too big: %d", RuneCount(spacedLong.Pattern.Source))
	}
	if _, err := VariationOverrides([]any{map[string]any{"term": longTerm, "source": spacedLong.Pattern.Source}}, []string{longTerm}, VariationBroad); err != nil {
		t.Fatalf("long override rejected: %v", err)
	}
	// A broad spaced term with two-letter base must not be treated as symbols.
	shortEntry, err := BuildVariation("ab", nil)
	if err != nil {
		t.Fatalf("short build: %v", err)
	}
	if variationMatches(shortEntry, "@8", false, VariationBroad) {
		t.Fatal("short term received symbol families")
	}
}

func oversizedVariationEntry() GeneratedVariation {
	base := []rune(strings.Repeat("il", 80))
	spellings := make([]string, 0, 10)
	for k := 1; k <= 10; k++ {
		text := append([]rune(nil), base...)
		text[k*5] = 'a'
		spellings = append(spellings, string(text))
	}
	return GeneratedVariation{
		Term:      "rinn",
		Spellings: spellings,
		Pattern: ModerationPattern{
			ID:         "auto-test",
			Source:     "(?:rinn)",
			Boundary:   BoundaryWholeWord,
			IgnoreCase: true,
		},
		Version: VariationVersion,
	}
}

func TestOversizedVariationCompilationErrorsPropagate(t *testing.T) {
	entry := oversizedVariationEntry()
	if _, err := WithVariationSpacing(entry, true, VariationBroad); err == nil || err.Error() != "Generated pattern is too long" {
		t.Fatalf("oversized compile error = %v", err)
	}
	rule := ModerationRule{Variations: &ModerationVariations{
		Mode:        VariationBroad,
		AllowSpaces: BoolPtr(true),
		Entries:     []GeneratedVariation{entry},
	}}
	if _, err := CompileRuleVariations(rule); err == nil || err.Error() != "Generated pattern is too long" {
		t.Fatalf("CompileRuleVariations oversized error = %v", err)
	}
	if _, err := RulePatterns(rule); err == nil || err.Error() != "Generated pattern is too long" {
		t.Fatalf("RulePatterns oversized error = %v", err)
	}
	if err := ValidateVariations([]GeneratedVariation{entry}, true, VariationBroad); err == nil || err.Error() != "Generated pattern is too long" {
		t.Fatalf("ValidateVariations oversized error = %v", err)
	}
}

func itoaTest(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
