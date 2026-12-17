package moderation

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"dimacron/internal/wire"
)

const (
	BoundaryWholeWord = "whole_word"
	BoundaryAnywhere  = "anywhere"
)

type compiledPattern struct {
	re        *regexp.Regexp
	wholeWord bool
}

var (
	patternCacheMu sync.Mutex
	patternCache   = map[string]*compiledPattern{}
)

func compileRawPattern(source string, ignoreCase bool) (*regexp.Regexp, error) {
	expr := source
	if ignoreCase {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

func compileModerationPattern(pattern ModerationPattern) (*compiledPattern, error) {
	key := pattern.ID + "\x00" + pattern.Source + "\x00" + pattern.Boundary + "\x00" + strconv.FormatBool(pattern.IgnoreCase)
	patternCacheMu.Lock()
	if cached := patternCache[key]; cached != nil {
		patternCacheMu.Unlock()
		return cached, nil
	}
	patternCacheMu.Unlock()

	source := pattern.Source
	wholeWord := pattern.Boundary == BoundaryWholeWord
	if wholeWord {
		source = `(^|[^\p{L}\p{N}])` + `(` + pattern.Source + `)` + `([^\p{L}\p{N}]|$)`
	}
	expr := source
	if pattern.IgnoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, err
	}
	compiled := &compiledPattern{re: re, wholeWord: wholeWord}

	patternCacheMu.Lock()
	if len(patternCache) >= 1000 {
		patternCache = make(map[string]*compiledPattern)
	}
	patternCache[key] = compiled
	patternCacheMu.Unlock()
	return compiled, nil
}

func (c *compiledPattern) find(text string) (string, int, int, bool) {
	if c == nil || c.re == nil {
		return "", 0, 0, false
	}
	if c.wholeWord {
		loc := c.re.FindStringSubmatchIndex(text)
		if loc == nil || len(loc) < 6 {
			return "", 0, 0, false
		}
		start, end := loc[4], loc[5]
		if start < 0 || end < 0 {
			return "", 0, 0, false
		}
		matched := text[start:end]
		if matched == "" {
			return "", 0, 0, false
		}
		return matched, start, end, true
	}
	loc := c.re.FindStringIndex(text)
	if loc == nil {
		return "", 0, 0, false
	}
	matched := text[loc[0]:loc[1]]
	if matched == "" {
		return "", 0, 0, false
	}
	return matched, loc[0], loc[1], true
}

func isPatternID(value string) bool {
	if len(value) < 1 || len(value) > 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func mapField(input map[string]any, key string) (any, bool) {
	if input == nil {
		return nil, false
	}
	value, exists := input[key]
	return value, exists
}

// ParseAdvancedRule validates the user patterns and contextual policy fields
// of a moderation rule.
func ParseAdvancedRule(input map[string]any) ([]ModerationPattern, SemanticPolicy, error) {
	patternsValue, hasPatterns := mapField(input, "patterns")
	var rawPatterns []any
	if hasPatterns {
		if rawPatterns = arrayValue(patternsValue); rawPatterns == nil {
			return nil, SemanticPolicy{}, errors.New("Patterns must be a list")
		}
	}
	if len(rawPatterns) > 10 {
		return nil, SemanticPolicy{}, errors.New("A rule can have at most 10 regex patterns")
	}
	ids := make(map[string]struct{}, len(rawPatterns))
	patterns := make([]ModerationPattern, 0, len(rawPatterns))
	for _, raw := range rawPatterns {
		item := mapValue(raw)
		if item == nil {
			return nil, SemanticPolicy{}, errors.New("Invalid regex pattern")
		}
		sourceValue, hasSource := item["source"]
		source, sourceIsString := sourceValue.(string)
		if !hasSource || !sourceIsString || TrimJS(source) == "" || RuneCount(source) > 250 {
			return nil, SemanticPolicy{}, errors.New("Regex patterns must contain 1–250 characters")
		}
		boundary := BoundaryWholeWord
		if boundaryValue, exists := item["boundary"]; exists {
			text, ok := boundaryValue.(string)
			if !ok || (text != BoundaryWholeWord && text != BoundaryAnywhere) {
				return nil, SemanticPolicy{}, errors.New("Invalid regex boundary")
			}
			boundary = text
		}
		ignoreCase := true
		if ignoreValue, exists := item["ignoreCase"]; exists {
			flag, ok := ignoreValue.(bool)
			if !ok {
				return nil, SemanticPolicy{}, errors.New("Invalid regex case option")
			}
			ignoreCase = flag
		}
		var id string
		if idValue, exists := item["id"]; exists {
			if text, ok := idValue.(string); ok && isPatternID(text) {
				id = text
			}
		}
		if id == "" {
			id = NewUUID()
		}
		pattern := ModerationPattern{ID: id, Source: source, Boundary: boundary, IgnoreCase: ignoreCase}
		if _, duplicate := ids[pattern.ID]; duplicate {
			return nil, SemanticPolicy{}, errors.New("Regex pattern IDs must be unique")
		}
		ids[pattern.ID] = struct{}{}
		rawRe, rawErr := compileRawPattern(pattern.Source, pattern.IgnoreCase)
		if rawErr != nil || rawRe.MatchString("") {
			return nil, SemanticPolicy{}, errors.New("Invalid or unsupported regex. Use RE2 syntax without lookaround/backreferences or empty matches; select whole-word boundaries separately.")
		}
		if _, err := compileModerationPattern(pattern); err != nil {
			return nil, SemanticPolicy{}, errors.New("Invalid or unsupported regex. Use RE2 syntax without lookaround/backreferences or empty matches; select whole-word boundaries separately.")
		}
		patterns = append(patterns, pattern)
	}

	semantic := EmptySemanticPolicy()
	if rawSemantic, hasSemantic := mapField(input, "semantic"); hasSemantic {
		raw := mapValue(rawSemantic)
		if raw == nil {
			return nil, SemanticPolicy{}, errors.New("Invalid contextual policy")
		}
		if enabledValue, exists := raw["enabled"]; exists {
			enabled, ok := enabledValue.(bool)
			if !ok {
				return nil, SemanticPolicy{}, errors.New("Invalid contextual review switch")
			}
			semantic.Enabled = enabled
		}
		if thresholdValue, exists := raw["thresholdPercent"]; exists {
			threshold, ok := finiteNumber(thresholdValue)
			if !ok || threshold < 0 || threshold > 100 {
				return nil, SemanticPolicy{}, errors.New("Flagging confidence must be a percentage from 0 to 100")
			}
			semantic.ThresholdPercent = FloatPtr(threshold)
		} else {
			semantic.ThresholdPercent = FloatPtr(85)
		}
		if policyValue, exists := raw["policy"]; exists {
			text, ok := policyValue.(string)
			if !ok {
				return nil, SemanticPolicy{}, errors.New("Policy must be text")
			}
			semantic.Policy = TrimJS(text)
		}
		if RuneCount(semantic.Policy) > 2000 || (semantic.Enabled && semantic.Policy == "") {
			return nil, SemanticPolicy{}, errors.New("Enabled contextual review needs a policy of 1–2000 characters")
		}
		if uncertainValue, exists := raw["onUncertain"]; exists {
			text, ok := uncertainValue.(string)
			if !ok || text != "allow_and_log" {
				return nil, SemanticPolicy{}, errors.New("Uncertain decisions must allow and log")
			}
		}
		if examplesValue, exists := raw["examples"]; exists {
			rawExamples := arrayValue(examplesValue)
			if rawExamples == nil {
				return nil, SemanticPolicy{}, errors.New("Examples must be a list")
			}
			if len(rawExamples) > 10 {
				return nil, SemanticPolicy{}, errors.New("At most 10 policy examples are allowed")
			}
			examples := make([]SemanticExample, 0, len(rawExamples))
			for _, rawExample := range rawExamples {
				item := mapValue(rawExample)
				if item == nil {
					return nil, SemanticPolicy{}, errors.New("Each example needs a message of 1–500 characters and an allow/violation label")
				}
				message, messageOK := item["message"].(string)
				label, labelOK := item["label"].(string)
				if !messageOK || TrimJS(message) == "" || RuneCount(message) > 500 || !labelOK || (label != "allow" && label != "violation") {
					return nil, SemanticPolicy{}, errors.New("Each example needs a message of 1–500 characters and an allow/violation label")
				}
				examples = append(examples, SemanticExample{Message: message, Label: label})
			}
			semantic.Examples = examples
		} else {
			semantic.Examples = []SemanticExample{}
		}
	}

	ruleType, _ := input["type"].(string)
	if ruleType != "blacklist" && (len(patterns) > 0 || semantic.Enabled) {
		return nil, SemanticPolicy{}, errors.New("Regex and contextual review are only available for blocked-word rules")
	}
	return patterns, semantic, nil
}

// FindBlacklistMatches returns literal term and regex pattern matches with
// byte offsets into the original UTF-8 message text.
func FindBlacklistMatches(text string, terms []string, patterns []ModerationPattern) []ModerationMatch {
	matches := make([]ModerationMatch, 0, len(patterns)+1)
	if literal := CompileBlacklistPattern(terms); literal != nil {
		if matched, start, end, ok := literal.Find(text); ok {
			matches = append(matches, ModerationMatch{MatcherID: "literal", Text: matched, Start: start, End: end})
		}
	}
	for _, pattern := range patterns {
		compiled, err := compileModerationPattern(pattern)
		if err != nil {
			continue
		}
		if matched, start, end, ok := compiled.find(text); ok {
			matches = append(matches, ModerationMatch{MatcherID: pattern.ID, Text: matched, Start: start, End: end})
		}
	}
	return matches
}

func joinPatternSources(entries []GeneratedVariation, overrides map[string]string, allowSpaces bool, mode VariationMode) (string, error) {
	parts := make([]string, 0, len(entries))
	for _, entry := range entries {
		source, overridden := overrides[entry.Term]
		if !overridden {
			compiled, err := WithVariationSpacing(entry, allowSpaces, mode)
			if err != nil {
				return "", err
			}
			source = compiled.Pattern.Source
		}
		parts = append(parts, `(?:`+source+`)`)
	}
	return `(?:` + strings.Join(parts, "|") + `)`, nil
}

func patternIDForSource(source string) string {
	return "auto-all-" + wire.SHA256Hex([]byte(source))[:24]
}
