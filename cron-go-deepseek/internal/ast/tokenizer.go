package ast

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ParserHandler parses one expression starting at currentIndex.
type ParserHandler func(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult

// SyntaxDefinition describes a start token and its parser handler.
type SyntaxDefinition struct {
	StartToken string
	EndToken   string
	Handler    ParserHandler
}

// SyntaxRegistry is an ordered syntax registry. Its public methods allow
// tests and future consumers to register extra syntax definitions.
type SyntaxRegistry struct {
	order []string
	defs  map[string]SyntaxDefinition
}

// NewSyntaxRegistry returns an empty ordered registry.
func NewSyntaxRegistry() *SyntaxRegistry {
	return &SyntaxRegistry{defs: make(map[string]SyntaxDefinition)}
}

// CreateSyntaxRegistry creates the baseline AST syntax registry.
func CreateSyntaxRegistry() *SyntaxRegistry {
	registry := NewSyntaxRegistry()
	registry.Set(SyntaxDefinition{StartToken: "$(", EndToken: ")", Handler: parseFunction})
	registry.Set(SyntaxDefinition{StartToken: "%(", EndToken: ")", Handler: parseVariable})
	registry.Set(SyntaxDefinition{StartToken: "*(", EndToken: ")", Handler: parseCompute})
	registry.Set(SyntaxDefinition{StartToken: "^(", EndToken: ")", Handler: parseExists})
	registry.Set(SyntaxDefinition{StartToken: "%del(", EndToken: ")", Handler: parseDelete})
	registry.Set(SyntaxDefinition{StartToken: "#(", EndToken: ")", Handler: parseCommandRef})
	return registry
}

var defaultSyntaxRegistry *SyntaxRegistry

func init() {
	defaultSyntaxRegistry = CreateSyntaxRegistry()
}

// DefaultSyntaxRegistry returns the shared read-only baseline syntax registry.
func DefaultSyntaxRegistry() *SyntaxRegistry {
	return defaultSyntaxRegistry
}

// Set adds or replaces a syntax definition preserving insertion order.
func (r *SyntaxRegistry) Set(def SyntaxDefinition) {
	if r.defs == nil {
		r.defs = make(map[string]SyntaxDefinition)
	}
	if _, exists := r.defs[def.StartToken]; !exists {
		r.order = append(r.order, def.StartToken)
	}
	r.defs[def.StartToken] = def
}

// RegisterSyntax registers a definition on the default registry.
func RegisterSyntax(def SyntaxDefinition) {
	defaultSyntaxRegistry.Set(def)
}

// Get looks up a start token definition.
func (r *SyntaxRegistry) Get(token string) (SyntaxDefinition, bool) {
	if r == nil {
		r = defaultSyntaxRegistry
	}
	def, ok := r.defs[token]
	return def, ok
}

// Keys returns start tokens in insertion order.
func (r *SyntaxRegistry) Keys() []string {
	if r == nil {
		r = defaultSyntaxRegistry
	}
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

var escapableChars = map[byte]bool{
	'(': true, ')': true, '[': true, ']': true, '{': true, '}': true,
	';': true, '?': true, ':': true, '\\': true,
}

// UnescapeLiteral resolves backslash escapes that are kept in the token
// stream so escaped structural characters never collide with delimiters.
func UnescapeLiteral(literal string) string {
	if !strings.Contains(literal, "\\") {
		return literal
	}
	var b strings.Builder
	b.Grow(len(literal))
	for i := 0; i < len(literal); {
		if literal[i] == '\\' && i+1 < len(literal) && escapableChars[literal[i+1]] {
			b.WriteByte(literal[i+1])
			i += 2
			continue
		}
		b.WriteByte(literal[i])
		i++
	}
	return b.String()
}

func isASCIILetterOrUnderscore(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIISpace(r rune) bool {
	return unicode.IsSpace(r) || r == '\uFEFF'
}

func spaceAt(s string, i int) (bool, int) {
	if i >= len(s) {
		return false, 1
	}
	b := s[i]
	if b < utf8.RuneSelf {
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f' {
			return true, 1
		}
		return false, 1
	}
	r, size := utf8.DecodeRuneInString(s[i:])
	if size <= 0 {
		size = 1
	}
	return isASCIISpace(r), size
}

func validateDelimiters(tokens []string, registry *SyntaxRegistry) string {
	type opener struct {
		opening string
		closing string
	}
	stack := make([]opener, 0)
	pairs := map[string]string{"(": ")", "[": "]", "{": "}"}
	closers := map[string]bool{")": true, "]": true, "}": true}
	for _, token := range tokens {
		if def, ok := registry.Get(token); ok {
			stack = append(stack, opener{opening: token, closing: def.EndToken})
			continue
		}
		if closing, ok := pairs[token]; ok {
			stack = append(stack, opener{opening: token, closing: closing})
			continue
		}
		if closers[token] {
			if len(stack) == 0 || stack[len(stack)-1].closing != token {
				return `Unexpected closing "` + token + `"`
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) > 0 {
		last := stack[len(stack)-1]
		return `Unclosed "` + last.opening + `"`
	}
	return ""
}

// Tokenize tokenizes input with the default syntax registry.
func Tokenize(input string) ([]string, string) {
	return TokenizeWithRegistry(input, defaultSyntaxRegistry)
}

// TokenizeWithRegistry tokenizes input using the supplied syntax registry.
func TokenizeWithRegistry(input string, registry *SyntaxRegistry) ([]string, string) {
	if registry == nil {
		registry = defaultSyntaxRegistry
	}
	tokens := make([]string, 0)
	startTokens := registry.Keys()
	i := 0

	for i < len(input) {
		remaining := input[i:]

		if strings.HasPrefix(remaining, "%[") {
			endIndex := i + 2
			depth := 1
			inQuote := byte(0)
			for endIndex < len(input) && depth > 0 {
				char := input[endIndex]
				if inQuote != 0 {
					if char == '\\' {
						endIndex += 2
						continue
					}
					if (inQuote == '\'' && char == '\'') || (inQuote == '"' && char == '"') {
						inQuote = 0
					}
					endIndex++
					continue
				}
				if char == '"' {
					inQuote = '"'
					endIndex++
					continue
				}
				if char == '\'' {
					inQuote = '\''
					endIndex++
					continue
				}
				if char == '[' {
					depth++
					endIndex++
					continue
				}
				if char == ']' {
					depth--
					if depth == 0 {
						break
					}
				}
				endIndex++
			}
			if depth == 0 {
				content := input[i+2 : endIndex]
				tokens = append(tokens, "__ARRAY__:"+content)
				i = endIndex + 1
				continue
			}
			return tokens, "Unclosed array literal"
		}

		if strings.HasPrefix(remaining, "http://") || strings.HasPrefix(remaining, "https://") {
			urlEnd := i
			for urlEnd < len(input) {
				char := input[urlEnd]
				slice := input[urlEnd:]
				isSpace, size := spaceAt(input, urlEnd)
				if isSpace || char == ')' {
					break
				}
				isStartToken := false
				for _, startToken := range startTokens {
					if strings.HasPrefix(slice, startToken) {
						isStartToken = true
						break
					}
				}
				if isStartToken {
					break
				}
				urlEnd += size
			}
			if urlEnd > i {
				tokens = append(tokens, input[i:urlEnd])
				i = urlEnd
				continue
			}
		}

		matched := false
		for _, startToken := range startTokens {
			if strings.HasPrefix(remaining, startToken) {
				tokens = append(tokens, startToken)
				i += len(startToken)
				matched = true
				break
			}
		}
		if matched {
			continue
		}

		ch := remaining[0]
		switch ch {
		case ')', '[', ']', '{', '}', ';', '.', '?', ':', '(':
			tokens = append(tokens, string(ch))
			i++
			continue
		case '"':
			endQuote := i + 1
			braceDepth := 0
			for endQuote < len(input) {
				char := input[endQuote]
				if char == '\\' && endQuote+1 < len(input) {
					endQuote += 2
					continue
				}
				if endQuote+1 < len(input) && char == '$' && input[endQuote+1] == '{' {
					braceDepth++
					endQuote += 2
					continue
				}
				if braceDepth > 0 {
					if char == '{' {
						braceDepth++
					} else if char == '}' {
						braceDepth--
					}
					endQuote++
					continue
				}
				if char == '"' {
					break
				}
				endQuote++
			}
			if endQuote >= len(input) {
				return tokens, "Unclosed quoted string"
			}
			quotedContent := input[i+1 : endQuote]
			tokens = append(tokens, "__TEMPLATE__:"+quotedContent)
			i = endQuote + 1
			continue
		}

		if strings.HasPrefix(remaining, "++") || strings.HasPrefix(remaining, "--") ||
			strings.HasPrefix(remaining, "+=") || strings.HasPrefix(remaining, "-=") ||
			strings.HasPrefix(remaining, "*=") || strings.HasPrefix(remaining, "/=") ||
			strings.HasPrefix(remaining, "%=") {
			tokens = append(tokens, remaining[:2])
			i += 2
			continue
		}

		if ch == '+' {
			next := byte(0)
			hasNext := i+1 < len(input)
			if hasNext {
				next = input[i+1]
			}
			if !(hasNext && isASCIILetterOrUnderscore(next)) {
				tokens = append(tokens, "+")
				i++
				continue
			}
		}

		if ch == '/' {
			tokens = append(tokens, "/")
			i++
			continue
		}

		if ch == '-' && len(remaining) > 1 && remaining[1] != '>' {
			next, _ := utf8.DecodeRuneInString(remaining[1:])
			if !(isASCIILetterOrUnderscore(uint8(next)) && next < utf8.RuneSelf) && !unicode.IsLetter(next) {
				tokens = append(tokens, "-")
				i++
				continue
			}
		}

		if ch == '%' && len(remaining) > 1 && remaining[1] != '(' {
			next := remaining[1]
			if !(isASCIILetterOrUnderscore(next) || next == '#' || next == '*') {
				tokens = append(tokens, "%")
				i++
				continue
			}
		}

		if ch == '*' && len(remaining) > 1 && remaining[1] != '(' {
			next := remaining[1]
			if !(isASCIILetterOrUnderscore(next) || next == '#' || next == '*') {
				tokens = append(tokens, "*")
				i++
				continue
			}
		}

		if ch == '#' && len(remaining) > 1 && remaining[1] != '(' {
			next := remaining[1]
			if !(isASCIILetterOrUnderscore(next) || next == '#') {
				tokens = append(tokens, "#")
				i++
				continue
			}
		}

		if op := matchBinaryOperatorAt(remaining); op != "" {
			tokens = append(tokens, op)
			i += len(op)
			continue
		}

		if isSpace, size := spaceAt(input, i); isSpace {
			i += size
			continue
		}

		literalEnd := i
		hasNonPrefixChar := false
		for literalEnd < len(input) {
			char := input[literalEnd]
			slice := input[literalEnd:]

			if char == '\\' && literalEnd+1 < len(input) && escapableChars[input[literalEnd+1]] {
				hasNonPrefixChar = true
				literalEnd += 2
				continue
			}

			r, size := utf8.DecodeRuneInString(slice)
			if size <= 0 {
				size = 1
			}
			if isASCIISpace(r) {
				break
			}

			breakLoop := false
			switch char {
			case ')', '{', '}', ';', '?', ':', '[', ']', '(', '+', '/':
				breakLoop = true
			case '.':
				prevOK := literalEnd > 0
				nextOK := literalEnd+1 < len(input)
				if !(prevOK && nextOK && isASCIIDigit(input[literalEnd-1]) && isASCIIDigit(input[literalEnd+1])) {
					breakLoop = true
				}
			case '-':
				if literalEnd > i {
					nextRune, _ := utf8.DecodeRuneInString(slice[1:])
					if !unicode.IsLetter(nextRune) {
						breakLoop = true
					}
				}
			}
			if breakLoop {
				break
			}

			if char == '*' || char == '#' {
				if hasNonPrefixChar {
					break
				}
			} else if char == '%' && !strings.HasPrefix(slice, "%(") {
				if literalEnd > i {
					break
				}
			} else {
				hasNonPrefixChar = true
			}

			isStartToken := false
			for _, startToken := range startTokens {
				if strings.HasPrefix(slice, startToken) {
					isStartToken = true
					break
				}
			}
			if isStartToken {
				break
			}
			if matchBinaryOperatorAt(slice) != "" {
				break
			}
			literalEnd += size
		}

		if literalEnd > i {
			tokens = append(tokens, input[i:literalEnd])
			i = literalEnd
		} else {
			i++
		}
	}

	return tokens, validateDelimiters(tokens, registry)
}

// matchBinaryOperatorAt matches the baseline comparison operators.
func matchBinaryOperatorAt(s string) string {
	if len(s) >= 2 {
		switch s[:2] {
		case "==", "!=", ">=", "<=", "~=", "<>":
			return s[:2]
		}
	}
	if len(s) >= 1 {
		switch s[0] {
		case '=', '<', '>':
			return s[:1]
		}
	}
	return ""
}
