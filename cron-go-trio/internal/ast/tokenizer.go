package ast

import (
	"strings"
	"unicode/utf8"
)

// Token prefixes for quoted templates and array literals.
const (
	templateTokenPrefix = "__TEMPLATE__:"
	arrayTokenPrefix    = "__ARRAY__:"
)

// TokenizeResult carries tokens and a user-facing syntax error ("" if none).
type TokenizeResult struct {
	Tokens []string
	Error  string
}

func isEscapable(b byte) bool {
	switch b {
	case '(', ')', '[', ']', '{', '}', ';', '?', ':', '\\':
		return true
	}
	return false
}

// UnescapeLiteral resolves \X for every escapable X.
func UnescapeLiteral(literal string) string {
	if !strings.Contains(literal, "\\") {
		return literal
	}
	var b strings.Builder
	for i := 0; i < len(literal); i++ {
		if literal[i] == '\\' && i+1 < len(literal) && isEscapable(literal[i+1]) {
			b.WriteByte(literal[i+1])
			i++
			continue
		}
		b.WriteByte(literal[i])
	}
	return b.String()
}

func (s *Syntax) validateDelimiters(tokens []string) string {
	type frame struct{ opening, closing string }
	var stack []frame
	pairs := map[string]string{"(": ")", "[": "]", "{": "}"}
	for _, token := range tokens {
		if def, ok := s.defs[token]; ok {
			stack = append(stack, frame{token, def.EndToken})
			continue
		}
		if closing, ok := pairs[token]; ok {
			stack = append(stack, frame{token, closing})
			continue
		}
		if token == ")" || token == "]" || token == "}" {
			if len(stack) == 0 || stack[len(stack)-1].closing != token {
				return `Unexpected closing "` + token + `"`
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) > 0 {
		return `Unclosed "` + stack[len(stack)-1].opening + `"`
	}
	return ""
}

// spaceAt reports whether the rune starting at byte i is JS whitespace.
func spaceAt(s string, i int) bool {
	if s[i] < utf8.RuneSelf {
		switch s[i] {
		case ' ', '\t', '\n', '\v', '\f', '\r':
			return true
		}
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return IsSpace(r)
}

// runeSize is the byte length of the rune at i (1 for invalid bytes).
func runeSize(s string, i int) int {
	if s[i] < utf8.RuneSelf {
		return 1
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	return size
}

// comparisonOpAt matches ==|!=|>=|<=|~=|<>|[=<>] at i.
func comparisonOpAt(s string, i int) string {
	if i+1 < len(s) {
		switch s[i : i+2] {
		case "==", "!=", ">=", "<=", "~=", "<>":
			return s[i : i+2]
		}
	}
	if i < len(s) {
		switch s[i] {
		case '=', '<', '>':
			return s[i : i+1]
		}
	}
	return ""
}

// compoundOpAt matches ++|--|+=|-=|*=|/=|%= at i.
func compoundOpAt(s string, i int) string {
	if i+1 < len(s) {
		switch s[i : i+2] {
		case "++", "--", "+=", "-=", "*=", "/=", "%=":
			return s[i : i+2]
		}
	}
	return ""
}

func isPrefixVarByte(b byte) bool { return isLetterOrUnderscore(b) || b == '#' || b == '*' }

// Tokenize splits command source into tokens. Structural characters are
// ASCII, so scanning is bytewise; whitespace checks decode runes.
func (s *Syntax) Tokenize(input string) TokenizeResult {
	tokens := []string{}
	n := len(input)
	i := 0
	for i < n {
		if hasPrefixAt(input, i, "%[") {
			end, ok := scanArrayLiteral(input, i+2)
			if !ok {
				return TokenizeResult{Tokens: tokens, Error: "Unclosed array literal"}
			}
			tokens = append(tokens, arrayTokenPrefix+input[i+2:end])
			i = end + 1
			continue
		}

		if hasPrefixAt(input, i, "http://") || hasPrefixAt(input, i, "https://") {
			urlEnd := i
			for urlEnd < n {
				if spaceAt(input, urlEnd) || input[urlEnd] == ')' {
					break
				}
				if _, isStart := s.startTokenAt(input, urlEnd); isStart {
					break
				}
				urlEnd += runeSize(input, urlEnd)
			}
			if urlEnd > i {
				tokens = append(tokens, input[i:urlEnd])
				i = urlEnd
				continue
			}
		}

		if t, ok := s.startTokenAt(input, i); ok {
			tokens = append(tokens, t)
			i += len(t)
			continue
		}

		c := input[i]
		switch c {
		case ')', '[', ']', '{', '}', ';', '.':
			tokens = append(tokens, input[i:i+1])
			i++
			continue
		case '"':
			end, ok := scanQuoted(input, i+1)
			if !ok {
				return TokenizeResult{Tokens: tokens, Error: "Unclosed quoted string"}
			}
			tokens = append(tokens, templateTokenPrefix+input[i+1:end])
			i = end + 1
			continue
		case '?', ':', '(':
			tokens = append(tokens, input[i:i+1])
			i++
			continue
		}

		if op := compoundOpAt(input, i); op != "" {
			tokens = append(tokens, op)
			i += len(op)
			continue
		}

		if c == '+' {
			if !(i+1 < n && isLetterOrUnderscore(input[i+1])) {
				tokens = append(tokens, "+")
				i++
				continue
			}
		}
		if c == '/' {
			tokens = append(tokens, "/")
			i++
			continue
		}
		if c == '-' && i+1 < n && input[i+1] != '>' {
			if !isLetterOrUnderscore(input[i+1]) {
				tokens = append(tokens, "-")
				i++
				continue
			}
		}
		if (c == '%' || c == '*') && i+1 < n && input[i+1] != '(' {
			if !isPrefixVarByte(input[i+1]) {
				tokens = append(tokens, input[i:i+1])
				i++
				continue
			}
		}
		if c == '#' && i+1 < n && input[i+1] != '(' {
			if !(isLetterOrUnderscore(input[i+1]) || input[i+1] == '#') {
				tokens = append(tokens, "#")
				i++
				continue
			}
		}

		if op := comparisonOpAt(input, i); op != "" {
			tokens = append(tokens, op)
			i += len(op)
			continue
		}

		if spaceAt(input, i) {
			i += runeSize(input, i)
			continue
		}

		end := s.scanLiteral(input, i)
		if end > i {
			tokens = append(tokens, input[i:end])
			i = end
		} else {
			i += runeSize(input, i)
		}
	}
	return TokenizeResult{Tokens: tokens, Error: s.validateDelimiters(tokens)}
}

// scanArrayLiteral returns the index of the closing ']' of %[...].
func scanArrayLiteral(input string, start int) (int, bool) {
	depth := 1
	var quote byte
	i := start
	for i < len(input) && depth > 0 {
		c := input[i]
		if quote != 0 {
			if c == '\\' {
				i += 2
				continue
			}
			if c == quote {
				quote = 0
			}
			i++
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return i, true
			}
		}
		i++
	}
	return 0, false
}

// scanQuoted returns the index of the closing quote of "...", skipping
// escapes and ${...} interpolations.
func scanQuoted(input string, start int) (int, bool) {
	braceDepth := 0
	i := start
	for i < len(input) {
		c := input[i]
		if c == '\\' && i+1 < len(input) {
			i += 2
			continue
		}
		if i+1 < len(input) && c == '$' && input[i+1] == '{' {
			braceDepth++
			i += 2
			continue
		}
		if braceDepth > 0 {
			if c == '{' {
				braceDepth++
			} else if c == '}' {
				braceDepth--
			}
			i++
			continue
		}
		if c == '"' {
			return i, true
		}
		i++
	}
	return 0, false
}

func (s *Syntax) scanLiteral(input string, i int) int {
	end := i
	hasNonPrefix := false
	n := len(input)
	for end < n {
		c := input[end]
		if c == '\\' && end+1 < n && isEscapable(input[end+1]) {
			hasNonPrefix = true
			end += 2
			continue
		}
		if spaceAt(input, end) {
			break
		}
		switch c {
		case ')', '{', '}', ';', '?', ':', '[', ']', '(', '+', '/':
			return end
		case '.':
			if !(end > 0 && end+1 < n && isDigit(input[end-1]) && isDigit(input[end+1])) {
				return end
			}
		case '-':
			if end > i {
				return end
			}
		}
		switch {
		case c == '*' || c == '#':
			if hasNonPrefix {
				return end
			}
		case c == '%' && !hasPrefixAt(input, end, "%("):
			if end > i {
				return end
			}
		default:
			hasNonPrefix = true
		}
		if _, isStart := s.startTokenAt(input, end); isStart {
			return end
		}
		if comparisonOpAt(input, end) != "" {
			return end
		}
		end += runeSize(input, end)
	}
	return end
}
