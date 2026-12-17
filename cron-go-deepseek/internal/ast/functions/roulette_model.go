package functions

import (
	"crypto/rand"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

const (
	communityRouletteMaxSafeInteger int64 = 9007199254740991
	communityRouletteImportLimit          = 10000
)

var (
	communityRouletteAliasPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
	communityRouletteColorPattern = regexp.MustCompile(`(?i)^#[0-9a-f]{6}$`)
)

type communityRouletteError struct {
	Code    string
	Message string
	Status  int
	Row     int
}

func (e *communityRouletteError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func communityRouletteErrorf(code, format string, args ...any) error {
	return &communityRouletteError{Code: code, Message: fmt.Sprintf(format, args...), Status: 400}
}

func communityRouletteErrorStatus(code, message string, status int) *communityRouletteError {
	if status == 0 {
		status = 400
	}
	return &communityRouletteError{Code: code, Message: message, Status: status}
}

func communityRouletteWrapRow(row int, err error) error {
	var rouletteErr *communityRouletteError
	if !communityRouletteAsError(err, &rouletteErr) || rouletteErr == nil {
		return err
	}
	return &communityRouletteError{
		Code:    rouletteErr.Code,
		Message: fmt.Sprintf("Prize %d: %s", row, rouletteErr.Message),
		Status:  rouletteErr.Status,
		Row:     row,
	}
}

func communityRouletteAsError(err error, target **communityRouletteError) bool {
	if value, ok := err.(*communityRouletteError); ok {
		*target = value
		return true
	}
	return false
}

type communityRouletteNewItem struct {
	Label      string
	Multiplier int64
	Weight     int64
	HasAction  bool
	Action     string
}

type communityRouletteActor struct {
	UserID          string
	UserLogin       string
	UserDisplayName string
	Argument        string
}

type communityRouletteAction struct {
	Operation string
	Roulette  *string
	ItemID    string
	Data      map[string]any
}

type communityRouletteRand func(int64) int64

func communityRouletteNewID() string {
	return strings.ReplaceAll(communityUUID(), "-", "")
}

func communityRouletteTextAny(value any, field string, max int) (string, error) {
	text, ok := value.(string)
	if !ok {
		return "", communityRouletteErrorf("invalid", "%s must contain 1–%d characters", field, max)
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || communityRuneLen(trimmed) > max {
		return "", communityRouletteErrorf("invalid", "%s must contain 1–%d characters", field, max)
	}
	return trimmed, nil
}

func communityRouletteActionSource(value any) (string, error) {
	text, ok := value.(string)
	if !ok || communityRuneLen(text) > 8000 {
		return "", communityRouletteErrorf("invalid", "Item action must be text up to 8000 characters")
	}
	return strings.TrimSpace(text), nil
}

func communityRouletteChoice(value any, allowed []string, field string) (string, error) {
	text, ok := value.(string)
	if ok {
		for _, item := range allowed {
			if text == item {
				return text, nil
			}
		}
	}
	return "", communityRouletteErrorf("invalid", "Invalid %s", field)
}

func communityRouletteHandlerNumber(value any) float64 {
	number, ok := ParseJavascriptNumber(value)
	if !ok {
		return math.NaN()
	}
	return number
}

func communityRouletteInputNumber(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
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
	default:
		return 0, false
	}
}

func communityRouletteIntegerNumber(value float64, field string, min, max int64) (int64, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value ||
		value < float64(min) || value > float64(max) || math.Abs(value) > float64(communityRouletteMaxSafeInteger) {
		return 0, communityRouletteErrorf("invalid", "%s must be an integer between %d and %d", field, min, max)
	}
	return int64(value), nil
}

func communityRouletteIntegerInput(value any, field string, min, max int64) (int64, error) {
	number, ok := communityRouletteInputNumber(value)
	if !ok {
		number = math.NaN()
	}
	return communityRouletteIntegerNumber(number, field, min, max)
}

func communityRouletteJSNumber(value float64) any {
	if !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value &&
		value >= math.MinInt32 && value <= math.MaxInt32 {
		return int32(value)
	}
	return value
}

func communityRouletteStoredFloat(m bson.M, key string) float64 {
	if m == nil {
		return 0
	}
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0
	}
	return doc.Float(raw)
}

func communityRouletteStoredInt(m bson.M, key string) (int64, bool) {
	if m == nil {
		return 0, false
	}
	raw, exists := m[key]
	if !exists || raw == nil {
		return 0, false
	}
	return doc.Int(raw), true
}

func communityRouletteValueArray(value any) ([]any, bool) {
	switch typed := value.(type) {
	case []any:
		return typed, true
	case bson.A:
		return []any(typed), true
	case []string:
		out := make([]any, len(typed))
		for index := range typed {
			out[index] = typed[index]
		}
		return out, true
	default:
		return nil, false
	}
}

func communityRouletteMapFromAny(value any) (bson.M, bool) {
	switch typed := value.(type) {
	case map[string]any:
		if typed == nil {
			return nil, false
		}
		return bson.M(typed), true
	case bson.M:
		if typed == nil {
			return nil, false
		}
		return typed, true
	default:
		return nil, false
	}
}

func communityRouletteArray(parent bson.M, key string) bson.A {
	if parent == nil {
		return nil
	}
	raw, exists := parent[key]
	if !exists || raw == nil {
		return nil
	}
	if array, ok := raw.(bson.A); ok {
		return array
	}
	if values, ok := communityRouletteValueArray(raw); ok {
		array := bson.A(values)
		parent[key] = array
		return array
	}
	return nil
}

func communityRouletteObject(parent bson.M, key string) bson.M {
	if parent == nil {
		return nil
	}
	raw, exists := parent[key]
	if !exists || raw == nil {
		return nil
	}
	if object, ok := raw.(bson.M); ok {
		return object
	}
	if object := doc.Map(raw); object != nil {
		parent[key] = object
		return object
	}
	return nil
}

func communityRouletteNormalizeValue(value any) any {
	switch typed := value.(type) {
	case nil:
		return nil
	case bson.M:
		out := make(bson.M, len(typed))
		for key, item := range typed {
			out[key] = communityRouletteNormalizeValue(item)
		}
		return out
	case map[string]any:
		if typed == nil {
			return nil
		}
		out := make(bson.M, len(typed))
		for key, item := range typed {
			out[key] = communityRouletteNormalizeValue(item)
		}
		return out
	case bson.D:
		out := make(bson.M, len(typed))
		for _, elem := range typed {
			out[elem.Key] = communityRouletteNormalizeValue(elem.Value)
		}
		return out
	case bson.A:
		if typed == nil {
			return nil
		}
		out := make(bson.A, len(typed))
		for index, item := range typed {
			out[index] = communityRouletteNormalizeValue(item)
		}
		return out
	case []any:
		if typed == nil {
			return nil
		}
		out := make(bson.A, len(typed))
		for index, item := range typed {
			out[index] = communityRouletteNormalizeValue(item)
		}
		return out
	case []string:
		out := make(bson.A, len(typed))
		for index, item := range typed {
			out[index] = item
		}
		return out
	default:
		return typed
	}
}

func communityRouletteDefaultSettings() bson.M {
	return bson.M{
		"insertion":         "append",
		"duplicate":         "separate",
		"shuffleBeforeDraw": false,
		"showOnStart":       true,
		"hideAfterSeconds":  nil,
		"winnerAction":      "keep",
	}
}

func communityRouletteCapacity(r bson.M) int64 {
	design := doc.String(r, "design")
	if design == "reel" {
		return 60
	}
	if design == "elimination" {
		return 100
	}
	if design == "cards" {
		switch doc.String(r, "cardSize") {
		case "medium":
			return 75
		case "small":
			return 100
		default:
			return 50
		}
	}
	return 10000
}

func communityRouletteSafeInteger(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && math.Trunc(value) == value &&
		math.Abs(value) <= float64(communityRouletteMaxSafeInteger)
}

func communityRouletteValidate(r bson.M) error {
	if r == nil {
		return communityRouletteErrorf("invalid", "Expected an object")
	}
	count := int64(0)
	total := float64(0)
	for _, rawItem := range communityRouletteArray(r, "items") {
		item := doc.Map(rawItem)
		if item == nil {
			continue
		}
		multiplier := communityRouletteStoredFloat(item, "multiplier")
		weight := communityRouletteStoredFloat(item, "weight")
		count += int64(multiplier)
		total += weight * multiplier
	}
	capacity := communityRouletteCapacity(r)
	if count > capacity {
		return communityRouletteErrorf("capacity", "This design supports %d copies; requested %d", capacity, count)
	}
	if !communityRouletteSafeInteger(total) {
		return communityRouletteErrorf("weight", "Total weight exceeds the safe integer limit")
	}
	return nil
}

func communityRouletteConfigure(r bson.M, data map[string]any) error {
	allowed := map[string]bool{
		"name": true, "alias": true, "design": true, "cardSize": true,
		"colors": true, "durationSeconds": true, "settings": true,
	}
	for key := range data {
		if !allowed[key] {
			return communityRouletteErrorf("invalid", "Unknown roulette setting")
		}
	}
	if value, exists := data["name"]; exists {
		name, err := communityRouletteTextAny(value, "name", 120)
		if err != nil {
			return err
		}
		r["name"] = name
	}
	if value, exists := data["alias"]; exists {
		alias, err := communityRouletteTextAny(value, "alias", 40)
		if err != nil {
			return err
		}
		if !communityRouletteAliasPattern.MatchString(alias) {
			return communityRouletteErrorf("invalid", "Alias must start with a lowercase letter and use letters, numbers, _ or -")
		}
		r["alias"] = alias
	}
	if value, exists := data["design"]; exists {
		design, err := communityRouletteChoice(value, []string{"wheel", "cards", "reel", "elimination"}, "design")
		if err != nil {
			return err
		}
		r["design"] = design
	}
	if value, exists := data["cardSize"]; exists {
		size, err := communityRouletteChoice(value, []string{"large", "medium", "small"}, "cardSize")
		if err != nil {
			return err
		}
		r["cardSize"] = size
	}
	if value, exists := data["durationSeconds"]; exists {
		duration, err := communityRouletteIntegerInput(value, "durationSeconds", 1, 120)
		if err != nil {
			return err
		}
		r["durationSeconds"] = communityRouletteJSNumber(float64(duration))
	}
	if value, exists := data["colors"]; exists {
		colors, ok := communityRouletteValueArray(value)
		if !ok || len(colors) < 1 || len(colors) > 12 {
			return communityRouletteErrorf("invalid", "colors must contain 1–12 hex colors")
		}
		out := make(bson.A, len(colors))
		for index, rawColor := range colors {
			color, ok := rawColor.(string)
			if !ok || !communityRouletteColorPattern.MatchString(color) {
				return communityRouletteErrorf("invalid", "colors must contain 1–12 hex colors")
			}
			out[index] = color
		}
		r["colors"] = out
	}
	if value, exists := data["settings"]; exists {
		settingsData, ok := communityRouletteMapFromAny(value)
		if !ok {
			return communityRouletteErrorf("invalid", "Expected an object")
		}
		defaultKeys := map[string]bool{
			"insertion": true, "duplicate": true, "shuffleBeforeDraw": true,
			"showOnStart": true, "hideAfterSeconds": true, "winnerAction": true,
		}
		for key := range settingsData {
			if !defaultKeys[key] {
				return communityRouletteErrorf("invalid", "Unknown automation setting")
			}
		}
		settings := communityRouletteObject(r, "settings")
		if settings == nil {
			settings = communityRouletteDefaultSettings()
			r["settings"] = settings
		}
		if raw, exists := settingsData["insertion"]; exists {
			choice, err := communityRouletteChoice(raw, []string{"append", "random"}, "insertion")
			if err != nil {
				return err
			}
			settings["insertion"] = choice
		}
		if raw, exists := settingsData["duplicate"]; exists {
			choice, err := communityRouletteChoice(raw, []string{"separate", "increase"}, "duplicate")
			if err != nil {
				return err
			}
			settings["duplicate"] = choice
		}
		if raw, exists := settingsData["winnerAction"]; exists {
			choice, err := communityRouletteChoice(raw, []string{"keep", "remove-copy", "remove-item"}, "winnerAction")
			if err != nil {
				return err
			}
			settings["winnerAction"] = choice
		}
		for _, key := range []string{"shuffleBeforeDraw", "showOnStart"} {
			if raw, exists := settingsData[key]; exists {
				value, ok := raw.(bool)
				if !ok {
					return communityRouletteErrorf("invalid", "%s must be boolean", key)
				}
				settings[key] = value
			}
		}
		if raw, exists := settingsData["hideAfterSeconds"]; exists {
			if raw == nil {
				settings["hideAfterSeconds"] = nil
			} else {
				hide, err := communityRouletteIntegerInput(raw, "hideAfterSeconds", 1, 3600)
				if err != nil {
					return err
				}
				settings["hideAfterSeconds"] = communityRouletteJSNumber(float64(hide))
			}
		}
	}
	return communityRouletteValidate(r)
}

func communityRouletteCreate(data map[string]any) (bson.M, error) {
	r := bson.M{
		"id":              communityRouletteNewID(),
		"alias":           "",
		"name":            "",
		"design":          "wheel",
		"cardSize":        "large",
		"colors":          bson.A{"#cbbaff", "#f4c968", "#ec9baf", "#a5d5c2"},
		"durationSeconds": communityRouletteJSNumber(4),
		"settings":        communityRouletteDefaultSettings(),
		"items":           bson.A{},
		"order":           bson.A{},
	}
	if err := communityRouletteConfigure(r, data); err != nil {
		return nil, err
	}
	if _, err := communityRouletteTextAny(r["name"], "name", 120); err != nil {
		return nil, err
	}
	if _, err := communityRouletteTextAny(r["alias"], "alias", 120); err != nil {
		return nil, err
	}
	return r, nil
}

func communityRouletteSettings(r bson.M) bson.M {
	settings := communityRouletteObject(r, "settings")
	if settings == nil {
		settings = communityRouletteDefaultSettings()
		r["settings"] = settings
	}
	return settings
}

func communityRouletteParseItem(data map[string]any) (communityRouletteNewItem, error) {
	for key := range data {
		switch key {
		case "label", "multiplier", "weight", "action":
		default:
			return communityRouletteNewItem{}, communityRouletteErrorf("invalid", "Unknown item field")
		}
	}
	label, err := communityRouletteTextAny(data["label"], "label", 120)
	if err != nil {
		return communityRouletteNewItem{}, err
	}
	multiplier := int64(1)
	if value, exists := data["multiplier"]; exists {
		multiplier, err = communityRouletteIntegerInput(value, "multiplier", 1, 10000)
		if err != nil {
			return communityRouletteNewItem{}, err
		}
	}
	weight := int64(1)
	if value, exists := data["weight"]; exists {
		weight, err = communityRouletteIntegerInput(value, "weight", 1, communityRouletteMaxSafeInteger)
		if err != nil {
			return communityRouletteNewItem{}, err
		}
	}
	row := communityRouletteNewItem{Label: label, Multiplier: multiplier, Weight: weight}
	if value, exists := data["action"]; exists {
		action, err := communityRouletteActionSource(value)
		if err != nil {
			return communityRouletteNewItem{}, err
		}
		row.HasAction = true
		row.Action = action
	}
	return row, nil
}

func communityRouletteTarget(r bson.M, row communityRouletteNewItem, existing bson.M) (bson.M, error) {
	if existing != nil {
		if communityRouletteStoredFloat(existing, "weight") != float64(row.Weight) {
			return nil, communityRouletteErrorStatus("weight_conflict", "Existing item has a different weight; update it explicitly", 409)
		}
		if row.HasAction && doc.String(existing, "action") != row.Action {
			return nil, communityRouletteErrorStatus("action_conflict", "Existing item has a different action; edit it explicitly", 409)
		}
		return existing, nil
	}
	items := communityRouletteArray(r, "items")
	if items == nil {
		items = bson.A{}
	}
	action := ""
	if row.HasAction {
		action = row.Action
	}
	item := bson.M{
		"id":         communityRouletteNewID(),
		"label":      row.Label,
		"multiplier": communityRouletteJSNumber(0),
		"weight":     communityRouletteJSNumber(float64(row.Weight)),
		"copies":     bson.A{},
		"action":     action,
	}
	r["items"] = append(items, item)
	return item, nil
}

func communityRouletteRandomTicket(total int64, randFn communityRouletteRand) (int64, error) {
	if randFn != nil {
		return randFn(total), nil
	}
	if total < 1 {
		return 0, communityRouletteErrorf("invalid", "total must be an integer between 1 and %d", communityRouletteMaxSafeInteger)
	}
	const rangeValue int64 = 1 << 53
	limit := (rangeValue / total) * total
	for {
		var b [7]byte
		if _, err := rand.Read(b[:]); err != nil {
			return 0, err
		}
		value := (int64(b[0])&31)<<48 | int64(b[1])<<40 | int64(b[2])<<32 | int64(b[3])<<24 | int64(b[4])<<16 | int64(b[5])<<8 | int64(b[6])
		if value < limit {
			return value % total, nil
		}
	}
}

func communityRouletteShuffle(order []string, randFn communityRouletteRand) error {
	for i := len(order) - 1; i > 0; i-- {
		value, err := communityRouletteRandomTicket(int64(i+1), randFn)
		if err != nil {
			return err
		}
		j := int(value)
		if j < 0 || j > i {
			continue
		}
		order[i], order[j] = order[j], order[i]
	}
	return nil
}

func communityRouletteAddCopies(r bson.M, item bson.M, count int64, randFn communityRouletteRand) error {
	if count <= 0 {
		return nil
	}
	copies := communityRouletteArray(item, "copies")
	if copies == nil {
		copies = bson.A{}
	}
	orderArray := communityRouletteArray(r, "order")
	order := make([]string, 0, len(orderArray)+int(count))
	for _, rawKey := range orderArray {
		if key, ok := rawKey.(string); ok {
			order = append(order, key)
		}
	}
	settings := communityRouletteSettings(r)
	randomInsertion := doc.String(settings, "insertion") == "random"
	for i := int64(0); i < count; i++ {
		key := communityRouletteNewID()
		copies = append(copies, key)
		position := len(order)
		if randomInsertion {
			value, err := communityRouletteRandomTicket(int64(len(order)+1), randFn)
			if err != nil {
				return err
			}
			position = int(value)
		}
		order = append(order, "")
		copy(order[position+1:], order[position:])
		order[position] = key
	}
	item["copies"] = copies
	orderValue := make(bson.A, len(order))
	for index, key := range order {
		orderValue[index] = key
	}
	r["order"] = orderValue
	return nil
}

func communityRouletteAdd(r bson.M, data map[string]any, randFn communityRouletteRand) (bson.M, error) {
	row, err := communityRouletteParseItem(data)
	if err != nil {
		return nil, err
	}
	settings := communityRouletteSettings(r)
	var existing bson.M
	if doc.String(settings, "duplicate") == "increase" {
		for _, rawItem := range communityRouletteArray(r, "items") {
			item := doc.Map(rawItem)
			if item != nil && doc.String(item, "label") == row.Label {
				existing = item
				break
			}
		}
	}
	item, err := communityRouletteTarget(r, row, existing)
	if err != nil {
		return nil, err
	}
	multiplier := communityRouletteStoredFloat(item, "multiplier") + float64(row.Multiplier)
	item["multiplier"] = communityRouletteJSNumber(multiplier)
	if err := communityRouletteValidate(r); err != nil {
		return nil, err
	}
	if err := communityRouletteAddCopies(r, item, row.Multiplier, randFn); err != nil {
		return nil, err
	}
	return item, nil
}

func communityRouletteImportItems(r bson.M, data map[string]any, randFn communityRouletteRand) (int, error) {
	replace := false
	for key := range data {
		if key != "items" && key != "replace" {
			return 0, communityRouletteErrorf("invalid", "Unknown import field")
		}
	}
	if value, exists := data["replace"]; exists {
		boolValue, ok := value.(bool)
		if !ok {
			return 0, communityRouletteErrorf("invalid", "replace must be true or false")
		}
		replace = boolValue
	}
	listRaw := data["items"]
	list, ok := communityRouletteValueArray(listRaw)
	if !ok || len(list) < 1 || len(list) > communityRouletteImportLimit {
		return 0, communityRouletteErrorf("invalid", "items must contain 1–%d prizes", communityRouletteImportLimit)
	}
	rows := make([]communityRouletteNewItem, len(list))
	for index, entry := range list {
		entryMap, ok := communityRouletteMapFromAny(entry)
		if !ok {
			return 0, communityRouletteWrapRow(index+1, communityRouletteErrorf("invalid", "Expected an object"))
		}
		row, err := communityRouletteParseItem(entryMap)
		if err != nil {
			return 0, communityRouletteWrapRow(index+1, err)
		}
		rows[index] = row
	}
	kept := bson.A{}
	if !replace {
		kept = communityRouletteArray(r, "items")
		if kept == nil {
			kept = bson.A{}
		}
	}
	slots := int64(0)
	total := float64(0)
	for _, rawItem := range kept {
		item := doc.Map(rawItem)
		if item == nil {
			continue
		}
		multiplier := communityRouletteStoredFloat(item, "multiplier")
		slots += int64(multiplier)
		total += communityRouletteStoredFloat(item, "weight") * multiplier
	}
	for _, row := range rows {
		slots += row.Multiplier
		total += float64(row.Weight) * float64(row.Multiplier)
	}
	capacity := communityRouletteCapacity(r)
	if slots > capacity {
		return 0, communityRouletteErrorf("capacity", "This design supports %d copies; requested %d", capacity, slots)
	}
	if !communityRouletteSafeInteger(total) {
		return 0, communityRouletteErrorf("weight", "Total weight exceeds the safe integer limit")
	}
	if replace {
		r["items"] = bson.A{}
		r["order"] = bson.A{}
	}
	settings := communityRouletteSettings(r)
	var byLabel map[string]bson.M
	if doc.String(settings, "duplicate") == "increase" {
		byLabel = make(map[string]bson.M)
		for _, rawItem := range communityRouletteArray(r, "items") {
			item := doc.Map(rawItem)
			if item == nil {
				continue
			}
			label := doc.String(item, "label")
			if _, exists := byLabel[label]; !exists {
				byLabel[label] = item
			}
		}
	}
	for index, row := range rows {
		var existing bson.M
		if byLabel != nil {
			existing = byLabel[row.Label]
		}
		item, err := communityRouletteTarget(r, row, existing)
		if err != nil {
			return 0, communityRouletteWrapRow(index+1, err)
		}
		if byLabel != nil {
			byLabel[row.Label] = item
		}
		multiplier := communityRouletteStoredFloat(item, "multiplier") + float64(row.Multiplier)
		item["multiplier"] = communityRouletteJSNumber(multiplier)
		if err := communityRouletteAddCopies(r, item, row.Multiplier, randFn); err != nil {
			return 0, err
		}
	}
	if err := communityRouletteValidate(r); err != nil {
		return 0, err
	}
	return len(rows), nil
}

func communityRouletteRemoveItem(r bson.M, itemID string) error {
	items := communityRouletteArray(r, "items")
	if items == nil {
		return communityRouletteErrorStatus("not_found", "Item not found", 404)
	}
	var target bson.M
	found := false
	for _, rawItem := range items {
		item := doc.Map(rawItem)
		if item != nil && doc.String(item, "id") == itemID {
			target = item
			found = true
			break
		}
	}
	if !found {
		return communityRouletteErrorStatus("not_found", "Item not found", 404)
	}
	removed := make(map[string]bool)
	for _, rawKey := range communityRouletteArray(target, "copies") {
		if key, ok := rawKey.(string); ok {
			removed[key] = true
		}
	}
	orderArray := communityRouletteArray(r, "order")
	order := make(bson.A, 0, len(orderArray))
	for _, rawKey := range orderArray {
		key, _ := rawKey.(string)
		if !removed[key] {
			order = append(order, rawKey)
		}
	}
	r["order"] = order
	remaining := make(bson.A, 0, len(items))
	for _, rawItem := range items {
		item := doc.Map(rawItem)
		if item != nil && doc.String(item, "id") == itemID {
			continue
		}
		remaining = append(remaining, rawItem)
	}
	r["items"] = remaining
	return nil
}

func communityRouletteUpdateItem(r bson.M, itemID string, data map[string]any, randFn communityRouletteRand) (bson.M, error) {
	for key := range data {
		switch key {
		case "label", "multiplier", "weight", "action":
		default:
			return nil, communityRouletteErrorf("invalid", "Unknown item field")
		}
	}
	items := communityRouletteArray(r, "items")
	var item bson.M
	for _, rawItem := range items {
		candidate := doc.Map(rawItem)
		if candidate != nil && doc.String(candidate, "id") == itemID {
			item = candidate
			break
		}
	}
	if item == nil {
		return nil, communityRouletteErrorStatus("not_found", "Item not found", 404)
	}
	if value, exists := data["action"]; exists {
		action, err := communityRouletteActionSource(value)
		if err != nil {
			return nil, err
		}
		item["action"] = action
	}
	if value, exists := data["label"]; exists {
		label, err := communityRouletteTextAny(value, "label", 120)
		if err != nil {
			return nil, err
		}
		item["label"] = label
	}
	if value, exists := data["weight"]; exists {
		weight, err := communityRouletteIntegerInput(value, "weight", 1, communityRouletteMaxSafeInteger)
		if err != nil {
			return nil, err
		}
		item["weight"] = communityRouletteJSNumber(float64(weight))
	}
	if value, exists := data["multiplier"]; exists {
		multiplier, err := communityRouletteIntegerInput(value, "multiplier", 1, 10000)
		if err != nil {
			return nil, err
		}
		item["multiplier"] = communityRouletteJSNumber(float64(multiplier))
	}
	if err := communityRouletteValidate(r); err != nil {
		return nil, err
	}
	multiplier, _ := communityRouletteStoredInt(item, "multiplier")
	copiesArray := communityRouletteArray(item, "copies")
	copies := make([]string, 0, len(copiesArray))
	for _, raw := range copiesArray {
		if key, ok := raw.(string); ok {
			copies = append(copies, key)
		}
	}
	removed := make(map[string]bool)
	if int(multiplier) < len(copies) {
		for _, raw := range copies[multiplier:] {
			removed[raw] = true
		}
		copies = copies[:multiplier]
	}
	orderArray := communityRouletteArray(r, "order")
	order := make([]string, 0, len(orderArray))
	for _, raw := range orderArray {
		if key, ok := raw.(string); ok && !removed[key] {
			order = append(order, key)
		}
	}
	settings := communityRouletteSettings(r)
	randomInsertion := doc.String(settings, "insertion") == "random"
	for int64(len(copies)) < multiplier {
		key := communityRouletteNewID()
		copies = append(copies, key)
		position := len(order)
		if randomInsertion {
			value, err := communityRouletteRandomTicket(int64(len(order)+1), randFn)
			if err != nil {
				return nil, err
			}
			position = int(value)
		}
		order = append(order, "")
		copy(order[position+1:], order[position:])
		order[position] = key
	}
	copiesOut := make(bson.A, len(copies))
	for index, key := range copies {
		copiesOut[index] = key
	}
	item["copies"] = copiesOut
	orderOut := make(bson.A, len(order))
	for index, key := range order {
		orderOut[index] = key
	}
	r["order"] = orderOut
	return item, nil
}

func communityRouletteIdle(state bson.M) error {
	draw := communityRouletteObject(state, "draw")
	if draw == nil {
		return nil
	}
	completed, exists := draw["completedAt"]
	if exists && completed == nil {
		return communityRouletteErrorStatus("spinning", "Roulette is spinning", 409)
	}
	return nil
}

func communityRouletteSlots(r bson.M) bson.A {
	byKey := make(map[string]bson.M)
	for _, rawItem := range communityRouletteArray(r, "items") {
		item := doc.Map(rawItem)
		if item == nil {
			continue
		}
		itemID := doc.String(item, "id")
		label := doc.String(item, "label")
		weight := communityRouletteStoredFloat(item, "weight")
		multiplier := communityRouletteStoredFloat(item, "multiplier")
		for index, rawKey := range communityRouletteArray(item, "copies") {
			key, ok := rawKey.(string)
			if !ok {
				continue
			}
			byKey[key] = bson.M{
				"key":        key,
				"itemId":     itemID,
				"label":      label,
				"weight":     communityRouletteJSNumber(weight),
				"copy":       communityRouletteJSNumber(float64(index + 1)),
				"multiplier": communityRouletteJSNumber(multiplier),
			}
		}
	}
	orderArray := communityRouletteArray(r, "order")
	slots := make(bson.A, 0, len(orderArray))
	for _, rawKey := range orderArray {
		key, ok := rawKey.(string)
		if !ok {
			continue
		}
		if slot := byKey[key]; slot != nil {
			slots = append(slots, slot)
		}
	}
	return slots
}

func communityRouletteStart(state bson.M, r bson.M, nowMs int64, randFn communityRouletteRand) (bson.M, error) {
	if err := communityRouletteIdle(state); err != nil {
		return nil, err
	}
	if err := communityRouletteValidate(r); err != nil {
		return nil, err
	}
	orderArray := communityRouletteArray(r, "order")
	if len(orderArray) == 0 {
		return nil, communityRouletteErrorStatus("empty", "Add an item before starting", 409)
	}
	settings := communityRouletteSettings(r)
	if doc.Bool(settings, "shuffleBeforeDraw") {
		order := make([]string, 0, len(orderArray))
		for _, raw := range orderArray {
			if key, ok := raw.(string); ok {
				order = append(order, key)
			}
		}
		if err := communityRouletteShuffle(order, randFn); err != nil {
			return nil, err
		}
		shuffled := make(bson.A, len(order))
		for index, key := range order {
			shuffled[index] = key
		}
		r["order"] = shuffled
	}
	copies := communityRouletteSlots(r)
	totalWeight := int64(0)
	for _, rawSlot := range copies {
		slot := doc.Map(rawSlot)
		totalWeight += int64(communityRouletteStoredFloat(slot, "weight"))
	}
	ticket, err := communityRouletteRandomTicket(totalWeight, randFn)
	if err != nil {
		return nil, err
	}
	var winner bson.M
	for _, rawSlot := range copies {
		slot := doc.Map(rawSlot)
		weight := int64(communityRouletteStoredFloat(slot, "weight"))
		if ticket < weight {
			winner = slot
			break
		}
		ticket -= weight
	}
	if winner == nil {
		return nil, communityRouletteErrorStatus("empty", "Add an item before starting", 409)
	}
	rID := doc.String(r, "id")
	state["activeId"] = rID
	if doc.Bool(settings, "showOnStart") {
		state["visible"] = true
	}
	state["hideAt"] = nil
	duration := communityRouletteStoredFloat(r, "durationSeconds")
	var colors bson.A
	if rawColors := communityRouletteArray(r, "colors"); rawColors != nil {
		colors = append(bson.A{}, rawColors...)
	}
	var hideAfter any
	if raw, exists := settings["hideAfterSeconds"]; exists && raw != nil {
		hideAfter = raw
	} else {
		hideAfter = nil
	}
	draw := bson.M{
		"id":               communityRouletteNewID(),
		"rouletteId":       rID,
		"startedAt":        communityRouletteJSNumber(float64(nowMs)),
		"endsAt":           communityRouletteJSNumber(float64(nowMs) + duration*1000),
		"completedAt":      nil,
		"winner":           winner,
		"slots":            copies,
		"design":           doc.String(r, "design"),
		"cardSize":         doc.String(r, "cardSize"),
		"colors":           colors,
		"winnerAction":     doc.String(settings, "winnerAction"),
		"hideAfterSeconds": hideAfter,
	}
	state["draw"] = draw
	return draw, nil
}

func communityRouletteFind(state bson.M, reference *string) (bson.M, error) {
	roulettes := communityRouletteArray(state, "roulettes")
	target := ""
	hasTarget := false
	if reference != nil && *reference != "" {
		target = *reference
		hasTarget = true
	} else if raw, exists := state["activeId"]; exists && raw != nil {
		if value, ok := raw.(string); ok {
			target = value
			hasTarget = true
		}
	}
	for _, raw := range roulettes {
		r := doc.Map(raw)
		if r == nil {
			continue
		}
		if hasTarget && doc.String(r, "id") == target {
			return r, nil
		}
		if reference != nil && doc.String(r, "alias") == *reference {
			return r, nil
		}
	}
	return nil, communityRouletteErrorStatus("not_found", "Roulette not found in this channel", 404)
}

func communityRouletteFindMap(state map[string]any, reference *string) (bson.M, error) {
	normalized := communityRouletteNormalizeValue(state)
	if normalizedMap, ok := normalized.(bson.M); ok {
		return communityRouletteFind(normalizedMap, reference)
	}
	return nil, communityRouletteErrorStatus("not_found", "Roulette not found in this channel", 404)
}

func communityRouletteApply(state bson.M, action communityRouletteAction, nowMs int64, actor *communityRouletteActor, randFn communityRouletteRand) (string, error) {
	data := action.Data
	if data == nil {
		data = map[string]any{}
	}
	if state == nil {
		return "", communityRouletteErrorf("invalid", "Expected an object")
	}
	if action.Operation == "create" {
		roulettes := communityRouletteArray(state, "roulettes")
		if roulettes == nil {
			roulettes = bson.A{}
		}
		if len(roulettes) >= 20 {
			return "", communityRouletteErrorStatus("capacity", "A channel supports up to 20 saved roulettes", 400)
		}
		r, err := communityRouletteCreate(data)
		if err != nil {
			return "", err
		}
		state["roulettes"] = append(roulettes, r)
		if raw, exists := state["activeId"]; !exists || raw == nil {
			state["activeId"] = r["id"]
		}
		return doc.String(r, "id"), nil
	}
	if action.Operation == "show" || action.Operation == "hide" {
		if action.Operation == "show" {
			if _, err := communityRouletteFind(state, nil); err != nil {
				return "", err
			}
		}
		state["visible"] = action.Operation == "show"
		state["hideAt"] = nil
		return "", nil
	}
	r, err := communityRouletteFind(state, action.Roulette)
	if err != nil {
		return "", err
	}
	rID := doc.String(r, "id")
	activeID := doc.String(state, "activeId")
	switch action.Operation {
	case "configure":
		if err := communityRouletteIdle(state); err != nil {
			return "", err
		}
		if err := communityRouletteConfigure(r, data); err != nil {
			return "", err
		}
		if activeID == rID {
			state["draw"] = nil
			state["hideAt"] = nil
		}
		return rID, nil
	case "delete":
		if err := communityRouletteIdle(state); err != nil {
			return "", err
		}
		roulettes := communityRouletteArray(state, "roulettes")
		remaining := make(bson.A, 0, len(roulettes))
		for _, raw := range roulettes {
			candidate := doc.Map(raw)
			if candidate != nil && doc.String(candidate, "id") == rID {
				continue
			}
			remaining = append(remaining, raw)
		}
		state["roulettes"] = remaining
		if activeID == rID {
			state["activeId"] = nil
			state["visible"] = false
			state["draw"] = nil
			state["hideAt"] = nil
		}
		return rID, nil
	case "clear":
		if err := communityRouletteIdle(state); err != nil {
			return "", err
		}
		r["items"] = bson.A{}
		r["order"] = bson.A{}
		if activeID == rID {
			state["draw"] = nil
			state["hideAt"] = nil
		}
		return rID, nil
	case "add":
		item, err := communityRouletteAdd(r, data, randFn)
		if err != nil {
			return "", err
		}
		return doc.String(item, "id"), nil
	case "import":
		replace, _ := data["replace"].(bool)
		if replace {
			if err := communityRouletteIdle(state); err != nil {
				return "", err
			}
		}
		count, err := communityRouletteImportItems(r, data, randFn)
		if err != nil {
			return "", err
		}
		if replace && activeID == rID {
			state["draw"] = nil
			state["hideAt"] = nil
		}
		return strconv.Itoa(count), nil
	case "update":
		itemID, err := communityRouletteTextAny(action.ItemID, "itemId", 120)
		if err != nil {
			return "", err
		}
		item, err := communityRouletteUpdateItem(r, itemID, data, randFn)
		if err != nil {
			return "", err
		}
		return doc.String(item, "id"), nil
	case "remove":
		itemID, err := communityRouletteTextAny(action.ItemID, "itemId", 120)
		if err != nil {
			return "", err
		}
		if err := communityRouletteRemoveItem(r, itemID); err != nil {
			return "", err
		}
		return action.ItemID, nil
	case "shuffle":
		if err := communityRouletteIdle(state); err != nil {
			return "", err
		}
		orderArray := communityRouletteArray(r, "order")
		order := make([]string, 0, len(orderArray))
		for _, raw := range orderArray {
			if key, ok := raw.(string); ok {
				order = append(order, key)
			}
		}
		if err := communityRouletteShuffle(order, randFn); err != nil {
			return "", err
		}
		shuffled := make(bson.A, len(order))
		for index, key := range order {
			shuffled[index] = key
		}
		r["order"] = shuffled
		return rID, nil
	case "switch":
		if err := communityRouletteIdle(state); err != nil {
			return "", err
		}
		state["activeId"] = rID
		state["draw"] = nil
		state["hideAt"] = nil
		return rID, nil
	case "start":
		draw, err := communityRouletteStart(state, r, nowMs, randFn)
		if err != nil {
			return "", err
		}
		return doc.String(draw, "id"), nil
	default:
		return "", communityRouletteErrorf("invalid", "Unknown roulette action")
	}
}

func communityRouletteCheckSources(action communityRouletteAction) error {
	if (action.Operation == "add" || action.Operation == "update") && action.Data != nil {
		if raw, exists := action.Data["action"]; exists {
			source, err := communityRouletteActionSource(raw)
			if err != nil {
				return err
			}
			if source != "" {
				if ast.Parse(source).Error != "" {
					return communityRouletteErrorStatus("invalid_action", "Invalid AST syntax in item action", 400)
				}
			}
		}
	}
	if action.Operation == "import" && action.Data != nil {
		if list, ok := communityRouletteValueArray(action.Data["items"]); ok {
			for index, entry := range list {
				entryMap := doc.Map(entry)
				if entryMap == nil {
					continue
				}
				raw, exists := entryMap["action"]
				if !exists {
					continue
				}
				source, ok := raw.(string)
				if !ok || strings.TrimSpace(source) == "" || communityRuneLen(source) > 8000 {
					continue
				}
				trimmed := strings.TrimSpace(source)
				if ast.Parse(trimmed).Error != "" {
					return &communityRouletteError{
						Code:    "invalid_action",
						Message: fmt.Sprintf("Prize %d: Invalid AST syntax in item action", index+1),
						Status:  400,
						Row:     index + 1,
					}
				}
			}
		}
	}
	return nil
}

func communityRouletteValidateActor(actor *communityRouletteActor) error {
	if actor == nil {
		return nil
	}
	if communityRuneLen(actor.UserID) > 100 || communityRuneLen(actor.UserLogin) > 100 ||
		communityRuneLen(actor.UserDisplayName) > 120 || communityRuneLen(actor.Argument) > 2000 {
		return communityRouletteErrorf("invalid", "Invalid draw actor")
	}
	return nil
}

func communityRouletteCheckAliases(state bson.M) error {
	aliases := make([]string, 0)
	ids := make([]string, 0)
	seen := make(map[string]bool)
	for _, raw := range communityRouletteArray(state, "roulettes") {
		r := doc.Map(raw)
		if r == nil {
			continue
		}
		alias := doc.String(r, "alias")
		if seen[alias] {
			return communityRouletteErrorStatus("alias_conflict", "Alias already exists in this channel", 409)
		}
		seen[alias] = true
		aliases = append(aliases, alias)
		ids = append(ids, doc.String(r, "id"))
	}
	aliasSet := make(map[string]bool, len(aliases))
	for _, alias := range aliases {
		aliasSet[alias] = true
	}
	for _, id := range ids {
		if aliasSet[id] {
			return communityRouletteErrorStatus("alias_conflict", "Alias already exists in this channel", 409)
		}
	}
	return nil
}

func communityRouletteFilterReceipts(raw any, nowMs int64) bson.A {
	array, ok := communityRouletteValueArray(raw)
	if !ok {
		return bson.A{}
	}
	kept := make(bson.A, 0, len(array))
	for _, entry := range array {
		receipt := doc.Map(entry)
		if receipt == nil {
			continue
		}
		atRaw, exists := receipt["at"]
		if !exists || atRaw == nil {
			continue
		}
		at, ok := communityRouletteInputNumber(atRaw)
		if !ok {
			continue
		}
		if float64(nowMs)-at < 86_400_000 {
			kept = append(kept, receipt)
		}
	}
	if len(kept) > 200 {
		kept = kept[len(kept)-200:]
	}
	return kept
}

func communityRouletteActionDueRaw(actions bson.A) any {
	found := false
	earliest := math.Inf(1)
	nan := false
	for _, raw := range actions {
		action := doc.Map(raw)
		if action == nil || doc.String(action, "status") != "pending" {
			continue
		}
		found = true
		dueRaw, exists := action["dueAt"]
		if !exists {
			nan = true
			continue
		}
		due, ok := communityRouletteInputNumber(dueRaw)
		if !ok {
			nan = true
			continue
		}
		if due < earliest {
			earliest = due
		}
	}
	if !found {
		return nil
	}
	if nan {
		return communityRouletteJSNumber(math.NaN())
	}
	return communityRouletteJSNumber(earliest)
}
