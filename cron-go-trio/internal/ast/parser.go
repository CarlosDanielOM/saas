package ast

import "strings"

// ParseResult is a parsed program. Error is the user-facing syntax error;
// AST is then an empty root.
type ParseResult struct {
	AST   *Node
	Error string
}

func at(tokens []string, i int) (string, bool) {
	if i < 0 || i >= len(tokens) {
		return "", false
	}
	return tokens[i], true
}

func tokenIs(tokens []string, i int, want string) bool {
	t, ok := at(tokens, i)
	return ok && t == want
}

// Parse tokenizes and parses a whole program.
func (s *Syntax) Parse(input string) ParseResult {
	tok := s.Tokenize(input)
	if tok.Error != "" {
		return ParseResult{AST: Root(), Error: tok.Error}
	}
	tokens := tok.Tokens
	children := []*Node{}
	i := 0
	for i < len(tokens) {
		token := tokens[i]
		if def, ok := s.defs[token]; ok {
			node, next := def.Handler(s, tokens, i)
			if !isEmptyLiteral(node) {
				children = append(children, node)
			}
			i = next
			continue
		}
		if token == ")" || token == ";" || token == "}" {
			i++
			continue
		}
		node, next := s.parseExpression(tokens, i)
		if !isEmptyLiteral(node) {
			children = append(children, node)
		}
		if next <= i {
			next = i + 1
		}
		i = next
	}
	return ParseResult{AST: Root(children...)}
}

func parseVarName(raw string) Storage {
	switch {
	case strings.HasPrefix(raw, "**"):
		return StorageDBUser
	case strings.HasPrefix(raw, "*"):
		return StorageDB
	case strings.HasPrefix(raw, "##"):
		return StorageCacheUser
	case strings.HasPrefix(raw, "#"):
		return StorageCache
	}
	return StorageMemory
}

func parseLiteral(tokens []string, i int) (*Node, int) {
	t, _ := at(tokens, i)
	return Lit(UnescapeLiteral(t)), i + 1
}

// isLoopVarToken matches ^#[a-zA-Z_][a-zA-Z0-9_]*$.
func isLoopVarToken(token string) bool {
	return len(token) > 1 && token[0] == '#' && isIdentifier(token[1:])
}

func (s *Syntax) parseTokensToNodes(tokens []string) []*Node {
	out := []*Node{}
	i := 0
	for i < len(tokens) {
		token := tokens[i]
		if token == "" || token == ";" || token == "}" || token == ")" {
			i++
			continue
		}
		node, next := s.parseExpression(tokens, i)
		if !isEmptyLiteral(node) {
			out = append(out, node)
		}
		if next == i {
			i++
			continue
		}
		i = next
	}
	return out
}

func (s *Syntax) parseTokensToSingleNode(tokens []string) *Node {
	if len(tokens) == 0 {
		return Lit("")
	}
	node, next := s.parseStarExpression(tokens, 0, 0)
	var remaining []string
	if next < len(tokens) {
		for _, t := range tokens[next:] {
			if t != ";" && t != ")" && t != "}" {
				remaining = append(remaining, t)
			}
		}
	}
	if len(remaining) == 0 {
		return node
	}
	return Root(append([]*Node{node}, s.parseTokensToNodes(remaining)...)...)
}

func findTopLevelToken(tokens []string, target string, start, end int) int {
	paren, bracket, brace := 0, 0, 0
	if end > len(tokens) {
		end = len(tokens)
	}
	for i := start; i < end; i++ {
		token := tokens[i]
		if paren == 0 && bracket == 0 && brace == 0 && token == target {
			return i
		}
		switch {
		case token == "(" || strings.HasSuffix(token, "("):
			paren++
		case token == ")":
			if paren > 0 {
				paren--
			}
		case token == "[":
			bracket++
		case token == "]":
			if bracket > 0 {
				bracket--
			}
		case token == "{":
			brace++
		case token == "}":
			if brace > 0 {
				brace--
			}
		}
	}
	return -1
}

func isLoopAssignOperator(t string) bool {
	switch t {
	case "=", "+=", "-=", "*=", "/=", "%=", "++", "--":
		return true
	}
	return false
}

func (s *Syntax) parseLoopVarOrAssignment(tokens []string, i int) (*Node, int) {
	raw, _ := at(tokens, i)
	if !isLoopVarToken(raw) {
		return parseLiteral(tokens, i)
	}
	if op, ok := at(tokens, i+1); ok && isLoopAssignOperator(op) {
		if op == "++" || op == "--" {
			return &Node{Type: NodeLoopAssign, Name: raw[1:], Operator: op}, i + 2
		}
		value, next := s.parseStarExpression(tokens, i+2, 0)
		return &Node{Type: NodeLoopAssign, Name: raw[1:], Operator: op, Value: value}, next
	}
	return &Node{Type: NodeLoopVar, Name: raw[1:]}, i + 1
}

func unescapeTemplate(content string) string {
	content = strings.ReplaceAll(content, `\n`, "\n")
	content = strings.ReplaceAll(content, `\t`, "\t")
	content = strings.ReplaceAll(content, `\"`, `"`)
	return strings.ReplaceAll(content, `\\`, `\`)
}

func (s *Syntax) parseTemplateString(content string) *Node {
	segments := []Segment{}
	i := 0
	for i < len(content) {
		rel := strings.Index(content[i:], "${")
		if rel < 0 {
			segments = append(segments, Segment{Text: content[i:]})
			break
		}
		open := i + rel
		if open > i {
			segments = append(segments, Segment{Text: content[i:open]})
		}
		depth := 1
		j := open + 2
		for j < len(content) && depth > 0 {
			switch content[j] {
			case '{':
				depth++
			case '}':
				depth--
			}
			j++
		}
		if depth != 0 {
			segments = append(segments, Segment{Text: content[open:]})
			break
		}
		inner := s.Tokenize(content[open+2 : j-1])
		switch {
		case inner.Error != "":
			segments = append(segments, Segment{Text: "[Parse error: " + inner.Error + "]"})
		case len(inner.Tokens) > 0:
			node, _ := s.parseStarExpression(inner.Tokens, 0, 0)
			segments = append(segments, Segment{Expr: node})
		default:
			segments = append(segments, Segment{Text: ""})
		}
		i = j
	}
	if len(segments) == 0 {
		segments = append(segments, Segment{Text: ""})
	}
	return &Node{Type: NodeTemplate, Segments: segments}
}

func splitArrayLiteralItems(content string) []string {
	var items []string
	var cur strings.Builder
	var quote byte
	bracket, paren, brace := 0, 0, 0
	flush := func() {
		if t := Trim(cur.String()); t != "" {
			items = append(items, t)
		}
		cur.Reset()
	}
	for i := 0; i < len(content); i++ {
		c := content[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == '\\' && i+1 < len(content) {
				cur.WriteByte(content[i+1])
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '[':
			bracket++
		case ']':
			if bracket > 0 {
				bracket--
			}
		case '(':
			paren++
		case ')':
			if paren > 0 {
				paren--
			}
		case '{':
			brace++
		case '}':
			if brace > 0 {
				brace--
			}
		case ',':
			if bracket == 0 && paren == 0 && brace == 0 {
				flush()
				continue
			}
		}
		cur.WriteByte(c)
	}
	flush()
	return items
}

func (s *Syntax) parseArrayLiteral(content string) *Node {
	items := []*Node{}
	for _, raw := range splitArrayLiteralItems(content) {
		tok := s.Tokenize(raw)
		if len(tok.Tokens) == 0 {
			items = append(items, Lit(""))
			continue
		}
		node, _ := s.parseStarExpression(tok.Tokens, 0, 0)
		items = append(items, node)
	}
	return &Node{Type: NodeArrayLiteral, Items: items}
}

func (s *Syntax) parseArrayLiteralAccessor(tokens []string, start int) (*Accessor, int) {
	if !tokenIs(tokens, start, "[") {
		return nil, start
	}
	i := start + 1
	if tokenIs(tokens, i, "]") {
		i++
		if tokenIs(tokens, i, ".") && tokenIs(tokens, i+1, "length") {
			return &Accessor{Type: AccessLength}, i + 2
		}
		return nil, start
	}
	if tokenIs(tokens, i, "random") {
		i++
		if tokenIs(tokens, i, "]") {
			i++
		}
		return &Accessor{Type: AccessRandom}, i
	}
	index, next := s.parseStarExpression(tokens, i, 0)
	i = next
	if tokenIs(tokens, i, "]") {
		i++
	}
	return &Accessor{Type: AccessIndex, Index: index}, i
}

func (s *Syntax) parseArrayLiteralToken(tokens []string, i int) (*Node, int) {
	node := s.parseArrayLiteral(strings.TrimPrefix(tokens[i], arrayTokenPrefix))
	accessor, next := s.parseArrayLiteralAccessor(tokens, i+1)
	if accessor != nil {
		node.Accessor = accessor
	}
	return node, next
}

func (s *Syntax) parseExpression(tokens []string, i int) (*Node, int) {
	token, ok := at(tokens, i)
	if !ok {
		return parseLiteral(tokens, i)
	}
	if token == ";" || token == "}" {
		return Lit(""), i + 1
	}
	if token == ")" {
		return Lit(""), i
	}
	if isLoopVarToken(token) {
		return s.parseLoopVarOrAssignment(tokens, i)
	}
	if def, ok := s.defs[token]; ok {
		return def.Handler(s, tokens, i)
	}
	if strings.HasPrefix(token, templateTokenPrefix) {
		content := unescapeTemplate(strings.TrimPrefix(token, templateTokenPrefix))
		return s.parseTemplateString(content), i + 1
	}
	if strings.HasPrefix(token, arrayTokenPrefix) {
		return s.parseArrayLiteralToken(tokens, i)
	}
	return parseLiteral(tokens, i)
}

type varTarget struct {
	userSelector *Node
	accessor     *Accessor
	next         int
}

// parseVarTarget parses the optional (user) selector and [accessor] shared
// by %(...), ^(...) and %del(...).
func (s *Syntax) parseVarTarget(tokens []string, start int, storage Storage, del bool) varTarget {
	i := start
	var selector *Node
	if (storage == StorageCacheUser || storage == StorageDBUser) && tokenIs(tokens, i, "(") {
		node, next := s.parseExpression(tokens, i+1)
		selector, i = node, next
		if !tokenIs(tokens, i, ")") {
			end := findTopLevelToken(tokens, ")", start+1, len(tokens))
			if end < 0 {
				i = len(tokens)
			} else {
				i = end
			}
			stop := i + 1
			if stop > len(tokens) {
				stop = len(tokens)
			}
			selector = Lit(strings.Join(tokens[start:stop], ""))
		}
		i++
	}

	var accessor *Accessor
	if tokenIs(tokens, i, "[") {
		i++
		switch {
		case tokenIs(tokens, i, "]"):
			i++
			if del {
				accessor = &Accessor{Type: AccessClear}
			} else {
				accessor = &Accessor{Type: AccessArray}
			}
		case !del && tokenIs(tokens, i, "random"):
			i++
			if tokenIs(tokens, i, "]") {
				i++
			}
			accessor = &Accessor{Type: AccessRandom}
		default:
			index, next := s.parseStarExpression(tokens, i, 0)
			i = next
			if tokenIs(tokens, i, "]") {
				i++
			}
			if del {
				accessor = &Accessor{Type: AccessRemove, Index: index}
			} else {
				accessor = &Accessor{Type: AccessIndex, Index: index}
			}
		}
	}

	if !del && tokenIs(tokens, i, ".") {
		i++
		if tokenIs(tokens, i, "length") {
			i++
			accessor = &Accessor{Type: AccessLength}
		}
	}
	return varTarget{userSelector: selector, accessor: accessor, next: i}
}

func parseVariable(s *Syntax, tokens []string, start int) (*Node, int) {
	raw, _ := at(tokens, start+1)
	storage := parseVarName(raw)
	target := s.parseVarTarget(tokens, start+2, storage, false)
	i := target.next
	next, hasNext := at(tokens, i)

	setVar := func(acc *Accessor) (*Node, int) {
		value, after := s.parseExpression(tokens, i)
		if tokenIs(tokens, after, ")") {
			after++
		}
		return &Node{Type: NodeSetVar, Name: raw, Storage: storage, Value: value, Accessor: acc, UserSelector: target.userSelector}, after
	}

	switch {
	case target.accessor != nil && target.accessor.Type == AccessArray && hasNext && next != ")" && next != ".":
		return setVar(&Accessor{Type: AccessAppend})
	case target.accessor != nil && target.accessor.Type == AccessIndex && hasNext && next != ")":
		return setVar(&Accessor{Type: AccessSetIndex, Index: target.accessor.Index})
	case target.accessor == nil && hasNext && next != ")":
		return setVar(nil)
	}
	if tokenIs(tokens, i, ")") {
		i++
	}
	return &Node{Type: NodeGetVar, Name: raw, Storage: storage, Accessor: target.accessor, UserSelector: target.userSelector}, i
}

func parseExists(s *Syntax, tokens []string, start int) (*Node, int) {
	raw, _ := at(tokens, start+1)
	storage := parseVarName(raw)
	target := s.parseVarTarget(tokens, start+2, storage, false)
	i := target.next
	if tokenIs(tokens, i, ")") {
		i++
	}
	return &Node{Type: NodeExists, Name: raw, Storage: storage, Accessor: target.accessor, UserSelector: target.userSelector}, i
}

func parseDelete(s *Syntax, tokens []string, start int) (*Node, int) {
	raw, _ := at(tokens, start+1)
	storage := parseVarName(raw)
	target := s.parseVarTarget(tokens, start+2, storage, true)
	i := target.next
	if tokenIs(tokens, i, ")") {
		i++
	}
	return &Node{Type: NodeDeleteVar, Name: raw, Storage: storage, Accessor: target.accessor, UserSelector: target.userSelector}, i
}

// parseCallArgs parses arguments until the closing ')', keeping balanced
// inner parentheses as literal argument content.
func (s *Syntax) parseCallArgs(tokens []string, i int) ([]*Node, int) {
	args := []*Node{}
	depth := 0
	for i < len(tokens) {
		token := tokens[i]
		if token == ")" {
			if depth == 0 {
				break
			}
			depth--
			args = append(args, Lit(")"))
			i++
			continue
		}
		if token == "(" {
			depth++
		}
		node, next := s.parseExpression(tokens, i)
		if !isEmptyLiteral(node) {
			args = append(args, node)
		}
		if next <= i {
			next = i + 1
		}
		i = next
	}
	if tokenIs(tokens, i, ")") {
		i++
	}
	return args, i
}

func parseCommandRef(s *Syntax, tokens []string, start int) (*Node, int) {
	name, ok := at(tokens, start+1)
	if !ok || name == ")" {
		return Lit(""), start + 2
	}
	args, next := s.parseCallArgs(tokens, start+2)
	return &Node{Type: NodeCommandRef, CommandName: name, Args: args}, next
}

func parseFunction(s *Syntax, tokens []string, start int) (*Node, int) {
	i := start + 1
	var parts []string
	for i < len(tokens) {
		token := tokens[i]
		if token == ")" || token == "(" {
			break
		}
		if token == "." {
			i++
			continue
		}
		if !isIdentifier(token) {
			break
		}
		parts = append(parts, token)
		i++
		if !tokenIs(tokens, i, ".") {
			break
		}
	}
	args, next := s.parseCallArgs(tokens, i)
	return &Node{Type: NodeFunction, Name: strings.Join(parts, "."), Args: args}, next
}

func isComparisonOp(t string) bool {
	switch t {
	case "==", "!=", ">=", "<=", "~=", "<>", ">", "<", "=":
		return true
	}
	return false
}

func isBinaryOp(t string) bool {
	switch t {
	case "*", "/", "%", "+", "-":
		return true
	}
	return isComparisonOp(t)
}

func precedence(t string) int {
	switch {
	case t == "?" || t == ":":
		return 1
	case isComparisonOp(t):
		return 2
	case t == "+" || t == "-":
		return 3
	case t == "*" || t == "/" || t == "%":
		return 4
	}
	return 0
}

func (s *Syntax) parseAtom(tokens []string, i int) (*Node, int) {
	token, ok := at(tokens, i)
	if !ok || token == ")" || token == ";" || token == "}" {
		return Lit(""), i
	}
	if isLoopVarToken(token) {
		return s.parseLoopVarOrAssignment(tokens, i)
	}
	if token == "(" {
		inner, next := s.parseStarExpression(tokens, i+1, 0)
		if tokenIs(tokens, next, ")") {
			next++
		}
		return inner, next
	}
	if token == "+" || token == "-" {
		arg, next := s.parseAtom(tokens, i+1)
		return &Node{Type: NodeUnary, Operator: token, Argument: arg}, next
	}
	if strings.HasPrefix(token, templateTokenPrefix) {
		return s.parseTemplateString(unescapeTemplate(strings.TrimPrefix(token, templateTokenPrefix))), i + 1
	}
	if strings.HasPrefix(token, arrayTokenPrefix) {
		return s.parseArrayLiteralToken(tokens, i)
	}
	if def, ok := s.defs[token]; ok {
		return def.Handler(s, tokens, i)
	}
	return parseLiteral(tokens, i)
}

func (s *Syntax) parseStarExpression(tokens []string, i, minPrecedence int) (*Node, int) {
	left, cur := s.parseAtom(tokens, i)
	for {
		token, ok := at(tokens, cur)
		if !ok || token == "" || token == ")" || token == ":" || token == ";" || token == "}" {
			break
		}
		if token == "?" {
			if minPrecedence > 1 {
				break
			}
			cur++
			var consequent *Node
			hasAlternate := false
			if tokenIs(tokens, cur, ":") {
				consequent = Lit("")
				cur++
				hasAlternate = true
			} else {
				node, next := s.parseStarExpression(tokens, cur, 0)
				consequent, cur = node, next
				if tokenIs(tokens, cur, ":") {
					cur++
					hasAlternate = true
				}
			}
			alternate := Lit("")
			if hasAlternate {
				node, next := s.parseStarExpression(tokens, cur, 0)
				alternate, cur = node, next
			}
			left = &Node{Type: NodeTernary, Test: left, Then: consequent, Else: alternate}
			continue
		}
		if !isBinaryOp(token) {
			break
		}
		prec := precedence(token)
		if prec < minPrecedence {
			break
		}
		cur++
		right, next := s.parseStarExpression(tokens, cur, prec+1)
		left = &Node{Type: NodeBinary, Operator: token, Left: left, Right: right}
		cur = next
	}
	return left, cur
}

func (s *Syntax) parseForLoop(tokens []string, start int) (*Node, int) {
	i := start + 1
	if t, _ := at(tokens, i); Lower(t) != "for" {
		return Lit("[Loop error: invalid loop syntax]"), start + 1
	}
	i++
	loopVarToken, _ := at(tokens, i)
	if !isLoopVarToken(loopVarToken) {
		return Lit("[Loop error: invalid loop variable]"), start + 1
	}
	loopVar := loopVarToken[1:]
	i++

	bodyStart := findTopLevelToken(tokens, "{", i, len(tokens))
	if bodyStart == -1 {
		return Lit("[Loop error: missing loop body]"), start + 1
	}
	depth := 1
	bodyEnd := bodyStart + 1
	for bodyEnd < len(tokens) && depth > 0 {
		switch tokens[bodyEnd] {
		case "{":
			depth++
		case "}":
			depth--
		}
		bodyEnd++
	}
	if depth != 0 {
		return Lit("[Loop error: unclosed loop body]"), start + 1
	}
	body := s.parseTokensToNodes(tokens[bodyStart+1 : bodyEnd-1])
	mode, _ := at(tokens, i)

	var node *Node
	if Lower(mode) == "in" {
		node = &Node{Type: NodeForLoop, LoopVar: loopVar, Mode: "foreach",
			Iterable: s.parseTokensToSingleNode(sliceTokens(tokens, i+1, bodyStart)), Body: body}
	} else {
		first := findTopLevelToken(tokens, ";", i, bodyStart)
		second := -1
		if first != -1 {
			second = findTopLevelToken(tokens, ";", first+1, bodyStart)
		}
		if first == -1 || second == -1 {
			return Lit("[Loop error: invalid range loop syntax]"), start + 1
		}
		node = &Node{Type: NodeForLoop, LoopVar: loopVar, Mode: "range",
			Init:      s.parseTokensToSingleNode(sliceTokens(tokens, i-1, first)),
			Condition: s.parseTokensToSingleNode(sliceTokens(tokens, first+1, second)),
			Update:    s.parseTokensToSingleNode(sliceTokens(tokens, second+1, bodyStart)),
			Body:      body}
	}
	next := bodyEnd
	if tokenIs(tokens, next, ")") {
		next++
	}
	return node, next
}

func sliceTokens(tokens []string, from, to int) []string {
	if from < 0 {
		from = 0
	}
	if to > len(tokens) {
		to = len(tokens)
	}
	if from >= to {
		return nil
	}
	return tokens[from:to]
}

func parseCompute(s *Syntax, tokens []string, start int) (*Node, int) {
	if t, _ := at(tokens, start+1); Lower(t) == "for" {
		return s.parseForLoop(tokens, start)
	}
	node, next := s.parseStarExpression(tokens, start+1, 0)
	if tokenIs(tokens, next, ")") {
		next++
	}
	return node, next
}
