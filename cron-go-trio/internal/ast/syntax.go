package ast

import "sort"

// ParserHandler parses the expression that starts at tokens[i] (its start
// token) and returns the node and the index after it.
type ParserHandler func(s *Syntax, tokens []string, i int) (*Node, int)

// SyntaxDefinition is one expression form, keyed by its start token.
type SyntaxDefinition struct {
	StartToken string
	EndToken   string
	Handler    ParserHandler
}

// Syntax is the ordered start-token registry. Register every definition
// before the first parse; a Syntax is read-only while in use.
type Syntax struct {
	order []string
	defs  map[string]SyntaxDefinition
}

// NewSyntax returns the built-in forms in the TS registry order.
func NewSyntax() *Syntax {
	s := &Syntax{defs: map[string]SyntaxDefinition{}}
	s.Register(SyntaxDefinition{StartToken: "$(", EndToken: ")", Handler: parseFunction})
	s.Register(SyntaxDefinition{StartToken: "%(", EndToken: ")", Handler: parseVariable})
	s.Register(SyntaxDefinition{StartToken: "*(", EndToken: ")", Handler: parseCompute})
	s.Register(SyntaxDefinition{StartToken: "^(", EndToken: ")", Handler: parseExists})
	s.Register(SyntaxDefinition{StartToken: "%del(", EndToken: ")", Handler: parseDelete})
	s.Register(SyntaxDefinition{StartToken: "#(", EndToken: ")", Handler: parseCommandRef})
	return s
}

// Register adds or replaces a form. A replaced form keeps its position.
func (s *Syntax) Register(def SyntaxDefinition) {
	if def.StartToken == "" || def.Handler == nil {
		return
	}
	if _, exists := s.defs[def.StartToken]; !exists {
		s.order = append(s.order, def.StartToken)
	}
	s.defs[def.StartToken] = def
}

// Lookup returns the form for a start token.
func (s *Syntax) Lookup(token string) (SyntaxDefinition, bool) {
	def, ok := s.defs[token]
	return def, ok
}

// StartTokens returns the start tokens in registration order.
func (s *Syntax) StartTokens() []string {
	return append([]string(nil), s.order...)
}

// startTokensLongestFirst is the order the renderer matches in.
func (s *Syntax) startTokensLongestFirst() []string {
	tokens := s.StartTokens()
	sort.SliceStable(tokens, func(a, b int) bool { return len(tokens[a]) > len(tokens[b]) })
	return tokens
}

func (s *Syntax) startTokenAt(input string, i int) (string, bool) {
	for _, t := range s.order {
		if hasPrefixAt(input, i, t) {
			return t, true
		}
	}
	return "", false
}

func hasPrefixAt(s string, i int, prefix string) bool {
	return len(s)-i >= len(prefix) && s[i:i+len(prefix)] == prefix
}
