package ast

import (
	"strings"
)

// ParseResult is one parser expression result.
type ParseResult struct {
	Node     Node
	NewIndex int
}

// AstParseResult is a parse result with a root AST and optional parse error.
type AstParseResult struct {
	Ast   *RootNode
	Error string
}

func tokenAt(tokens []string, index int) (string, bool) {
	if index < 0 || index >= len(tokens) {
		return "", false
	}
	return tokens[index], true
}

func parseVarName(rawName string) (string, VariableStorage) {
	if strings.HasPrefix(rawName, "**") {
		return rawName[2:], StorageDBUser
	}
	if strings.HasPrefix(rawName, "*") {
		return rawName[1:], StorageDB
	}
	if strings.HasPrefix(rawName, "##") {
		return rawName[2:], StorageCacheUser
	}
	if strings.HasPrefix(rawName, "#") {
		return rawName[1:], StorageCache
	}
	return rawName, StorageMemory
}

func parseLiteral(tokens []string, currentIndex int) ParseResult {
	token, _ := tokenAt(tokens, currentIndex)
	return ParseResult{
		Node:     &LiteralNode{Type: NodeLiteral, Value: UnescapeLiteral(token)},
		NewIndex: currentIndex + 1,
	}
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

func isLoopVarToken(token string) bool {
	if len(token) < 2 || token[0] != '#' || !isIdentStart(token[1]) {
		return false
	}
	for i := 2; i < len(token); i++ {
		if !isIdentPart(token[i]) {
			return false
		}
	}
	return true
}

func isIdentToken(token string) bool {
	if token == "" || !isIdentStart(token[0]) {
		return false
	}
	for i := 1; i < len(token); i++ {
		if !isIdentPart(token[i]) {
			return false
		}
	}
	return true
}

func createLoopVarNode(rawName string) *LoopVarNode {
	return &LoopVarNode{Type: NodeLoopVar, Name: rawName[1:]}
}

func parseTokensToNodes(tokens []string, registry *SyntaxRegistry) []Node {
	nodes := make([]Node, 0)
	i := 0
	for i < len(tokens) {
		token := tokens[i]
		if token == "" || token == ";" || token == "}" || token == ")" {
			i++
			continue
		}
		result := parseExpression(tokens, i, registry)
		if lit, ok := result.Node.(*LiteralNode); !ok || lit.Value != "" {
			nodes = append(nodes, result.Node)
		}
		if result.NewIndex == i {
			i++
			continue
		}
		i = result.NewIndex
	}
	return nodes
}

func parseTokensToSingleNode(tokens []string, registry *SyntaxRegistry) Node {
	if len(tokens) == 0 {
		return &LiteralNode{Type: NodeLiteral, Value: ""}
	}
	result := parseStarExpression(tokens, 0, registry, 0)
	remaining := make([]string, 0, len(tokens))
	for _, token := range tokens[result.NewIndex:] {
		if token != ";" && token != ")" && token != "}" {
			remaining = append(remaining, token)
		}
	}
	if len(remaining) == 0 {
		return result.Node
	}
	nodes := make([]Node, 0, 1+len(remaining))
	nodes = append(nodes, result.Node)
	nodes = append(nodes, parseTokensToNodes(remaining, registry)...)
	return &RootNode{Type: NodeRoot, Children: nodes}
}

func findTopLevelToken(tokens []string, target string, startIndex, endIndex int) int {
	if startIndex < 0 {
		startIndex = 0
	}
	if endIndex > len(tokens) {
		endIndex = len(tokens)
	}
	parenDepth, bracketDepth, braceDepth := 0, 0, 0
	for i := startIndex; i < endIndex; i++ {
		token := tokens[i]
		if parenDepth == 0 && bracketDepth == 0 && braceDepth == 0 && token == target {
			return i
		}
		if token == "(" || strings.HasSuffix(token, "(") {
			parenDepth++
			continue
		}
		if token == ")" {
			if parenDepth > 0 {
				parenDepth--
			}
			continue
		}
		if token == "[" {
			bracketDepth++
			continue
		}
		if token == "]" {
			if bracketDepth > 0 {
				bracketDepth--
			}
			continue
		}
		if token == "{" {
			braceDepth++
			continue
		}
		if token == "}" {
			if braceDepth > 0 {
				braceDepth--
			}
			continue
		}
	}
	return -1
}

func parseLoopVarOrAssignment(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	rawName, _ := tokenAt(tokens, currentIndex)
	if !isLoopVarToken(rawName) {
		return parseLiteral(tokens, currentIndex)
	}
	operatorToken, hasOp := tokenAt(tokens, currentIndex+1)
	switch operatorToken {
	case "=", "+=", "-=", "*=", "/=", "%=", "++", "--":
		if !hasOp {
			operatorToken = ""
		}
	default:
		return ParseResult{
			Node:     createLoopVarNode(rawName),
			NewIndex: currentIndex + 1,
		}
	}
	if operatorToken == "++" || operatorToken == "--" {
		return ParseResult{
			Node: &LoopAssignNode{
				Type:     NodeLoopAssign,
				Name:     rawName[1:],
				Operator: operatorToken,
			},
			NewIndex: currentIndex + 2,
		}
	}
	valueResult := parseStarExpression(tokens, currentIndex+2, registry, 0)
	return ParseResult{
		Node: &LoopAssignNode{
			Type:     NodeLoopAssign,
			Name:     rawName[1:],
			Operator: operatorToken,
			Value:    valueResult.Node,
		},
		NewIndex: valueResult.NewIndex,
	}
}

func parseTemplateString(content string, registry *SyntaxRegistry) *TemplateNode {
	segments := make([]TemplateSegment, 0)
	i := 0
	for i < len(content) {
		idx := strings.Index(content[i:], "${")
		if idx == -1 {
			if i < len(content) {
				segments = append(segments, TemplateSegment{Type: "text", Value: content[i:]})
			}
			break
		}
		dollarBrace := i + idx
		if dollarBrace > i {
			segments = append(segments, TemplateSegment{Type: "text", Value: content[i:dollarBrace]})
		}
		braceDepth := 1
		j := dollarBrace + 2
		foundClose := false
		for j < len(content) && braceDepth > 0 {
			if content[j] == '{' {
				braceDepth++
			} else if content[j] == '}' {
				braceDepth--
			}
			j++
		}
		if braceDepth == 0 {
			exprContent := content[dollarBrace+2 : j-1]
			innerTokens, tokenErr := TokenizeWithRegistry(exprContent, registry)
			if tokenErr != "" {
				segments = append(segments, TemplateSegment{Type: "text", Value: "[Parse error: " + tokenErr + "]"})
			} else if len(innerTokens) > 0 {
				exprResult := parseStarExpression(innerTokens, 0, registry, 0)
				segments = append(segments, TemplateSegment{Type: "expr", Node: exprResult.Node})
			} else {
				segments = append(segments, TemplateSegment{Type: "text", Value: ""})
			}
			i = j
			foundClose = true
		}
		if !foundClose {
			segments = append(segments, TemplateSegment{Type: "text", Value: content[dollarBrace:]})
			break
		}
	}
	if len(segments) == 0 {
		segments = append(segments, TemplateSegment{Type: "text", Value: ""})
	}
	return &TemplateNode{Type: NodeTemplate, Segments: segments}
}

func splitArrayLiteralItems(content string) []string {
	items := make([]string, 0)
	current := make([]byte, 0)
	inQuote := byte(0)
	bracketDepth, parenDepth, braceDepth := 0, 0, 0
	for i := 0; i < len(content); i++ {
		char := content[i]
		if inQuote != 0 {
			current = append(current, char)
			if char == '\\' && i+1 < len(content) {
				current = append(current, content[i+1])
				i++
				continue
			}
			if (inQuote == '\'' && char == '\'') || (inQuote == '"' && char == '"') {
				inQuote = 0
			}
			continue
		}
		if char == '"' {
			inQuote = '"'
			current = append(current, char)
			continue
		}
		if char == '\'' {
			inQuote = '\''
			current = append(current, char)
			continue
		}
		if char == '[' {
			bracketDepth++
			current = append(current, char)
			continue
		}
		if char == ']' {
			if bracketDepth > 0 {
				bracketDepth--
			}
			current = append(current, char)
			continue
		}
		if char == '(' {
			parenDepth++
			current = append(current, char)
			continue
		}
		if char == ')' {
			if parenDepth > 0 {
				parenDepth--
			}
			current = append(current, char)
			continue
		}
		if char == '{' {
			braceDepth++
			current = append(current, char)
			continue
		}
		if char == '}' {
			if braceDepth > 0 {
				braceDepth--
			}
			current = append(current, char)
			continue
		}
		if char == ',' && bracketDepth == 0 && parenDepth == 0 && braceDepth == 0 {
			trimmed := strings.TrimSpace(string(current))
			if trimmed != "" {
				items = append(items, trimmed)
			}
			current = current[:0]
			continue
		}
		current = append(current, char)
	}
	last := strings.TrimSpace(string(current))
	if last != "" {
		items = append(items, last)
	}
	return items
}

func parseArrayLiteral(content string, registry *SyntaxRegistry) *ArrayLiteralNode {
	rawItems := splitArrayLiteralItems(content)
	items := make([]Node, 0, len(rawItems))
	for _, rawItem := range rawItems {
		tokenized, _ := TokenizeWithRegistry(rawItem, registry)
		if len(tokenized) == 0 {
			items = append(items, &LiteralNode{Type: NodeLiteral, Value: ""})
			continue
		}
		itemResult := parseStarExpression(tokenized, 0, registry, 0)
		items = append(items, itemResult.Node)
	}
	return &ArrayLiteralNode{Type: NodeArrayLiteral, Items: items}
}

func parseArrayLiteralAccessor(tokens []string, startIndex int, registry *SyntaxRegistry) (*ArrayAccessor, int) {
	token, ok := tokenAt(tokens, startIndex)
	if !ok || token != "[" {
		return nil, startIndex
	}
	i := startIndex + 1
	if token, ok := tokenAt(tokens, i); ok && token == "]" {
		i++
		dot, _ := tokenAt(tokens, i)
		length, _ := tokenAt(tokens, i+1)
		if dot == "." && length == "length" {
			return &ArrayAccessor{Type: "length"}, i + 2
		}
		return nil, startIndex
	}
	if token, ok := tokenAt(tokens, i); ok && token == "random" {
		i++
		if close, ok := tokenAt(tokens, i); ok && close == "]" {
			i++
		}
		return &ArrayAccessor{Type: "random"}, i
	}
	indexResult := parseStarExpression(tokens, i, registry, 0)
	i = indexResult.NewIndex
	if close, ok := tokenAt(tokens, i); ok && close == "]" {
		i++
	}
	return &ArrayAccessor{Type: "index", Index: indexResult.Node}, i
}

func parseArrayLiteralToken(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	token, _ := tokenAt(tokens, currentIndex)
	const prefix = "__ARRAY__:"
	content := strings.TrimPrefix(token, prefix)
	arrayNode := parseArrayLiteral(content, registry)
	accessor, newIndex := parseArrayLiteralAccessor(tokens, currentIndex+1, registry)
	if accessor != nil {
		arrayNode.Accessor = accessor
	}
	return ParseResult{Node: arrayNode, NewIndex: newIndex}
}

func unescapeTemplateContent(content string) string {
	content = strings.ReplaceAll(content, "\\n", "\n")
	content = strings.ReplaceAll(content, "\\t", "\t")
	content = strings.ReplaceAll(content, "\\\"", "\"")
	content = strings.ReplaceAll(content, "\\\\", "\\")
	return content
}

func parseExpression(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	token, exists := tokenAt(tokens, currentIndex)
	if !exists {
		return parseLiteral(tokens, currentIndex)
	}
	if token == ";" || token == "}" || token == ")" {
		advance := 1
		if token == ")" {
			advance = 0
		}
		return ParseResult{
			Node:     &LiteralNode{Type: NodeLiteral, Value: ""},
			NewIndex: currentIndex + advance,
		}
	}
	if isLoopVarToken(token) {
		return parseLoopVarOrAssignment(tokens, currentIndex, registry)
	}
	if definition, ok := registry.Get(token); ok {
		return definition.Handler(tokens, currentIndex, registry)
	}
	if strings.HasPrefix(token, "__TEMPLATE__:") {
		content := strings.TrimPrefix(token, "__TEMPLATE__:")
		return ParseResult{
			Node:     parseTemplateString(unescapeTemplateContent(content), registry),
			NewIndex: currentIndex + 1,
		}
	}
	if strings.HasPrefix(token, "__ARRAY__:") {
		return parseArrayLiteralToken(tokens, currentIndex, registry)
	}
	return parseLiteral(tokens, currentIndex)
}

type varTarget struct {
	UserSelector Node
	Accessor     *ArrayAccessor
	NewIndex     int
}

func parseVarTarget(tokens []string, startIndex int, registry *SyntaxRegistry, storage VariableStorage, mode string) varTarget {
	i := startIndex
	var userSelector Node
	if storage == StorageCacheUser || storage == StorageDBUser {
		if token, ok := tokenAt(tokens, i); ok && token == "(" {
			selectorResult := parseExpression(tokens, i+1, registry)
			userSelector = selectorResult.Node
			i = selectorResult.NewIndex
			if token, ok := tokenAt(tokens, i); !ok || token != ")" {
				end := findTopLevelToken(tokens, ")", startIndex+1, len(tokens))
				if end < 0 {
					i = len(tokens)
				} else {
					i = end
				}
				joined := strings.Join(tokens[startIndex:minInt(i+1, len(tokens))], "")
				userSelector = &LiteralNode{Type: NodeLiteral, Value: joined}
			}
			i++
		}
	}

	var accessor *ArrayAccessor
	if token, ok := tokenAt(tokens, i); ok && token == "[" {
		i++
		if token, ok := tokenAt(tokens, i); ok && token == "]" {
			i++
			if mode == "delete" {
				accessor = &ArrayAccessor{Type: "clear"}
			} else {
				accessor = &ArrayAccessor{Type: "array"}
			}
		} else if token, ok := tokenAt(tokens, i); ok && mode == "read" && token == "random" {
			i++
			if close, ok := tokenAt(tokens, i); ok && close == "]" {
				i++
			}
			accessor = &ArrayAccessor{Type: "random"}
		} else {
			indexResult := parseStarExpression(tokens, i, registry, 0)
			i = indexResult.NewIndex
			if close, ok := tokenAt(tokens, i); ok && close == "]" {
				i++
			}
			if mode == "delete" {
				accessor = &ArrayAccessor{Type: "remove", Index: indexResult.Node}
			} else {
				accessor = &ArrayAccessor{Type: "index", Index: indexResult.Node}
			}
		}
	}

	if mode == "read" {
		if token, ok := tokenAt(tokens, i); ok && token == "." {
			i++
			if token, ok := tokenAt(tokens, i); ok && token == "length" {
				i++
				accessor = &ArrayAccessor{Type: "length"}
			}
		}
	}

	return varTarget{UserSelector: userSelector, Accessor: accessor, NewIndex: i}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func parseVariable(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	rawName, _ := tokenAt(tokens, currentIndex+1)
	_, storage := parseVarName(rawName)
	target := parseVarTarget(tokens, currentIndex+2, registry, storage, "read")
	i := target.NewIndex
	nextToken, hasNext := tokenAt(tokens, i)

	if target.Accessor != nil && target.Accessor.Type == "array" && hasNext && nextToken != "" && nextToken != ")" && nextToken != "." {
		valueResult := parseExpression(tokens, i, registry)
		i = valueResult.NewIndex
		if token, ok := tokenAt(tokens, i); ok && token == ")" {
			i++
		}
		return ParseResult{
			Node: &SetVarNode{
				Type:         NodeSetVar,
				Name:         rawName,
				Storage:      storage,
				Value:        valueResult.Node,
				Accessor:     &ArrayAccessor{Type: "append"},
				UserSelector: target.UserSelector,
			},
			NewIndex: i,
		}
	}

	if target.Accessor != nil && target.Accessor.Type == "index" && hasNext && nextToken != "" && nextToken != ")" {
		valueResult := parseExpression(tokens, i, registry)
		i = valueResult.NewIndex
		if token, ok := tokenAt(tokens, i); ok && token == ")" {
			i++
		}
		return ParseResult{
			Node: &SetVarNode{
				Type:         NodeSetVar,
				Name:         rawName,
				Storage:      storage,
				Value:        valueResult.Node,
				Accessor:     &ArrayAccessor{Type: "setIndex", Index: target.Accessor.Index},
				UserSelector: target.UserSelector,
			},
			NewIndex: i,
		}
	}

	if target.Accessor == nil && hasNext && nextToken != "" && nextToken != ")" {
		valueResult := parseExpression(tokens, i, registry)
		i = valueResult.NewIndex
		if token, ok := tokenAt(tokens, i); ok && token == ")" {
			i++
		}
		return ParseResult{
			Node: &SetVarNode{
				Type:         NodeSetVar,
				Name:         rawName,
				Storage:      storage,
				Value:        valueResult.Node,
				UserSelector: target.UserSelector,
			},
			NewIndex: i,
		}
	}

	if token, ok := tokenAt(tokens, i); ok && token == ")" {
		i++
	}
	return ParseResult{
		Node: &GetVarNode{
			Type:         NodeGetVar,
			Name:         rawName,
			Storage:      storage,
			Accessor:     target.Accessor,
			UserSelector: target.UserSelector,
		},
		NewIndex: i,
	}
}

func parseExists(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	rawName, _ := tokenAt(tokens, currentIndex+1)
	_, storage := parseVarName(rawName)
	target := parseVarTarget(tokens, currentIndex+2, registry, storage, "read")
	i := target.NewIndex
	if token, ok := tokenAt(tokens, i); ok && token == ")" {
		i++
	}
	return ParseResult{
		Node: &ExistsNode{
			Type:         NodeExists,
			Name:         rawName,
			Storage:      storage,
			Accessor:     target.Accessor,
			UserSelector: target.UserSelector,
		},
		NewIndex: i,
	}
}

func parseDelete(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	rawName, _ := tokenAt(tokens, currentIndex+1)
	_, storage := parseVarName(rawName)
	target := parseVarTarget(tokens, currentIndex+2, registry, storage, "delete")
	i := target.NewIndex
	if token, ok := tokenAt(tokens, i); ok && token == ")" {
		i++
	}
	return ParseResult{
		Node: &DeleteVarNode{
			Type:         NodeDeleteVar,
			Name:         rawName,
			Storage:      storage,
			Accessor:     target.Accessor,
			UserSelector: target.UserSelector,
		},
		NewIndex: i,
	}
}

func parseCommandRef(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	i := currentIndex + 1
	commandName, ok := tokenAt(tokens, i)
	if !ok || commandName == "" || commandName == ")" {
		return ParseResult{
			Node:     &LiteralNode{Type: NodeLiteral, Value: ""},
			NewIndex: currentIndex + 2,
		}
	}
	i++
	args := make([]Node, 0)
	parenDepth := 0
	for i < len(tokens) {
		token := tokens[i]
		if token == ")" {
			if parenDepth == 0 {
				break
			}
			parenDepth--
			args = append(args, &LiteralNode{Type: NodeLiteral, Value: ")"})
			i++
			continue
		}
		if token == "(" {
			parenDepth++
		}
		result := parseExpression(tokens, i, registry)
		if lit, ok := result.Node.(*LiteralNode); !ok || lit.Value != "" {
			args = append(args, result.Node)
		}
		if result.NewIndex == i {
			i++
		} else {
			i = result.NewIndex
		}
	}
	if token, ok := tokenAt(tokens, i); ok && token == ")" {
		i++
	}
	return ParseResult{
		Node: &CommandRefNode{
			Type:        NodeCommandRef,
			CommandName: commandName,
			Args:        args,
		},
		NewIndex: i,
	}
}

func parseFunction(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	i := currentIndex + 1
	nameParts := make([]string, 0)
	for i < len(tokens) {
		token := tokens[i]
		if token == ")" || token == "(" {
			break
		}
		if token == "." {
			i++
			continue
		}
		if isIdentToken(token) {
			nameParts = append(nameParts, token)
			i++
			next, _ := tokenAt(tokens, i)
			if next != "." {
				break
			}
		} else {
			break
		}
	}
	funcName := strings.Join(nameParts, ".")
	args := make([]Node, 0)
	parenDepth := 0
	for i < len(tokens) {
		token := tokens[i]
		if token == ")" {
			if parenDepth == 0 {
				break
			}
			parenDepth--
			args = append(args, &LiteralNode{Type: NodeLiteral, Value: ")"})
			i++
			continue
		}
		if token == "(" {
			parenDepth++
		}
		result := parseExpression(tokens, i, registry)
		if lit, ok := result.Node.(*LiteralNode); !ok || lit.Value != "" {
			args = append(args, result.Node)
		}
		if result.NewIndex == i {
			i++
		} else {
			i = result.NewIndex
		}
	}
	if token, ok := tokenAt(tokens, i); ok && token == ")" {
		i++
	}
	return ParseResult{
		Node: &FunctionNode{
			Type: NodeFunction,
			Name: funcName,
			Args: args,
		},
		NewIndex: i,
	}
}

var comparisonOperators = map[string]bool{
	"==": true, "!=": true, ">=": true, "<=": true, "~=": true, "<>": true, ">": true, "<": true, "=": true,
}

var arithmeticHigh = map[string]bool{"*": true, "/": true, "%": true}
var arithmeticLow = map[string]bool{"+": true, "-": true}

func isBinaryOperator(token string) bool {
	return comparisonOperators[token] || arithmeticHigh[token] || arithmeticLow[token]
}

func getPrecedence(token string) int {
	if token == "?" || token == ":" {
		return 1
	}
	if comparisonOperators[token] {
		return 2
	}
	if arithmeticLow[token] {
		return 3
	}
	if arithmeticHigh[token] {
		return 4
	}
	return 0
}

func parseAtom(tokens []string, i int, registry *SyntaxRegistry) ParseResult {
	token, exists := tokenAt(tokens, i)
	if !exists || token == ")" || token == ";" || token == "}" {
		return ParseResult{Node: &LiteralNode{Type: NodeLiteral, Value: ""}, NewIndex: i}
	}
	if isLoopVarToken(token) {
		return parseLoopVarOrAssignment(tokens, i, registry)
	}
	if token == "(" {
		innerResult := parseStarExpression(tokens, i+1, registry, 0)
		newIndex := innerResult.NewIndex
		if next, ok := tokenAt(tokens, newIndex); ok && next == ")" {
			newIndex++
		}
		return ParseResult{Node: innerResult.Node, NewIndex: newIndex}
	}
	if token == "+" || token == "-" {
		argResult := parseAtom(tokens, i+1, registry)
		return ParseResult{
			Node: &UnaryExpressionNode{
				Type:     NodeUnary,
				Operator: token,
				Argument: argResult.Node,
			},
			NewIndex: argResult.NewIndex,
		}
	}
	if strings.HasPrefix(token, "__TEMPLATE__:") {
		content := strings.TrimPrefix(token, "__TEMPLATE__:")
		return ParseResult{
			Node:     parseTemplateString(unescapeTemplateContent(content), registry),
			NewIndex: i + 1,
		}
	}
	if strings.HasPrefix(token, "__ARRAY__:") {
		return parseArrayLiteralToken(tokens, i, registry)
	}
	if definition, ok := registry.Get(token); ok {
		return definition.Handler(tokens, i, registry)
	}
	return parseLiteral(tokens, i)
}

func parseStarExpression(tokens []string, i int, registry *SyntaxRegistry, minPrecedence int) ParseResult {
	leftResult := parseAtom(tokens, i, registry)
	left := leftResult.Node
	currentIndex := leftResult.NewIndex

	for {
		token, ok := tokenAt(tokens, currentIndex)
		if !ok || token == "" || token == ")" || token == ":" || token == ";" || token == "}" {
			break
		}
		if token == "?" {
			if minPrecedence > 1 {
				break
			}
			currentIndex++
			var consequent Node
			hasAlternate := false
			if next, ok := tokenAt(tokens, currentIndex); ok && next == ":" {
				consequent = &LiteralNode{Type: NodeLiteral, Value: ""}
				currentIndex++
				hasAlternate = true
			} else {
				consequentResult := parseStarExpression(tokens, currentIndex, registry, 0)
				consequent = consequentResult.Node
				currentIndex = consequentResult.NewIndex
				if next, ok := tokenAt(tokens, currentIndex); ok && next == ":" {
					currentIndex++
					hasAlternate = true
				}
			}
			var alternate Node = &LiteralNode{Type: NodeLiteral, Value: ""}
			if hasAlternate {
				alternateResult := parseStarExpression(tokens, currentIndex, registry, 0)
				currentIndex = alternateResult.NewIndex
				alternate = alternateResult.Node
			}
			left = &TernaryExpressionNode{
				Type:       NodeTernary,
				Test:       left,
				Consequent: consequent,
				Alternate:  alternate,
			}
			continue
		}
		if !isBinaryOperator(token) {
			break
		}
		precedence := getPrecedence(token)
		if precedence < minPrecedence {
			break
		}
		op := token
		nextMinPrecedence := precedence + 1
		currentIndex++
		rightResult := parseStarExpression(tokens, currentIndex, registry, nextMinPrecedence)
		left = &BinaryExpressionNode{
			Type:     NodeBinary,
			Operator: op,
			Left:     left,
			Right:    rightResult.Node,
		}
		currentIndex = rightResult.NewIndex
	}
	return ParseResult{Node: left, NewIndex: currentIndex}
}

func parseForLoop(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	i := currentIndex + 1
	if token, _ := tokenAt(tokens, i); strings.ToLower(token) != "for" {
		return ParseResult{Node: &LiteralNode{Type: NodeLiteral, Value: "[Loop error: invalid loop syntax]"}, NewIndex: currentIndex + 1}
	}
	i++
	loopVarToken, _ := tokenAt(tokens, i)
	if !isLoopVarToken(loopVarToken) {
		return ParseResult{Node: &LiteralNode{Type: NodeLiteral, Value: "[Loop error: invalid loop variable]"}, NewIndex: currentIndex + 1}
	}
	loopVar := loopVarToken[1:]
	i++

	bodyStart := findTopLevelToken(tokens, "{", i, len(tokens))
	if bodyStart == -1 {
		return ParseResult{Node: &LiteralNode{Type: NodeLiteral, Value: "[Loop error: missing loop body]"}, NewIndex: currentIndex + 1}
	}
	braceDepth := 1
	bodyEnd := bodyStart + 1
	for bodyEnd < len(tokens) && braceDepth > 0 {
		if tokens[bodyEnd] == "{" {
			braceDepth++
		} else if tokens[bodyEnd] == "}" {
			braceDepth--
		}
		bodyEnd++
	}
	if braceDepth != 0 {
		return ParseResult{Node: &LiteralNode{Type: NodeLiteral, Value: "[Loop error: unclosed loop body]"}, NewIndex: currentIndex + 1}
	}
	bodyTokens := tokens[bodyStart+1 : bodyEnd-1]
	body := parseTokensToNodes(bodyTokens, registry)
	modeToken := ""
	if token, ok := tokenAt(tokens, i); ok {
		modeToken = strings.ToLower(token)
	}

	var loopNode *ForLoopNode
	if modeToken == "in" {
		iterableTokens := sliceTokens(tokens, i+1, bodyStart)
		iterable := parseTokensToSingleNode(iterableTokens, registry)
		loopNode = &ForLoopNode{
			Type:     NodeForLoop,
			LoopVar:  loopVar,
			Mode:     "foreach",
			Iterable: iterable,
			Body:     body,
		}
	} else {
		firstSemi := findTopLevelToken(tokens, ";", i, bodyStart)
		secondSemi := -1
		if firstSemi != -1 {
			secondSemi = findTopLevelToken(tokens, ";", firstSemi+1, bodyStart)
		}
		if firstSemi == -1 || secondSemi == -1 {
			return ParseResult{Node: &LiteralNode{Type: NodeLiteral, Value: "[Loop error: invalid range loop syntax]"}, NewIndex: currentIndex + 1}
		}
		init := parseTokensToSingleNode(sliceTokens(tokens, i-1, firstSemi), registry)
		condition := parseTokensToSingleNode(sliceTokens(tokens, firstSemi+1, secondSemi), registry)
		update := parseTokensToSingleNode(sliceTokens(tokens, secondSemi+1, bodyStart), registry)
		loopNode = &ForLoopNode{
			Type:      NodeForLoop,
			LoopVar:   loopVar,
			Mode:      "range",
			Init:      init,
			Condition: condition,
			Update:    update,
			Body:      body,
		}
	}

	newIndex := bodyEnd
	if token, ok := tokenAt(tokens, newIndex); ok && token == ")" {
		newIndex++
	}
	return ParseResult{Node: loopNode, NewIndex: newIndex}
}

func sliceTokens(tokens []string, start, end int) []string {
	if start < 0 {
		start = 0
	}
	if end > len(tokens) {
		end = len(tokens)
	}
	if start >= end {
		return []string{}
	}
	out := make([]string, end-start)
	copy(out, tokens[start:end])
	return out
}

func parseCompute(tokens []string, currentIndex int, registry *SyntaxRegistry) ParseResult {
	if token, _ := tokenAt(tokens, currentIndex+1); strings.ToLower(token) == "for" {
		return parseForLoop(tokens, currentIndex, registry)
	}
	result := parseStarExpression(tokens, currentIndex+1, registry, 0)
	i := result.NewIndex
	if token, ok := tokenAt(tokens, i); ok && token == ")" {
		i++
	}
	return ParseResult{Node: result.Node, NewIndex: i}
}

// Parse parses input with the default syntax registry.
func Parse(input string) AstParseResult {
	return ParseWithRegistry(input, defaultSyntaxRegistry)
}

// ParseToAst is an alias of Parse matching the baseline exported helper.
func ParseToAst(input string) AstParseResult {
	return Parse(input)
}

// ParseWithRegistry parses input using the supplied syntax registry.
func ParseWithRegistry(input string, registry *SyntaxRegistry) AstParseResult {
	if registry == nil {
		registry = defaultSyntaxRegistry
	}
	tokens, tokenizeErr := TokenizeWithRegistry(input, registry)
	if tokenizeErr != "" {
		return AstParseResult{Ast: &RootNode{Type: NodeRoot, Children: []Node{}}, Error: tokenizeErr}
	}
	children := make([]Node, 0)
	i := 0
	for i < len(tokens) {
		token := tokens[i]
		if definition, ok := registry.Get(token); ok {
			result := definition.Handler(tokens, i, registry)
			if lit, ok := result.Node.(*LiteralNode); !ok || lit.Value != "" {
				children = append(children, result.Node)
			}
			if result.NewIndex <= i {
				i++
			} else {
				i = result.NewIndex
			}
		} else if token == ")" || token == ";" || token == "}" {
			i++
		} else {
			result := parseExpression(tokens, i, registry)
			if lit, ok := result.Node.(*LiteralNode); !ok || lit.Value != "" {
				children = append(children, result.Node)
			}
			if result.NewIndex <= i {
				i++
			} else {
				i = result.NewIndex
			}
		}
	}
	return AstParseResult{Ast: &RootNode{Type: NodeRoot, Children: children}}
}
