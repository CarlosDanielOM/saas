package ast

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// BroadcasterUserLevel is the broadcaster's legacy numeric level.
const BroadcasterUserLevel = 10

var roleTagSet = map[string]bool{
	"everyone": true, "sub": true, "vip": true, "founder": true,
	"mod": true, "editor": true, "admin": true, "broadcaster": true,
}

// IsRoleTag reports whether value is a known role tag.
func IsRoleTag(value string) bool {
	return roleTagSet[value]
}

// CreateUserIdentity builds a role identity; everyone is always included.
// Preserve input tag order and append everyone, matching the baseline Set.
func CreateUserIdentity(level int, tags []string, userID, login string) UserIdentity {
	present := make(map[string]bool, len(tags)+1)
	ordered := make([]string, 0, len(tags)+1)
	add := func(tag string) {
		if !present[tag] {
			present[tag] = true
			ordered = append(ordered, tag)
		}
	}
	for _, tag := range tags {
		if IsRoleTag(tag) {
			add(tag)
		}
	}
	add("everyone")
	identity := UserIdentity{Level: level, Tags: ordered}
	if userID != "" {
		identity.UserID = userID
	}
	if login != "" {
		identity.Login = strings.ToLower(login)
	}
	return identity
}

// CreateBroadcasterIdentity builds the trusted streamer-authored identity.
func CreateBroadcasterIdentity() UserIdentity {
	return CreateUserIdentity(BroadcasterUserLevel, []string{"broadcaster"}, "", "")
}

// CreateDefaultIdentity builds the default viewer identity.
func CreateDefaultIdentity() UserIdentity {
	return CreateUserIdentity(1, nil, "", "")
}

// SerializeUserIdentity returns a copy of the serialized identity shape.
func SerializeUserIdentity(identity UserIdentity) UserIdentity {
	tags := make([]string, len(identity.Tags))
	copy(tags, identity.Tags)
	return UserIdentity{Level: identity.Level, Tags: tags, UserID: identity.UserID, Login: identity.Login}
}

var (
	identityUserIDRegex = regexp.MustCompile(`^\d{1,20}$`)
	loginRegex          = regexp.MustCompile(`^[a-zA-Z0-9_]{1,25}$`)
	levelRegexp         = regexp.MustCompile(`^-?[0-9]{1,6}$`)
)

// ParseUserIdentity safely rehydrates a serialized identity. Unknown shapes
// fall back to a conservative identity with fallbackLevel and no extra tags.
func ParseUserIdentity(raw any, fallbackLevel int) UserIdentity {
	if fallbackLevel == 0 {
		fallbackLevel = 1
	}
	get := func(record map[string]any, key string) (any, bool) {
		value, ok := record[key]
		return value, ok
	}
	var record map[string]any
	switch value := raw.(type) {
	case nil:
		return CreateUserIdentity(fallbackLevel, nil, "", "")
	case UserIdentity:
		level := value.Level
		if level < 1 {
			level = 1
		}
		if level > BroadcasterUserLevel {
			level = BroadcasterUserLevel
		}
		userID := ""
		if identityUserIDRegex.MatchString(value.UserID) {
			userID = value.UserID
		}
		login := ""
		if loginRegex.MatchString(value.Login) {
			login = strings.ToLower(value.Login)
		}
		return CreateUserIdentity(level, filterRoleTags(value.Tags), userID, login)
	case *UserIdentity:
		if value == nil {
			return CreateUserIdentity(fallbackLevel, nil, "", "")
		}
		return ParseUserIdentity(*value, fallbackLevel)
	case map[string]any:
		record = value
	default:
		return CreateUserIdentity(fallbackLevel, nil, "", "")
	}
	level := fallbackLevel
	if rawLevel, ok := get(record, "level"); ok {
		if number, ok := numberValue(rawLevel); ok && !math.IsNaN(number) && !math.IsInf(number, 0) {
			level = int(math.Max(1, math.Min(BroadcasterUserLevel, math.Trunc(number))))
		}
	}
	tags := make([]string, 0)
	if rawTags, ok := record["tags"]; ok {
		switch list := rawTags.(type) {
		case []string:
			tags = filterRoleTags(list)
		case []any:
			for _, item := range list {
				if tag, ok := item.(string); ok && IsRoleTag(tag) {
					tags = append(tags, tag)
				}
			}
		}
	}
	userID := ""
	if rawID, ok := record["userId"]; ok {
		if id, ok := rawID.(string); ok && identityUserIDRegex.MatchString(id) {
			userID = id
		}
	}
	login := ""
	if rawLogin, ok := record["login"]; ok {
		if value, ok := rawLogin.(string); ok && loginRegex.MatchString(value) {
			login = strings.ToLower(value)
		}
	}
	return CreateUserIdentity(level, tags, userID, login)
}

func filterRoleTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		if IsRoleTag(tag) {
			out = append(out, tag)
		}
	}
	return out
}

func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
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
	}
	return 0, false
}

func sortedTags(tags []string) []string {
	out := append([]string(nil), tags...)
	sort.Strings(out)
	return out
}

// ---- Permission expressions (TAG_PERMISSION_SYSTEM.md) ----

const (
	maxExpressionDepth = 4
	maxExpressionNodes = 25
)

type expressionState struct {
	mode       string // "level", "tags", "invalid"
	expression map[string]any
	err        string
}

func isObjectMap(value any) (map[string]any, bool) {
	switch v := value.(type) {
	case map[string]any:
		return v, true
	case map[string]string:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = item
		}
		return out, true
	}
	return nil, false
}

func inspectExpression(input any) expressionState {
	if input == nil {
		return expressionState{mode: "level"}
	}
	validated, errText := validateExpressionNode(input, 1, new(int))
	if errText != "" {
		return expressionState{mode: "invalid", err: errText}
	}
	return expressionState{mode: "tags", expression: validated}
}

func validateExpressionNode(input any, depth int, counter *int) (map[string]any, string) {
	if depth > maxExpressionDepth {
		return nil, fmt.Sprintf("expression exceeds maximum depth of %d", maxExpressionDepth)
	}
	node, ok := isObjectMap(input)
	if !ok {
		return nil, "expression node must be an object"
	}
	keys := make([]string, 0, len(node))
	for key := range node {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	discriminators := make([]string, 0)
	unknown := make([]string, 0)
	for _, key := range keys {
		switch key {
		case "role", "level", "user", "not", "and", "or":
			discriminators = append(discriminators, key)
		default:
			unknown = append(unknown, key)
		}
	}
	if len(discriminators) == 0 {
		return nil, "expression node is empty or has no recognized operator"
	}
	if len(discriminators) > 1 {
		return nil, fmt.Sprintf("expression node must have exactly one operator, found: %s", strings.Join(discriminators, ", "))
	}
	if len(unknown) > 0 {
		return nil, fmt.Sprintf("expression node has unknown fields: %s", strings.Join(unknown, ", "))
	}
	*counter = *counter + 1
	if *counter > maxExpressionNodes {
		return nil, fmt.Sprintf("expression exceeds maximum of %d nodes", maxExpressionNodes)
	}
	switch discriminators[0] {
	case "role":
		role, ok := node["role"].(string)
		if !ok || !IsRoleTag(role) {
			return nil, fmt.Sprintf("unknown role tag: %v", node["role"])
		}
		return map[string]any{"role": role}, ""
	case "level":
		number, ok := numberValue(node["level"])
		if !ok || number != math.Trunc(number) || number < 1 || number > 10 {
			return nil, fmt.Sprintf("level must be an integer between 1 and 10, got: %v", node["level"])
		}
		return map[string]any{"level": int(number)}, ""
	case "user":
		user, ok := isObjectMap(node["user"])
		if !ok || len(user) != 2 {
			return nil, "user must contain exactly id and login"
		}
		id, okID := user["id"].(string)
		login, okLogin := user["login"].(string)
		if _, hasID := user["id"]; !hasID {
			okID = false
		}
		if _, hasLogin := user["login"]; !hasLogin {
			okLogin = false
		}
		if !okID || !identityUserIDRegex.MatchString(id) {
			return nil, "user id must be a Twitch account ID"
		}
		if !okLogin || !loginRegex.MatchString(login) {
			return nil, "user login must be a Twitch login"
		}
		return map[string]any{"user": map[string]any{"id": id, "login": strings.ToLower(login)}}, ""
	case "not":
		child, errText := validateExpressionNode(node["not"], depth+1, counter)
		if errText != "" {
			return nil, errText
		}
		return map[string]any{"not": child}, ""
	case "and", "or":
		operator := discriminators[0]
		children, ok := sliceValue(node[operator])
		if !ok || len(children) < 1 {
			return nil, operator + " group must be an array with at least one child"
		}
		validated := make([]any, 0, len(children))
		for _, child := range children {
			value, errText := validateExpressionNode(child, depth+1, counter)
			if errText != "" {
				return nil, errText
			}
			validated = append(validated, value)
		}
		return map[string]any{operator: validated}, ""
	}
	return nil, "expression node is empty or has no recognized operator"
}

func sliceValue(value any) ([]any, bool) {
	switch v := value.(type) {
	case []any:
		return v, true
	case []map[string]any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = v[i]
		}
		return out, true
	}
	return nil, false
}

func flatLeaves(expression map[string]any) []map[string]any {
	var rawLeaves []any
	if raw, ok := expression["or"]; ok {
		list, ok := sliceValue(raw)
		if !ok {
			return nil
		}
		rawLeaves = list
	} else {
		rawLeaves = []any{expression}
	}
	if len(rawLeaves) == 0 {
		return nil
	}
	leaves := make([]map[string]any, 0, len(rawLeaves))
	for _, raw := range rawLeaves {
		leaf, ok := isObjectMap(raw)
		if !ok {
			return nil
		}
		_, hasRole := leaf["role"]
		_, hasUser := leaf["user"]
		if !hasRole && !hasUser {
			return nil
		}
		leaves = append(leaves, leaf)
	}
	return leaves
}

func flatAccessDecision(expression map[string]any, identity UserIdentity) (bool, bool) {
	var allowed, excluded []map[string]any
	if rawAnd, ok := expression["and"]; ok {
		andList, ok := sliceValue(rawAnd)
		if !ok || len(andList) != 2 {
			return false, false
		}
		second, ok := isObjectMap(andList[1])
		if !ok {
			return false, false
		}
		notExpr, ok := second["not"]
		if !ok || len(second) != 1 {
			return false, false
		}
		firstMap, ok := isObjectMap(andList[0])
		if !ok {
			return false, false
		}
		allowLeaves := flatLeaves(firstMap)
		excludeValue, ok := isObjectMap(notExpr)
		if !ok {
			return false, false
		}
		excludeLeaves := flatLeaves(excludeValue)
		if allowLeaves == nil || excludeLeaves == nil {
			return false, false
		}
		allowed, excluded = allowLeaves, excludeLeaves
	} else if rawNot, ok := expression["not"]; ok {
		excludeValue, ok := isObjectMap(rawNot)
		if !ok {
			return false, false
		}
		excludeLeaves := flatLeaves(excludeValue)
		if excludeLeaves == nil {
			return false, false
		}
		excluded = excludeLeaves
	} else {
		allowLeaves := flatLeaves(expression)
		if allowLeaves == nil {
			return false, false
		}
		allowed = allowLeaves
	}

	hasExcludedUser := false
	for _, leaf := range excluded {
		if _, ok := leaf["user"]; ok {
			hasExcludedUser = true
			user, _ := isObjectMap(leaf["user"])
			if identity.UserID != "" {
				if id, _ := user["id"].(string); id == identity.UserID {
					return false, true
				}
			}
		}
	}
	if identity.UserID == "" && hasExcludedUser {
		return false, false
	}
	for _, leaf := range allowed {
		if _, ok := leaf["user"]; ok {
			user, _ := isObjectMap(leaf["user"])
			if identity.UserID != "" {
				if id, _ := user["id"].(string); id == identity.UserID {
					return true, true
				}
			}
		}
	}
	matchesSpecificRole := func(leaf map[string]any) bool {
		role, ok := leaf["role"].(string)
		return ok && role != "everyone" && identity.HasTag(role)
	}
	for _, leaf := range excluded {
		if matchesSpecificRole(leaf) {
			return false, true
		}
	}
	for _, leaf := range allowed {
		if matchesSpecificRole(leaf) {
			return true, true
		}
	}
	for _, leaf := range allowed {
		if role, ok := leaf["role"].(string); ok && role == "everyone" {
			return true, true
		}
	}
	for _, leaf := range excluded {
		if role, ok := leaf["role"].(string); ok && role == "everyone" {
			return false, true
		}
	}
	return len(allowed) == 0, true
}

func evaluateAccessExpression(expression map[string]any, identity UserIdentity) bool {
	if identity.HasTag("broadcaster") {
		return true
	}
	if decision, ok := flatAccessDecision(expression, identity); ok {
		return decision
	}
	value, known := evaluateExpressionNode(expression, identity)
	return known && value
}

// EvaluateExpression evaluates a validated permission expression tree.
func EvaluateExpression(expression map[string]any, identity UserIdentity) bool {
	if identity.HasTag("broadcaster") {
		return true
	}
	value, known := evaluateExpressionNode(expression, identity)
	return known && value
}

func evaluateExpressionNode(input map[string]any, identity UserIdentity) (bool, bool) {
	if len(input) != 1 {
		return false, false
	}
	for key, value := range input {
		switch key {
		case "role":
			role, ok := value.(string)
			if !ok || !IsRoleTag(role) {
				return false, false
			}
			return role == "everyone" || identity.HasTag(role), true
		case "level":
			level, ok := numberValue(value)
			if !ok || level != math.Trunc(level) || level < 1 || level > 10 {
				return false, false
			}
			return float64(identity.Level) >= level, true
		case "user":
			user, ok := isObjectMap(value)
			if !ok {
				return false, false
			}
			id, ok := user["id"].(string)
			if !ok || identity.UserID == "" {
				return false, false
			}
			return id == identity.UserID, true
		case "not":
			child, ok := isObjectMap(value)
			if !ok {
				return false, false
			}
			result, known := evaluateExpressionNode(child, identity)
			if !known {
				return false, false
			}
			return !result, true
		case "and", "or":
			children, ok := sliceValue(value)
			if !ok || len(children) == 0 {
				return false, false
			}
			unknown := false
			for _, child := range children {
				childMap, ok := isObjectMap(child)
				if !ok {
					unknown = true
					continue
				}
				result, known := evaluateExpressionNode(childMap, identity)
				if !known {
					unknown = true
					continue
				}
				if key == "and" && !result {
					return false, true
				}
				if key == "or" && result {
					return true, true
				}
			}
			if unknown {
				return false, false
			}
			return key == "and", true
		}
	}
	return false, false
}

func parseLegacyLevel(value any) float64 {
	if number, ok := numberValue(value); ok && !math.IsNaN(number) && !math.IsInf(number, 0) {
		return number
	}
	text := ""
	if value != nil {
		text = strings.TrimSpace(fmt.Sprint(value))
	}
	if text == "" {
		return 0
	}
	negative := false
	if strings.HasPrefix(text, "-") {
		negative = true
		text = text[1:]
	} else if strings.HasPrefix(text, "+") {
		text = text[1:]
	}
	end := 0
	for end < len(text) && isASCIIDigit(text[end]) {
		end++
	}
	if end == 0 {
		return 0
	}
	parsed, err := strconv.ParseFloat(text[:end], 64)
	if err != nil {
		return 0
	}
	if negative {
		parsed = -parsed
	}
	return parsed
}

// CommandAllowed mirrors permissions/index.ts commandAllowed.
func CommandAllowed(permissionExpression any, legacyUserLevel any, identity UserIdentity) bool {
	state := inspectExpression(permissionExpression)
	switch state.mode {
	case "tags":
		return evaluateAccessExpression(state.expression, identity)
	case "invalid":
		return false
	default:
		return float64(identity.Level) >= parseLegacyLevel(legacyUserLevel)
	}
}

// CommandExecutionAllowed mirrors commands.handler.ts commandExecutionAllowed.
func CommandExecutionAllowed(permissionExpression any, legacyUserLevel any, authorization *CommandExecutionAuthorization) bool {
	if authorization == nil {
		return false
	}
	if authorization.Origin == "authored" {
		return true
	}
	return CommandAllowed(permissionExpression, legacyUserLevel, authorization.Identity)
}

func identityBrief(identity UserIdentity) string {
	return fmt.Sprintf("%s(%d:%s)", identity.UserID, identity.Level, strings.Join(sortedTags(identity.Tags), ","))
}

// keep levelRegexp referenced (documented legacy compatibility helper).
var _ = levelRegexp
