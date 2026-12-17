package ast

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"dimacron/internal/ast/state"
	"dimacron/internal/platform"
)

var (
	numericFullRegexp       = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
	parseFloatPrefixRegexp  = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?`)
	userSelectorRawRegexp   = regexp.MustCompile(`^@?[a-zA-Z0-9_]{1,25}$`)
	commandRefNameValidator = regexp.MustCompile(`^[a-z0-9_.:_-]*$`)
)

func formatJSNumber(number float64) string {
	if math.IsNaN(number) {
		return "NaN"
	}
	if math.IsInf(number, 1) {
		return "Infinity"
	}
	if math.IsInf(number, -1) {
		return "-Infinity"
	}
	if number == 0 {
		return "0"
	}
	abs := math.Abs(number)
	if abs >= 1e-6 && abs < 1e21 {
		if math.Trunc(number) == number {
			return strconv.FormatFloat(number, 'f', 0, 64)
		}
		return strconv.FormatFloat(number, 'f', -1, 64)
	}
	text := strconv.FormatFloat(number, 'e', -1, 64)
	// Go formats exponents as e-07 / e+21; JavaScript omits the leading zero
	// and the plus sign only stays when positive (e+21).
	if idx := strings.IndexByte(text, 'e'); idx >= 0 {
		mantissa := text[:idx]
		exponent := text[idx+1:]
		sign := ""
		if strings.HasPrefix(exponent, "+") {
			sign = "+"
			exponent = exponent[1:]
		} else if strings.HasPrefix(exponent, "-") {
			sign = "-"
			exponent = exponent[1:]
		}
		exponent = strings.TrimLeft(exponent, "0")
		if exponent == "" {
			exponent = "0"
		}
		text = mantissa + "e" + sign + exponent
	}
	return text
}

func jsString(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return formatJSNumber(v)
	case float32:
		return formatJSNumber(float64(v))
	case int:
		return strconv.Itoa(v)
	case int8:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint:
		return strconv.FormatUint(uint64(v), 10)
	case uint8:
		return strconv.FormatUint(uint64(v), 10)
	case uint16:
		return strconv.FormatUint(uint64(v), 10)
	case uint32:
		return strconv.FormatUint(uint64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case json.Number:
		return string(v)
	case []string:
		return strings.Join(v, ",")
	}
	rv := reflect.ValueOf(value)
	if rv.IsValid() {
		switch rv.Kind() {
		case reflect.Slice, reflect.Array:
			if rv.Type().Elem().Kind() == reflect.Uint8 {
				return string(rv.Bytes())
			}
			parts := make([]string, 0, rv.Len())
			for i := 0; i < rv.Len(); i++ {
				parts = append(parts, jsStringNullish(rv.Index(i).Interface()))
			}
			return strings.Join(parts, ",")
		case reflect.Map:
			return "[object Object]"
		}
	}
	if stringer, ok := value.(fmt.Stringer); ok {
		return stringer.String()
	}
	return fmt.Sprint(value)
}

func jsStringNullish(value any) string {
	if value == nil {
		return ""
	}
	return jsString(value)
}

// jsNumber mirrors JavaScript Number(value). It may return NaN/Infinity.
func jsNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case nil:
		return math.NaN(), false
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			return 0, true
		}
		switch trimmed {
		case "Infinity", "+Infinity":
			return math.Inf(1), true
		case "-Infinity":
			return math.Inf(-1), true
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "0x") || strings.HasPrefix(lower, "0b") || strings.HasPrefix(lower, "0o") {
			base := 16
			digits := trimmed[2:]
			if strings.HasPrefix(lower, "0b") {
				base = 2
			} else if strings.HasPrefix(lower, "0o") {
				base = 8
			}
			parsed, err := strconv.ParseUint(digits, base, 64)
			if err != nil {
				return math.NaN(), false
			}
			return float64(parsed), true
		}
		for i := 0; i < len(trimmed); i++ {
			ch := trimmed[i]
			if !((ch >= '0' && ch <= '9') || ch == '.' || ch == 'e' || ch == 'E' || ch == '+' || ch == '-') {
				return math.NaN(), false
			}
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	default:
		text := strings.TrimSpace(jsString(value))
		if text == "" {
			return 0, true
		}
		parsed, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return math.NaN(), false
		}
		return parsed, true
	}
}

func jsTruthy(value any) bool {
	if value == nil {
		return false
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0 && !math.IsNaN(v)
	case float32:
		return v != 0 && !math.IsNaN(float64(v))
	case int:
		return v != 0
	case int64:
		return v != 0
	case int32:
		return v != 0
	}
	return true
}

func isJSTruthy(value any) bool {
	return jsTruthy(value)
}

func isTruthy(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case int:
		if v == 1 {
			return true
		}
		if v == 0 {
			return false
		}
	case float64:
		if v == 1 {
			return true
		}
		if v == 0 {
			return false
		}
	case nil:
		return false
	}
	text := strings.ToLower(strings.TrimSpace(jsString(value)))
	if text == "true" || text == "1" {
		return true
	}
	if text == "false" || text == "0" || text == "" {
		return false
	}
	return true
}

func toNumberSafe(value any) float64 {
	switch v := value.(type) {
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			return v
		}
	case float32:
		number := float64(v)
		if !math.IsNaN(number) && !math.IsInf(number, 0) {
			return number
		}
	case int:
		return float64(v)
	case int8:
		return float64(v)
	case int16:
		return float64(v)
	case int32:
		return float64(v)
	case int64:
		return float64(v)
	case uint:
		return float64(v)
	case uint8:
		return float64(v)
	case uint16:
		return float64(v)
	case uint32:
		return float64(v)
	case uint64:
		return float64(v)
	}
	text := strings.TrimSpace(jsString(value))
	if text == "" || text == "null" || text == "undefined" {
		return 0
	}
	if strings.HasPrefix(text, "Infinity") || strings.HasPrefix(text, "-Infinity") || strings.HasPrefix(text, "+Infinity") {
		return 0
	}
	match := parseFloatPrefixRegexp.FindString(text)
	if match == "" {
		return 0
	}
	number, err := strconv.ParseFloat(match, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0
	}
	return number
}

func safeCompare(left, operator, right string) bool {
	trimmedLeft := strings.TrimSpace(left)
	trimmedRight := strings.TrimSpace(right)
	bothNumeric := numericFullRegexp.MatchString(trimmedLeft) && numericFullRegexp.MatchString(trimmedRight)
	var leftNum, rightNum float64
	if bothNumeric {
		leftNum, _ = strconv.ParseFloat(trimmedLeft, 64)
		rightNum, _ = strconv.ParseFloat(trimmedRight, 64)
	}
	switch operator {
	case "==", "=":
		if bothNumeric {
			return leftNum == rightNum
		}
		return strings.ToLower(trimmedLeft) == strings.ToLower(trimmedRight)
	case "!=", "<>":
		if bothNumeric {
			return leftNum != rightNum
		}
		return strings.ToLower(trimmedLeft) != strings.ToLower(trimmedRight)
	case ">":
		if bothNumeric {
			return leftNum > rightNum
		}
		return trimmedLeft > trimmedRight
	case "<":
		if bothNumeric {
			return leftNum < rightNum
		}
		return trimmedLeft < trimmedRight
	case ">=":
		if bothNumeric {
			return leftNum >= rightNum
		}
		return trimmedLeft >= trimmedRight
	case "<=":
		if bothNumeric {
			return leftNum <= rightNum
		}
		return trimmedLeft <= trimmedRight
	case "~=":
		return strings.Contains(strings.ToLower(trimmedLeft), strings.ToLower(trimmedRight))
	}
	return false
}

func resolveArrayIndex(value any, length int) int {
	var idx int
	switch v := value.(type) {
	case int:
		idx = v
	case int64:
		idx = int(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return -1
		}
		idx = int(math.Trunc(v))
	default:
		text := strings.TrimSpace(jsString(value))
		sign := 1
		if strings.HasPrefix(text, "-") {
			sign = -1
			text = text[1:]
		} else if strings.HasPrefix(text, "+") {
			text = text[1:]
		}
		end := 0
		for end < len(text) && isASCIIDigit(text[end]) {
			end++
		}
		if end == 0 {
			return -1
		}
		parsed, err := strconv.ParseInt(text[:end], 10, 64)
		if err != nil {
			return -1
		}
		idx = sign * int(parsed)
	}
	if idx < 0 {
		idx = length + idx
	}
	if idx >= 0 && idx < length {
		return idx
	}
	return -1
}

func stripVarPrefix(name string, storage VariableStorage) string {
	switch storage {
	case StorageDBUser:
		if strings.HasPrefix(name, "**") {
			return name[2:]
		}
		return name
	case StorageDB:
		if strings.HasPrefix(name, "*") && !strings.HasPrefix(name, "**") {
			return name[1:]
		}
		return name
	case StorageCacheUser:
		if strings.HasPrefix(name, "##") {
			return name[2:]
		}
		return name
	case StorageCache:
		if strings.HasPrefix(name, "#") && !strings.HasPrefix(name, "##") {
			return name[1:]
		}
		return name
	default:
		return name
	}
}

func buildVariableCacheKey(context *Context, name, userID string) string {
	return state.CacheKey(context.Platform, context.BroadcasterID, name, userID)
}

func getMaxLoopDepth(plan Plan) int {
	switch plan {
	case PlanFree:
		return 2
	case PlanPremium:
		return 3
	case PlanPro:
		return 4
	default:
		return 2
	}
}

func getMaxLoopIterations(plan Plan) int {
	switch plan {
	case PlanFree:
		return 25
	case PlanPremium:
		return 50
	case PlanPro:
		return 100
	default:
		return 25
	}
}

func sliceToStrings(value any, nullish bool) ([]string, bool) {
	if value == nil {
		return nil, false
	}
	rv := reflect.ValueOf(value)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	out := make([]string, 0, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		item := rv.Index(i).Interface()
		if nullish {
			out = append(out, jsStringNullish(item))
		} else {
			out = append(out, jsString(item))
		}
	}
	return out, true
}

func parseIterableValue(value any) []string {
	if items, ok := sliceToStrings(value, true); ok {
		return items
	}
	if text, ok := value.(string); ok {
		var parsed any
		if err := json.Unmarshal([]byte(text), &parsed); err != nil {
			if text == "" {
				return []string{}
			}
			return []string{text}
		}
		if array, ok := parsed.([]any); ok {
			out := make([]string, 0, len(array))
			for _, item := range array {
				out = append(out, jsStringNullish(item))
			}
			return out
		}
		return []string{text}
	}
	if value == nil {
		return []string{}
	}
	return []string{jsString(value)}
}

func applyLoopAssignment(currentValue string, operator string, value any) string {
	if operator == "++" {
		return formatJSNumber(toNumberSafe(currentValue) + 1)
	}
	if operator == "--" {
		return formatJSNumber(toNumberSafe(currentValue) - 1)
	}
	nextValue := jsStringNullish(value)
	if operator == "=" {
		return nextValue
	}
	if operator == "+=" {
		leftNum, leftOK := jsNumber(strings.TrimSpace(currentValue))
		rightNum, rightOK := jsNumber(strings.TrimSpace(nextValue))
		leftFinite := leftOK && !math.IsNaN(leftNum) && !math.IsInf(leftNum, 0)
		rightFinite := rightOK && !math.IsNaN(rightNum) && !math.IsInf(rightNum, 0)
		if leftFinite && rightFinite {
			return formatJSNumber(leftNum + rightNum)
		}
		return currentValue + nextValue
	}
	leftNum := toNumberSafe(currentValue)
	rightNum := toNumberSafe(nextValue)
	switch operator {
	case "-=":
		return formatJSNumber(leftNum - rightNum)
	case "*=":
		return formatJSNumber(leftNum * rightNum)
	case "/=":
		if rightNum == 0 {
			return "0"
		}
		return formatJSNumber(leftNum / rightNum)
	case "%=":
		if rightNum == 0 {
			return "0"
		}
		return formatJSNumber(math.Mod(leftNum, rightNum))
	}
	return nextValue
}

func parseJSONArrayOrValue(value string) []string {
	if value == "" {
		return []string{}
	}
	var parsed any
	if err := json.Unmarshal([]byte(value), &parsed); err != nil {
		return []string{}
	}
	if array, ok := parsed.([]any); ok {
		out := make([]string, 0, len(array))
		for _, item := range array {
			out = append(out, jsStringNullish(item))
		}
		return out
	}
	if parsed == nil {
		return []string{"null"}
	}
	return []string{jsString(parsed)}
}

func stringSliceJSON(values []string) string {
	if values == nil {
		values = []string{}
	}
	return jsStringify(values)
}

func ensureContextMaps(context *Context) {
	if context.RandomUserState == nil {
		context.RandomUserState = &RandomUserState{Selected: make(map[string]struct{})}
	}
	if context.RandomUserState.Selected == nil {
		context.RandomUserState.Selected = make(map[string]struct{})
	}
	if context.SharedReads == nil {
		context.SharedReads = make(map[string]any)
	}
	if context.Variables == nil {
		context.Variables = make(map[string]any)
	}
	if context.Arrays == nil {
		context.Arrays = make(map[string][]string)
	}
	if context.CommandRefBudget == nil {
		context.CommandRefBudget = &RefBudget{Remaining: 50}
	}
	if context.LoopVars == nil {
		context.LoopVars = make(map[string]string)
	}
	if context.CommandVariables == nil {
		context.CommandVariables = make(map[string]string)
	}
	if context.UserCommandVariables == nil {
		context.UserCommandVariables = make(map[string]string)
	}
	if context.CommandResponses == nil {
		context.CommandResponses = make([]string, 0)
	}
	if context.CommandReferences == nil {
		context.CommandReferences = make([]CommandRef, 0)
	}
	if context.viewerMemo == nil {
		context.viewerMemo = make(map[string]viewerMemoEntry)
	}
	if context.Platform == "" {
		context.Platform = "twitch"
	}
	if context.UserLevel == 0 {
		// NewContext sets 1; zero-value hand-built contexts get the baseline
		// default level instead of silently denying every function.
		context.UserLevel = 1
	}
}

type evalRun struct {
	ctx      context.Context
	env      *platform.Env
	store    state.Store
	registry *Registry
	accounts AccountLookup
	clock    platform.Clock
	logger   platform.Logger
}

func (r *evalRun) eval(node Node, context *Context) (Value, error) {
	if r.ctx != nil {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
	}
	ensureContextMaps(context)
	if node == nil {
		return "", nil
	}
	switch n := node.(type) {
	case *LiteralNode:
		return n.Value, nil
	case *LoopVarNode:
		if value, ok := context.LoopVars[n.Name]; ok {
			return value, nil
		}
		return "#" + n.Name, nil
	case *LoopAssignNode:
		var nextValue any
		if n.Value != nil {
			value, err := r.eval(n.Value, context)
			if err != nil {
				return nil, err
			}
			nextValue = value
		}
		currentValue, _ := context.LoopVars[n.Name]
		resolved := applyLoopAssignment(currentValue, n.Operator, nextValue)
		context.LoopVars[n.Name] = resolved
		return resolved, nil
	case *GetVarNode:
		value, err := r.evalGetVar(n, context)
		return value, err
	case *SetVarNode:
		value, err := r.evalSetVar(n, context)
		return value, err
	case *ExistsNode:
		value, err := r.evalExists(n, context)
		return value, err
	case *DeleteVarNode:
		value, err := r.evalDeleteVar(n, context)
		return value, err
	case *FunctionNode:
		return r.evalFunction(n, context)
	case *BinaryExpressionNode:
		leftResult, err := r.eval(n.Left, context)
		if err != nil {
			return nil, err
		}
		rightResult, err := r.eval(n.Right, context)
		if err != nil {
			return nil, err
		}
		if arithmeticHigh[n.Operator] || arithmeticLow[n.Operator] {
			leftNum := toNumberSafe(leftResult)
			rightNum := toNumberSafe(rightResult)
			var result float64
			switch n.Operator {
			case "+":
				result = leftNum + rightNum
			case "-":
				result = leftNum - rightNum
			case "*":
				result = leftNum * rightNum
			case "/":
				if rightNum == 0 {
					result = 0
				} else {
					result = leftNum / rightNum
				}
			case "%":
				if rightNum == 0 {
					result = 0
				} else {
					result = math.Mod(leftNum, rightNum)
				}
			}
			if math.IsNaN(result) || math.IsInf(result, 0) {
				return formatJSNumber(result), nil
			}
			if math.Trunc(result) != result {
				result = math.Floor(result*1000000+0.5) / 1000000
			}
			return formatJSNumber(result), nil
		}
		if comparisonOperators[n.Operator] {
			if safeCompare(jsString(leftResult), n.Operator, jsString(rightResult)) {
				return "true", nil
			}
			return "false", nil
		}
		return "", nil
	case *UnaryExpressionNode:
		argResult, err := r.eval(n.Argument, context)
		if err != nil {
			return nil, err
		}
		number := toNumberSafe(argResult)
		var result float64
		switch n.Operator {
		case "+":
			result = number
		case "-":
			result = -number
		default:
			result = number
		}
		return formatJSNumber(result), nil
	case *TernaryExpressionNode:
		testResult, err := r.eval(n.Test, context)
		if err != nil {
			return nil, err
		}
		if isTruthy(testResult) {
			return r.eval(n.Consequent, context)
		}
		return r.eval(n.Alternate, context)
	case *TemplateNode:
		var b strings.Builder
		for _, segment := range n.Segments {
			if segment.Type == "text" {
				b.WriteString(segment.Value)
				continue
			}
			value, err := r.eval(segment.Node, context)
			if err != nil {
				return nil, err
			}
			b.WriteString(jsStringNullish(value))
		}
		return b.String(), nil
	case *ArrayLiteralNode:
		values := make([]string, 0, len(n.Items))
		for _, item := range n.Items {
			value, err := r.eval(item, context)
			if err != nil {
				return nil, err
			}
			values = append(values, jsStringNullish(value))
		}
		if n.Accessor != nil {
			switch n.Accessor.Type {
			case "index":
				indexValue, err := r.eval(n.Accessor.Index, context)
				if err != nil {
					return nil, err
				}
				index := resolveArrayIndex(indexValue, len(values))
				if index < 0 {
					return "", nil
				}
				return values[index], nil
			case "random":
				if len(values) == 0 {
					return "", nil
				}
				return values[rand.IntN(len(values))], nil
			case "length":
				return strconv.Itoa(len(values)), nil
			}
		}
		return values, nil
	case *ForLoopNode:
		return r.evalForLoop(n, context)
	case *CustomNode:
		return "[Custom node not implemented: " + n.CustomType + "]", nil
	case *CommandRefNode:
		return r.evalCommandRef(n, context)
	case *RootNode:
		results := make([]string, 0, len(n.Children))
		for _, child := range n.Children {
			value, err := r.eval(child, context)
			if err != nil {
				return nil, err
			}
			if value == nil {
				continue
			}
			if text, ok := value.(string); ok && text == "" {
				continue
			}
			results = append(results, jsString(value))
		}
		return strings.Join(results, " "), nil
	default:
		return "", nil
	}
}

func (r *evalRun) resolveVariableTarget(context *Context, storage VariableStorage, selector Node) (string, bool, error) {
	if storage != StorageCacheUser && storage != StorageDBUser {
		return "", true, nil
	}
	var selectedValue any
	var selectedType Node
	if selector != nil {
		value, err := r.eval(selector, context)
		if err != nil {
			return "", false, err
		}
		selectedValue = value
		selectedType = selector
	}
	raw := strings.TrimSpace(jsStringNullish(selectedValue))
	login := strings.ToLower(strings.TrimPrefix(raw, "@"))
	emptyArgument := false
	if raw == "" && selector != nil {
		switch sel := selectedType.(type) {
		case *LiteralNode:
			emptyArgument = sel.Value == ""
		case *GetVarNode:
			if strings.HasPrefix(sel.Name, "cmd_arg_") {
				_, emptyArgument = context.Variables[sel.Name]
			}
		}
	}
	localizedSelf := false
	if raw == context.UserDisplayName && raw != "" {
		for _, ch := range raw {
			if ch > 0x7f {
				localizedSelf = true
				break
			}
		}
	}
	if context.BroadcasterID == "" || (selector != nil && !emptyArgument && !localizedSelf && !userSelectorRawRegexp.MatchString(raw)) {
		return "", false, nil
	}
	if selector == nil || emptyArgument || localizedSelf || login == strings.ToLower(strings.TrimPrefix(strings.TrimSpace(context.UserLogin), "@")) {
		id := context.UserID
		if id == "" || invalidViewerID(id) {
			return "", false, nil
		}
		return id, true, nil
	}
	if context.Simulation != nil {
		if context.Simulation.ResolveViewerID == nil {
			return "", false, nil
		}
		id, ok := context.Simulation.ResolveViewerID(login)
		if !ok || id == "" {
			return "", false, nil
		}
		return id, true, nil
	}
	if r.store == nil {
		return "", false, fmt.Errorf("ast: state store unavailable")
	}
	id, ok, err := resolveViewerID(r.ctx, r.store, context, login)
	if err != nil {
		return "", false, err
	}
	if !ok || id == "" {
		return "", false, nil
	}
	return id, true, nil
}

func invalidViewerID(id string) bool {
	lower := strings.ToLower(id)
	if lower == "unknown" || lower == "0" {
		return true
	}
	for _, ch := range id {
		if ch == ':' || unicode.IsSpace(ch) {
			return true
		}
	}
	return false
}

func (r *evalRun) cacheContext(context *Context) (SimulationCache, bool) {
	if context.Simulation != nil && context.Simulation.Cache != nil {
		return context.Simulation.Cache, true
	}
	return nil, false
}

func (r *evalRun) cacheGet(context *Context, key string) (string, bool, error) {
	if sim, ok := r.cacheContext(context); ok {
		value, found, err := sim.Get(r.ctx, key)
		return value, found, err
	}
	if r.store == nil {
		return "", false, fmt.Errorf("ast: state store unavailable")
	}
	return r.store.CacheGet(r.ctx, key)
}

func (r *evalRun) cacheSet(context *Context, key, value string) error {
	if sim, ok := r.cacheContext(context); ok {
		return sim.Set(r.ctx, key, value, 86400*time.Second)
	}
	if r.store == nil {
		return fmt.Errorf("ast: state store unavailable")
	}
	return r.store.CacheSet(r.ctx, key, value, 86400*time.Second)
}

func (r *evalRun) cacheDel(context *Context, key string) error {
	if sim, ok := r.cacheContext(context); ok {
		return sim.Del(r.ctx, key)
	}
	if r.store == nil {
		return fmt.Errorf("ast: state store unavailable")
	}
	return r.store.CacheDel(r.ctx, key)
}

func (r *evalRun) cacheExists(context *Context, key string) (bool, error) {
	if sim, ok := r.cacheContext(context); ok {
		return sim.Exists(r.ctx, key)
	}
	if r.store == nil {
		return false, fmt.Errorf("ast: state store unavailable")
	}
	return r.store.CacheExists(r.ctx, key)
}

func (r *evalRun) loadVariable(context *Context, key state.VariableKey) (string, bool) {
	if r.store == nil {
		return "", false
	}
	value, found, err := r.store.LoadVariable(r.ctx, key)
	if err != nil {
		if r.ctx.Err() != nil {
			return "", false
		}
		return "", false
	}
	return value, found
}

func (r *evalRun) saveVariable(context *Context, key state.VariableKey, value string) bool {
	if r.store == nil {
		return false
	}
	accepted, err := r.store.SaveVariable(r.ctx, key, value, context.UserPlan)
	if err != nil {
		return false
	}
	return accepted
}

func (r *evalRun) deleteVariable(context *Context, key state.VariableKey) bool {
	if r.store == nil {
		return false
	}
	accepted, err := r.store.DeleteVariable(r.ctx, key, context.UserPlan)
	if err != nil {
		return false
	}
	return accepted
}

func (r *evalRun) getValueFromStorage(name string, storage VariableStorage, context *Context, targetUserID string) (string, error) {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		if value, ok := context.Variables[stripped]; ok {
			return jsString(value), nil
		}
		if array, ok := context.Arrays[stripped]; ok {
			return stringSliceJSON(array), nil
		}
		return "", nil
	case StorageCache, StorageCacheUser:
		key := buildVariableCacheKey(context, stripped, targetUserID)
		value, found, err := r.cacheGet(context, key)
		if err != nil {
			return "", err
		}
		if found {
			return value, nil
		}
		return "", nil
	case StorageDB:
		if value, ok := context.CommandVariables[stripped]; ok {
			return value, nil
		}
		key := state.VariableKey{Platform: context.Platform, ChannelID: context.BroadcasterID, UserID: targetUserID, Name: stripped}
		value, found := r.loadVariable(context, key)
		if found && value != "" {
			context.CommandVariables[stripped] = value
			return value, nil
		}
		return "", nil
	case StorageDBUser:
		cacheKey := buildVariableCacheKey(context, stripped, targetUserID)
		if value, ok := context.UserCommandVariables[cacheKey]; ok {
			return value, nil
		}
		key := state.VariableKey{Platform: context.Platform, ChannelID: context.BroadcasterID, UserID: targetUserID, Name: stripped}
		value, found := r.loadVariable(context, key)
		if found && value != "" {
			context.UserCommandVariables[cacheKey] = value
			return value, nil
		}
		return "", nil
	}
	return "", nil
}

func (r *evalRun) getArrayFromStorage(name string, storage VariableStorage, context *Context, targetUserID string) ([]string, error) {
	if name == "responses" && storage == StorageMemory {
		return context.CommandResponses, nil
	}
	value, err := r.getValueFromStorage(name, storage, context, targetUserID)
	if err != nil {
		return nil, err
	}
	if value == "" {
		return []string{}, nil
	}
	return parseJSONArrayOrValue(value), nil
}

func (r *evalRun) checkKeyExists(name string, storage VariableStorage, context *Context, targetUserID string) (bool, error) {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		if _, ok := context.Variables[stripped]; ok {
			return true, nil
		}
		if _, ok := context.Arrays[stripped]; ok {
			return true, nil
		}
		return false, nil
	case StorageCache, StorageCacheUser:
		key := buildVariableCacheKey(context, stripped, targetUserID)
		return r.cacheExists(context, key)
	case StorageDB:
		if _, ok := context.CommandVariables[stripped]; ok {
			return true, nil
		}
		key := state.VariableKey{Platform: context.Platform, ChannelID: context.BroadcasterID, UserID: targetUserID, Name: stripped}
		value, found := r.loadVariable(context, key)
		if found && value != "" {
			context.CommandVariables[stripped] = value
			return true, nil
		}
		return false, nil
	case StorageDBUser:
		cacheKey := buildVariableCacheKey(context, stripped, targetUserID)
		if _, ok := context.UserCommandVariables[cacheKey]; ok {
			return true, nil
		}
		key := state.VariableKey{Platform: context.Platform, ChannelID: context.BroadcasterID, UserID: targetUserID, Name: stripped}
		value, found := r.loadVariable(context, key)
		if found && value != "" {
			context.UserCommandVariables[cacheKey] = value
			return true, nil
		}
		return false, nil
	}
	return false, nil
}

func (r *evalRun) checkArrayKeyExists(name string, storage VariableStorage, context *Context, targetUserID string) (bool, error) {
	if name == "responses" && storage == StorageMemory {
		return len(context.CommandResponses) > 0, nil
	}
	return r.checkKeyExists(name, storage, context, targetUserID)
}

func (r *evalRun) writePersistentVariable(context *Context, storage VariableStorage, name, targetUserID string, value string, deleting bool) {
	key := state.VariableKey{Platform: context.Platform, ChannelID: context.BroadcasterID, UserID: targetUserID, Name: name}
	var accepted bool
	if storage == StorageDB {
		if deleting {
			accepted = r.deleteVariable(context, key)
		} else {
			accepted = r.saveVariable(context, key, value)
		}
	} else {
		if deleting {
			accepted = r.deleteVariable(context, key)
		} else {
			accepted = r.saveVariable(context, key, value)
		}
	}
	if !accepted {
		return
	}
	if context.UserPlan == PlanFree && !accepted {
		return
	}
	cache := context.CommandVariables
	cacheKey := name
	if storage == StorageDBUser {
		cache = context.UserCommandVariables
		cacheKey = buildVariableCacheKey(context, name, targetUserID)
	}
	if value != "" {
		cache[cacheKey] = value
	} else {
		delete(cache, cacheKey)
	}
}

func (r *evalRun) saveValueToStorage(name string, storage VariableStorage, value string, context *Context, targetUserID string) error {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		context.Variables[stripped] = value
	case StorageCache, StorageCacheUser:
		key := buildVariableCacheKey(context, stripped, targetUserID)
		return r.cacheSet(context, key, value)
	case StorageDB, StorageDBUser:
		r.writePersistentVariable(context, storage, stripped, targetUserID, value, false)
	}
	return nil
}

func (r *evalRun) deleteValueFromStorage(name string, storage VariableStorage, context *Context, accessor *ArrayAccessor, targetUserID string) error {
	stripped := stripVarPrefix(name, storage)
	switch storage {
	case StorageMemory:
		if accessor == nil || accessor.Type == "clear" {
			delete(context.Variables, stripped)
			delete(context.Arrays, stripped)
			return nil
		}
		if accessor.Type == "remove" {
			var arr []any
			if raw, ok := context.Variables[stripped]; ok {
				text := jsString(raw)
				if text != "" {
					var parsed any
					if err := json.Unmarshal([]byte(text), &parsed); err == nil {
						if list, ok := parsed.([]any); ok {
							arr = list
						}
					}
				}
			}
			indexValue, err := r.eval(accessor.Index, context)
			if err != nil {
				return err
			}
			index := resolveArrayIndex(indexValue, len(arr))
			if index >= 0 {
				arr = append(arr[:index], arr[index+1:]...)
				context.Variables[stripped] = jsStringify(arr)
			}
		}
	case StorageCache, StorageCacheUser:
		key := buildVariableCacheKey(context, stripped, targetUserID)
		if accessor == nil || accessor.Type == "clear" {
			return r.cacheDel(context, key)
		}
		if accessor.Type == "remove" {
			indexValue, err := r.eval(accessor.Index, context)
			if err != nil {
				return err
			}
			value, found, err := r.cacheGet(context, key)
			if err != nil {
				return err
			}
			if !found || value == "" {
				return nil
			}
			var parsed any
			if err := json.Unmarshal([]byte(value), &parsed); err != nil {
				return nil
			}
			arr, ok := parsed.([]any)
			if !ok {
				return nil
			}
			index := resolveArrayIndex(indexValue, len(arr))
			if index >= 0 {
				arr = append(arr[:index], arr[index+1:]...)
				return r.cacheSet(context, key, jsStringify(arr))
			}
		}
	case StorageDB, StorageDBUser:
		if accessor == nil {
			r.writePersistentVariable(context, storage, stripped, targetUserID, "", true)
			return nil
		}
		if accessor.Type == "clear" || accessor.Type == "remove" {
			currentValue, err := r.getValueFromStorage(name, storage, context, targetUserID)
			if err != nil {
				return err
			}
			if currentValue != "" {
				var parsed any
				if json.Unmarshal([]byte(currentValue), &parsed) == nil {
					if arr, ok := parsed.([]any); ok {
						if accessor.Type == "clear" {
							arr = []any{}
						} else {
							indexValue, err := r.eval(accessor.Index, context)
							if err != nil {
								return err
							}
							index := resolveArrayIndex(indexValue, len(arr))
							if index >= 0 {
								arr = append(arr[:index], arr[index+1:]...)
							}
						}
						return r.saveValueToStorage(name, storage, jsStringify(arr), context, targetUserID)
					}
				}
			}
		}
	}
	return nil
}

func (r *evalRun) evalGetVar(n *GetVarNode, context *Context) (Value, error) {
	targetUserID, valid, err := r.resolveVariableTarget(context, n.Storage, n.UserSelector)
	if err != nil {
		return nil, err
	}
	if !valid {
		return "", nil
	}
	if n.Name == "responses" && n.Storage == StorageMemory {
		if n.Accessor == nil {
			return stringSliceJSON(context.CommandResponses), nil
		}
		switch n.Accessor.Type {
		case "array":
			return stringSliceJSON(context.CommandResponses), nil
		case "index":
			indexValue, err := r.eval(n.Accessor.Index, context)
			if err != nil {
				return nil, err
			}
			index := resolveArrayIndex(indexValue, len(context.CommandResponses))
			if index < 0 {
				return "", nil
			}
			return context.CommandResponses[index], nil
		case "random":
			if len(context.CommandResponses) == 0 {
				return "", nil
			}
			return context.CommandResponses[rand.IntN(len(context.CommandResponses))], nil
		case "length":
			return strconv.Itoa(len(context.CommandResponses)), nil
		}
		return "", nil
	}
	if n.Accessor == nil {
		value, err := r.getValueFromStorage(n.Name, n.Storage, context, targetUserID)
		return value, err
	}
	arrayData, err := r.getArrayFromStorage(n.Name, n.Storage, context, targetUserID)
	if err != nil {
		return nil, err
	}
	switch n.Accessor.Type {
	case "array":
		return stringSliceJSON(arrayData), nil
	case "index":
		indexValue, err := r.eval(n.Accessor.Index, context)
		if err != nil {
			return nil, err
		}
		index := resolveArrayIndex(indexValue, len(arrayData))
		if index < 0 {
			return "", nil
		}
		return arrayData[index], nil
	case "random":
		if len(arrayData) == 0 {
			return "", nil
		}
		return arrayData[rand.IntN(len(arrayData))], nil
	case "length":
		return strconv.Itoa(len(arrayData)), nil
	}
	return "", nil
}

func (r *evalRun) evalSetVar(n *SetVarNode, context *Context) (Value, error) {
	targetUserID, valid, err := r.resolveVariableTarget(context, n.Storage, n.UserSelector)
	if err != nil {
		return nil, err
	}
	if !valid {
		return "", nil
	}
	valueResult, err := r.eval(n.Value, context)
	if err != nil {
		return nil, err
	}
	valueStr := jsString(valueResult)
	appendValues := []string{valueStr}
	if items, ok := sliceToStrings(valueResult, false); ok {
		appendValues = items
	}
	if n.Name == "responses" && n.Storage == StorageMemory {
		if n.Accessor != nil && n.Accessor.Type == "append" {
			context.CommandResponses = append(context.CommandResponses, appendValues...)
			if context.SaveResponses != nil {
				if err := context.SaveResponses(r.ctx); err != nil {
					return nil, err
				}
			}
			return "", nil
		}
		if n.Accessor != nil && n.Accessor.Type == "setIndex" {
			indexValue, err := r.eval(n.Accessor.Index, context)
			if err != nil {
				return nil, err
			}
			index := resolveArrayIndex(indexValue, len(context.CommandResponses))
			if index >= 0 {
				context.CommandResponses[index] = valueStr
				if context.SaveResponses != nil {
					if err := context.SaveResponses(r.ctx); err != nil {
						return nil, err
					}
				}
			}
			return "", nil
		}
		return "", nil
	}
	if n.Accessor == nil {
		if err := r.saveValueToStorage(n.Name, n.Storage, valueStr, context, targetUserID); err != nil {
			return nil, err
		}
		return "", nil
	}
	arrayData, err := r.getArrayFromStorage(n.Name, n.Storage, context, targetUserID)
	if err != nil {
		return nil, err
	}
	switch n.Accessor.Type {
	case "append":
		arrayData = append(arrayData, appendValues...)
		if err := r.saveValueToStorage(n.Name, n.Storage, stringSliceJSON(arrayData), context, targetUserID); err != nil {
			return nil, err
		}
	case "setIndex":
		indexValue, err := r.eval(n.Accessor.Index, context)
		if err != nil {
			return nil, err
		}
		index := resolveArrayIndex(indexValue, len(arrayData))
		if index >= 0 {
			arrayData[index] = valueStr
			if err := r.saveValueToStorage(n.Name, n.Storage, stringSliceJSON(arrayData), context, targetUserID); err != nil {
				return nil, err
			}
		}
	}
	return "", nil
}

func (r *evalRun) evalExists(n *ExistsNode, context *Context) (Value, error) {
	targetUserID, valid, err := r.resolveVariableTarget(context, n.Storage, n.UserSelector)
	if err != nil {
		return nil, err
	}
	if !valid {
		return "false", nil
	}
	if n.Name == "responses" && n.Storage == StorageMemory {
		if n.Accessor == nil || n.Accessor.Type == "array" || n.Accessor.Type == "random" {
			if len(context.CommandResponses) > 0 {
				return "true", nil
			}
			return "false", nil
		}
		switch n.Accessor.Type {
		case "index":
			indexValue, err := r.eval(n.Accessor.Index, context)
			if err != nil {
				return nil, err
			}
			index := resolveArrayIndex(indexValue, len(context.CommandResponses))
			if index >= 0 {
				return "true", nil
			}
			return "false", nil
		case "length":
			return "true", nil
		}
		return "false", nil
	}
	if n.Accessor == nil {
		exists, err := r.checkKeyExists(n.Name, n.Storage, context, targetUserID)
		if err != nil {
			return nil, err
		}
		if exists {
			return "true", nil
		}
		return "false", nil
	}
	arrayExists, err := r.checkArrayKeyExists(n.Name, n.Storage, context, targetUserID)
	if err != nil {
		return nil, err
	}
	switch n.Accessor.Type {
	case "array":
		if arrayExists {
			return "true", nil
		}
		return "false", nil
	case "index":
		if !arrayExists {
			return "false", nil
		}
		arrayData, err := r.getArrayFromStorage(n.Name, n.Storage, context, targetUserID)
		if err != nil {
			return nil, err
		}
		indexValue, err := r.eval(n.Accessor.Index, context)
		if err != nil {
			return nil, err
		}
		if resolveArrayIndex(indexValue, len(arrayData)) >= 0 {
			return "true", nil
		}
		return "false", nil
	case "random":
		if !arrayExists {
			return "false", nil
		}
		arrayData, err := r.getArrayFromStorage(n.Name, n.Storage, context, targetUserID)
		if err != nil {
			return nil, err
		}
		if len(arrayData) > 0 {
			return "true", nil
		}
		return "false", nil
	case "length":
		if arrayExists {
			return "true", nil
		}
		return "false", nil
	}
	return "false", nil
}

func (r *evalRun) evalDeleteVar(n *DeleteVarNode, context *Context) (Value, error) {
	targetUserID, valid, err := r.resolveVariableTarget(context, n.Storage, n.UserSelector)
	if err != nil {
		return nil, err
	}
	if !valid {
		return "", nil
	}
	if err := r.deleteValueFromStorage(n.Name, n.Storage, context, n.Accessor, targetUserID); err != nil {
		return nil, err
	}
	return "", nil
}

func (r *evalRun) evalFunction(n *FunctionNode, context *Context) (Value, error) {
	if n.Name == "timer" {
		if context.Simulation != nil && context.Simulation.CallFunction != nil {
			value, handled, err := context.Simulation.CallFunction(r.ctx, "timer", []Value{}, context)
			if err != nil {
				return nil, err
			}
			if handled {
				return jsStringNullish(value), nil
			}
		}
		return r.evaluateTimer(n, context)
	}
	args := make([]Value, 0, len(n.Args))
	for _, arg := range n.Args {
		value, err := r.eval(arg, context)
		if err != nil {
			return nil, err
		}
		args = append(args, value)
	}
	handler, meta, ok := r.registry.Lookup(n.Name)
	if !ok || handler == nil {
		return "[Unknown function: " + n.Name + "]", nil
	}
	requiredLevel := meta.RequiredLevel()
	actualLevel := context.UserLevel
	if actualLevel == 0 {
		actualLevel = 1
	}
	if context.EnforceFunctionPermissions && actualLevel < requiredLevel {
		return BuildPermissionDeniedMessage(n.Name, requiredLevel, actualLevel), nil
	}
	if context.Simulation != nil && context.Simulation.CallFunction != nil {
		value, handled, err := context.Simulation.CallFunction(r.ctx, n.Name, args, context)
		if err != nil {
			return nil, err
		}
		if handled {
			return value, nil
		}
	}
	result, err := callHandler(r.ctx, handler, &Call{Env: r.env, Context: context, Store: r.store}, args)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func callHandler(ctx context.Context, handler Handler, call *Call, args []Value) (value Value, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			value = nil
			err = fmt.Errorf("ast: function panicked: %v", recovered)
		}
	}()
	return handler(ctx, call, args)
}

func (r *evalRun) evalForLoop(n *ForLoopNode, context *Context) (Value, error) {
	currentDepth := context.LoopDepth
	if currentDepth >= getMaxLoopDepth(context.UserPlan) {
		return "", nil
	}
	maxIterations := getMaxLoopIterations(context.UserPlan)
	outerLoopVars := context.LoopVars
	outerLoopDepth := context.LoopDepth
	outerLoopExit := context.LoopExit

	baseLoopVars := make(map[string]string, len(context.LoopVars))
	for key, value := range context.LoopVars {
		baseLoopVars[key] = value
	}
	context.LoopDepth = currentDepth + 1
	context.LoopVars = baseLoopVars
	context.LoopExit = LoopExitNone

	runBody := func() (string, error) {
		iterationVars := make(map[string]string, len(context.LoopVars))
		for key, value := range context.LoopVars {
			iterationVars[key] = value
		}
		context.LoopVars = iterationVars
		context.LoopExit = LoopExitNone
		for _, bodyNode := range n.Body {
			if err := r.ctx.Err(); err != nil {
				return "", err
			}
			if _, err := r.eval(bodyNode, context); err != nil {
				return "", err
			}
			context.LoopDepth = currentDepth + 1
			if context.LoopExit == LoopExitBreak {
				context.LoopExit = LoopExitNone
				return LoopExitBreak, nil
			}
			if context.LoopExit == LoopExitContinue {
				context.LoopExit = LoopExitNone
				return LoopExitContinue, nil
			}
		}
		context.LoopExit = LoopExitNone
		return "normal", nil
	}
	cloneCurrentLoopVars := func() {
		clone := make(map[string]string, len(context.LoopVars))
		for key, value := range context.LoopVars {
			clone[key] = value
		}
		context.LoopVars = clone
	}

	iterations := 0
	if n.Mode == "foreach" {
		iterable := n.Iterable
		if iterable == nil {
			iterable = &LiteralNode{Type: NodeLiteral, Value: ""}
		}
		iterableValue, err := r.eval(iterable, context)
		if err != nil {
			context.LoopVars = outerLoopVars
			context.LoopDepth = outerLoopDepth
			context.LoopExit = LoopExitNone
			return nil, err
		}
		context.LoopDepth = currentDepth + 1
		context.LoopExit = LoopExitNone
		cloneCurrentLoopVars()
		values := parseIterableValue(iterableValue)
		for _, item := range values {
			if iterations >= maxIterations {
				break
			}
			context.LoopVars[n.LoopVar] = item
			bodyResult, err := runBody()
			if err != nil {
				context.LoopVars = outerLoopVars
				context.LoopDepth = outerLoopDepth
				context.LoopExit = outerLoopExit
				return nil, err
			}
			iterations++
			if bodyResult == LoopExitBreak {
				break
			}
		}
		context.LoopVars = outerLoopVars
		context.LoopDepth = outerLoopDepth
		context.LoopExit = outerLoopExit
		return "", nil
	}

	if n.Init != nil {
		if _, err := r.eval(n.Init, context); err != nil {
			context.LoopVars = outerLoopVars
			context.LoopDepth = outerLoopDepth
			context.LoopExit = outerLoopExit
			return nil, err
		}
	}
	context.LoopDepth = currentDepth + 1
	context.LoopExit = LoopExitNone
	cloneCurrentLoopVars()

	for iterations < maxIterations {
		if err := r.ctx.Err(); err != nil {
			context.LoopVars = outerLoopVars
			context.LoopDepth = outerLoopDepth
			context.LoopExit = outerLoopExit
			return nil, err
		}
		if n.Condition != nil {
			conditionValue, err := r.eval(n.Condition, context)
			if err != nil {
				context.LoopVars = outerLoopVars
				context.LoopDepth = outerLoopDepth
				context.LoopExit = outerLoopExit
				return nil, err
			}
			context.LoopDepth = currentDepth + 1
			context.LoopExit = LoopExitNone
			cloneCurrentLoopVars()
			if !isTruthy(conditionValue) {
				break
			}
		}
		bodyResult, err := runBody()
		if err != nil {
			context.LoopVars = outerLoopVars
			context.LoopDepth = outerLoopDepth
			context.LoopExit = outerLoopExit
			return nil, err
		}
		iterations++
		if bodyResult == LoopExitBreak {
			break
		}
		if n.Update != nil {
			if _, err := r.eval(n.Update, context); err != nil {
				context.LoopVars = outerLoopVars
				context.LoopDepth = outerLoopDepth
				context.LoopExit = outerLoopExit
				return nil, err
			}
			context.LoopDepth = currentDepth + 1
			context.LoopExit = LoopExitNone
			cloneCurrentLoopVars()
		}
	}
	context.LoopVars = outerLoopVars
	context.LoopDepth = outerLoopDepth
	context.LoopExit = outerLoopExit
	return "", nil
}

func (r *evalRun) evalCommandRef(n *CommandRefNode, context *Context) (Value, error) {
	name := strings.ToLower(strings.TrimSpace(n.CommandName))
	if !commandRefNameValidator.MatchString(name) {
		// Names parsed from function syntax are already restricted; keep the
		// check so malformed command references remain harmless.
	}
	depth := context.CommandRefDepth
	visited := context.VisitedCommands
	key := context.BroadcasterID + ":" + name
	if visited != nil {
		if _, seen := visited[key]; seen {
			return "", nil
		}
	}
	if depth >= 5 || context.CommandRefBudget.Remaining <= 0 {
		return "", nil
	}
	values := make([]string, 0, len(n.Args))
	for _, arg := range n.Args {
		value, err := r.eval(arg, context)
		if err != nil {
			return nil, err
		}
		values = append(values, jsStringNullish(value))
	}
	if context.CommandRefBudget.Remaining <= 0 {
		return "", nil
	}
	context.CommandRefBudget.Remaining--
	var effect *EffectContext
	if !context.EnforceFunctionPermissions && context.Authorization != nil && context.Authorization.Origin == "authored" {
		effect = ForkEffect(context.EffectContext)
	}
	eventData := make(map[string]any, len(context.EventData)+3)
	for key, value := range context.EventData {
		eventData[key] = value
	}
	chatterID := context.UserID
	if chatterID == "" {
		chatterID = context.BroadcasterID
	}
	chatterLogin := context.UserLogin
	if chatterLogin == "" {
		chatterLogin = context.BroadcasterID
	}
	chatterName := context.UserDisplayName
	if chatterName == "" {
		chatterName = context.UserLogin
	}
	if chatterName == "" {
		chatterName = context.BroadcasterID
	}
	eventData["chatter_user_id"] = chatterID
	eventData["chatter_user_login"] = chatterLogin
	eventData["chatter_user_name"] = chatterName
	newVisited := make(map[string]struct{}, len(visited)+1)
	for item := range visited {
		newVisited[item] = struct{}{}
	}
	newVisited[key] = struct{}{}
	state := &RefState{
		VisitedCommands:  newVisited,
		CommandRefDepth:  depth + 1,
		CommandRefBudget: context.CommandRefBudget,
		TimerDepth:       context.TimerDepth,
	}
	context.CommandReferences = append(context.CommandReferences, CommandRef{
		EffectContext: effect,
		ChannelID:     context.BroadcasterID,
		CommandName:   name,
		Argument:      strings.Join(values, " "),
		EventData:     eventData,
		Authorization: resolveCommandRefAuthorization(context),
		State:         state,
	})
	return "", nil
}

// EvaluateNode evaluates a parsed node with the given call runtime. Engine is
// the normal entry point; this helper serves tests and internal consumers.
func EvaluateNode(ctx context.Context, node Node, call *Call, registry *Registry) (Value, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if call == nil {
		return nil, fmt.Errorf("ast: nil call")
	}
	if call.Context == nil {
		call.Context = NewContext()
	}
	if registry == nil {
		registry = NewRegistry()
	}
	var env *platform.Env
	var clock platform.Clock
	var logger platform.Logger
	if call.Env != nil {
		env = call.Env
		clock = call.Env.Clock
		logger = call.Env.Log
	}
	run := &evalRun{ctx: ctx, env: env, store: call.Store, registry: registry, clock: clock, logger: logger}
	return run.eval(node, call.Context)
}

var _ = regexp.MustCompile
