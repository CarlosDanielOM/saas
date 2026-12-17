package ast

import (
	"sort"
	"strings"
)

// SourceSegment is one piece of command text split like the renderer.
type SourceSegment struct {
	Kind   string // "text", "expr" or "unclosed"
	Text   string
	Source string
}

func isEscapedAt(input string, index int) bool {
	backslashes := 0
	for i := index - 1; i >= 0 && input[i] == '\\'; i-- {
		backslashes++
	}
	return backslashes%2 == 1
}

func findExpressionEnd(input string, startIndex int) int {
	depth := 1
	inQuote := byte(0)
	for i := startIndex; i < len(input); i++ {
		char := input[i]
		if inQuote != 0 {
			if char == '\\' {
				i++
				continue
			}
			if (inQuote == '\'' && char == '\'') || (inQuote == '"' && char == '"') {
				inQuote = 0
			}
			continue
		}
		if char == '\\' {
			i++
			continue
		}
		if char == '"' {
			inQuote = '"'
			continue
		}
		if char == '\'' {
			inQuote = '\''
			continue
		}
		if char == '(' {
			depth++
			continue
		}
		if char == ')' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func sortedStartTokens(registry *SyntaxRegistry) []string {
	tokens := registry.Keys()
	sort.SliceStable(tokens, func(i, j int) bool {
		return len(tokens[i]) > len(tokens[j])
	})
	return tokens
}

func findMatchingStartToken(input string, index int, startTokens []string) string {
	for _, token := range startTokens {
		if strings.HasPrefix(input[index:], token) {
			return token
		}
	}
	return ""
}

// UnescapeRenderedText is the bot's final pass over rendered text: escaped
// start-token sigils lose their backslash.
func UnescapeRenderedText(input string) string {
	if input == "" {
		return input
	}
	out := strings.ReplaceAll(input, "\\$", "$")
	out = strings.ReplaceAll(out, "\\%", "%")
	out = strings.ReplaceAll(out, "\\*", "*")
	out = strings.ReplaceAll(out, "\\#", "#")
	out = strings.ReplaceAll(out, "\\^", "^")
	return out
}

// ScanSourceSegments splits source exactly like renderAstWithSourceReference
// using the default syntax registry.
func ScanSourceSegments(input string) []SourceSegment {
	return ScanSourceSegmentsWithRegistry(input, defaultSyntaxRegistry)
}

// ScanSourceSegmentsWithRegistry splits source using a custom syntax registry.
func ScanSourceSegmentsWithRegistry(input string, registry *SyntaxRegistry) []SourceSegment {
	if registry == nil {
		registry = defaultSyntaxRegistry
	}
	startTokens := sortedStartTokens(registry)
	segments := make([]SourceSegment, 0)
	var text strings.Builder
	flushText := func() {
		if text.Len() > 0 {
			segments = append(segments, SourceSegment{Kind: "text", Text: text.String()})
			text.Reset()
		}
	}
	i := 0
	for i < len(input) {
		token := findMatchingStartToken(input, i, startTokens)
		if token == "" || isEscapedAt(input, i) {
			text.WriteByte(input[i])
			i++
			continue
		}
		expressionEnd := findExpressionEnd(input, i+len(token))
		flushText()
		if expressionEnd == -1 {
			segments = append(segments, SourceSegment{Kind: "unclosed", Source: input[i:]})
			return segments
		}
		segments = append(segments, SourceSegment{Kind: "expr", Source: input[i : expressionEnd+1]})
		i = expressionEnd + 1
	}
	flushText()
	return segments
}
