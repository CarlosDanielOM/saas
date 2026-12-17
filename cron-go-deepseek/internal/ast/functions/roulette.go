package functions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

type communityRouletteDefinition struct {
	name        string
	syntax      string
	description string
	min         int
	max         int
	destructive bool
	minLevel    int
	examples    []string
	keywords    []string
}

func communityRouletteDefinitions() []communityRouletteDefinition {
	return []communityRouletteDefinition{
		{
			name: "create", syntax: `roulette_id ["Name"]`,
			description: "Creates an empty roulette with the default wheel design. The ID starts with a lowercase letter and uses letters, numbers, _ or -; the name defaults to the ID. Returns an error when a roulette with that ID already exists. Up to 20 roulettes per channel.",
			min:         1, max: 40, minLevel: 7,
			examples: []string{`roulette.create polls "Poll tie-breaker"`},
			keywords: []string{"create roulette", "new wheel", "crear ruleta"},
		},
		{
			name: "delete", syntax: "roulette_id",
			description: "Deletes a roulette with all its prizes and settings. This cannot be undone. Refused while a roulette is spinning.",
			min:         1, max: 1, destructive: true, minLevel: 7,
			examples: []string{"roulette.delete polls"},
			keywords: []string{"delete roulette", "remove wheel", "eliminar ruleta", "borrar ruleta"},
		},
		{
			name: "clear", syntax: "roulette_id",
			description: "Removes every prize and keeps the roulette, its design and its settings. Refused while a roulette is spinning.",
			min:         1, max: 1, destructive: true, minLevel: 7,
			examples: []string{"roulette.clear polls"},
			keywords: []string{"empty roulette", "remove all prizes", "vaciar ruleta", "limpiar ruleta"},
		},
		{
			name: "fill", syntax: "roulette_id list",
			description: "Replaces every prize with the given list in one save: one slot of weight 1 per entry. The list is a list value such as $(poll.tied), %(names) or %[a, b], or several quoted labels. Refused while a roulette is spinning.",
			min:         2, max: 500, destructive: true, minLevel: 7,
			examples: []string{"roulette.fill polls $(poll.tied)", `roulette.fill polls "Pizza" "Tacos"`},
			keywords: []string{"replace prizes", "set prizes", "tie breaker", "llenar ruleta", "desempate"},
		},
		{
			name: "add", syntax: `roulette_id "item label" [multiplier] [weight]`,
			description: "Adds an item; multiplier creates copies, weight sets chance per copy.",
			min:         2, max: 4, minLevel: 7,
			examples: []string{`roulette.add giveaways "VIP for a day" 3 10`},
		},
		{
			name: "remove", syntax: "roulette_id item_id",
			description: "Removes an item and all its copies.",
			min:         2, max: 2, destructive: true, minLevel: 7,
			examples: []string{"roulette.remove giveaways item_id"},
		},
		{
			name: "update", syntax: "roulette_id item_id multiplier [weight]",
			description: "Updates an item multiplier and optionally its weight.",
			min:         3, max: 4, minLevel: 7,
			examples: []string{"roulette.update giveaways item_id 3 10"},
		},
		{
			name: "shuffle", syntax: "roulette_id",
			description: "Shuffles individual copies without changing odds.",
			min:         1, max: 1, minLevel: 7,
			examples: []string{"roulette.shuffle giveaways"},
		},
		{
			name: "switch", syntax: "roulette_id",
			description: "Selects the active roulette without changing visibility.",
			min:         1, max: 1, minLevel: 7,
			examples: []string{"roulette.switch giveaways"},
		},
		{
			name:        "show",
			description: "Shows the active roulette overlay.",
			min:         0, max: 0, minLevel: 7,
			examples: []string{"roulette.show"},
		},
		{
			name:        "hide",
			description: "Hides the roulette overlay without cancelling its draw.",
			min:         0, max: 0, minLevel: 7,
			examples: []string{"roulette.hide"},
		},
		{
			name: "start", syntax: "[roulette_id]",
			description: "Starts the active or specified roulette and saves one authoritative winner.",
			min:         0, max: 1, minLevel: 7,
			examples: []string{"roulette.start giveaways"},
		},
		{
			name: "result", syntax: "[roulette_id]",
			description: "Returns the most recently completed winner label.",
			min:         0, max: 1, minLevel: 1,
			examples: []string{"roulette.result"},
		},
	}
}

func communityRouletteFillLabels(values []ast.Value) []string {
	entries := make([]any, len(values))
	copy(entries, values)
	if len(values) == 1 {
		only := values[0]
		if array, ok := communityRouletteValueArray(only); ok {
			entries = array
		} else if text, ok := only.(string); ok && strings.HasPrefix(strings.TrimSpace(text), "[") {
			var parsed any
			if err := json.Unmarshal([]byte(text), &parsed); err == nil {
				if array, ok := parsed.([]any); ok {
					entries = array
				}
			}
		}
	}
	labels := make([]string, 0)
	for _, entry := range entries {
		items := []any{entry}
		if array, ok := communityRouletteValueArray(entry); ok {
			items = array
		}
		for _, item := range items {
			label := strings.TrimSpace(ValueString(item))
			if label != "" {
				labels = append(labels, label)
			}
		}
	}
	return labels
}

func communityRouletteHandler(def communityRouletteDefinition) ast.Handler {
	return func(ctx context.Context, call *ast.Call, args []ast.Value) (value ast.Value, retErr error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				var env *platform.Env
				if call != nil {
					env = call.Env
				}
				communityLogFailure(ctx, env, "roulette", fmt.Sprintf("roulette.%s failed", def.name), map[string]any{
					"function": "roulette." + def.name,
					"error":    fmt.Sprint(recovered),
				})
				value = fmt.Sprintf("Error: roulette.%s: storage temporarily unavailable", def.name)
				retErr = nil
			}
		}()
		if call == nil || call.Context == nil {
			return fmt.Sprintf("Error: roulette.%s: storage temporarily unavailable", def.name), nil
		}
		result, err := communityRouletteRunHandler(ctx, call, args, def)
		if err == nil {
			return result, nil
		}
		var rouletteErr *communityRouletteError
		if errors.As(err, &rouletteErr) && rouletteErr != nil {
			if def.name == "create" && rouletteErr.Code == "alias_conflict" {
				return "Error: roulette.create: Roulette with that name already exists", nil
			}
			return fmt.Sprintf("Error: roulette.%s: %s", def.name, rouletteErr.Message), nil
		}
		communityLogFailure(ctx, call.Env, "roulette", fmt.Sprintf("roulette.%s failed", def.name), map[string]any{
			"function": "roulette." + def.name,
			"error":    err.Error(),
		})
		return fmt.Sprintf("Error: roulette.%s: storage temporarily unavailable", def.name), nil
	}
}

func communityRouletteRunHandler(ctx context.Context, call *ast.Call, args []ast.Value, def communityRouletteDefinition) (string, error) {
	if len(args) < def.min || len(args) > def.max {
		syntax := ""
		if def.syntax != "" {
			syntax = " " + def.syntax
		}
		return "", communityRouletteErrorf("arguments", "Usage: $(roulette.%s%s)", def.name, syntax)
	}
	c := call.Context
	channel, err := communityRouletteTextAny(c.BroadcasterID, "channel", 100)
	if err != nil {
		return "", err
	}
	var roulette *string
	if len(args) > 0 {
		parsed, err := communityRouletteTextAny(args[0], "roulette_id", 120)
		if err != nil {
			return "", err
		}
		roulette = &parsed
	}
	if def.name == "result" {
		state, err := communityRouletteSnapshot(ctx, call.Env, channel)
		if err != nil {
			return "", err
		}
		selected, err := communityRouletteFindMap(state, roulette)
		if err != nil {
			return "", err
		}
		selectedID := doc.String(selected, "id")
		for _, rawDraw := range doc.Array(state, "history") {
			draw := doc.Map(rawDraw)
			if draw == nil || doc.String(draw, "rouletteId") != selectedID {
				continue
			}
			winner := doc.Map(draw, "winner")
			return doc.String(winner, "label"), nil
		}
		return "", nil
	}
	if def.name == "create" {
		alias := strings.ToLower(*roulette)
		title := strings.TrimSpace(JoinArgs(args, 1))
		name := title
		if name == "" {
			name = alias
		}
		_, err := communityRouletteExecute(ctx, call.Env, channel, communityRouletteAction{
			Operation: "create",
			Data:      map[string]any{"alias": alias, "name": name},
		}, nil)
		if err != nil {
			return "", err
		}
		return "", nil
	}
	if def.name == "delete" {
		state, err := communityRouletteSnapshot(ctx, call.Env, channel)
		if err != nil {
			return "", err
		}
		selected, err := communityRouletteFindMap(state, roulette)
		if err != nil {
			return "", err
		}
		selectedID := doc.String(selected, "id")
		if _, err := communityRouletteExecute(ctx, call.Env, channel, communityRouletteAction{
			Operation: "delete",
			Roulette:  &selectedID,
		}, nil); err != nil {
			return "", err
		}
		communityRouletteRecordDeleteActivity(ctx, call.Env, channel, c, selected)
		return "", nil
	}
	if def.name == "fill" {
		labels := communityRouletteFillLabels(args[1:])
		if len(labels) == 0 {
			return "", communityRouletteErrorf("arguments", "the list is empty; give at least one prize")
		}
		items := make([]any, len(labels))
		for index, label := range labels {
			items[index] = map[string]any{"label": label}
		}
		if _, err := communityRouletteExecute(ctx, call.Env, channel, communityRouletteAction{
			Operation: "import",
			Roulette:  roulette,
			Data:      map[string]any{"replace": true, "items": items},
		}, nil); err != nil {
			return "", err
		}
		return "", nil
	}
	action := communityRouletteAction{Operation: def.name, Roulette: roulette}
	switch def.name {
	case "add":
		label, err := communityRouletteTextAny(args[1], "item label", 120)
		if err != nil {
			return "", err
		}
		multiplier := int64(1)
		if len(args) > 2 {
			multiplier, err = communityRouletteIntegerNumber(communityRouletteHandlerNumber(args[2]), "multiplier", 1, 10000)
			if err != nil {
				return "", err
			}
		}
		weight := int64(1)
		if len(args) > 3 {
			weight, err = communityRouletteIntegerNumber(communityRouletteHandlerNumber(args[3]), "weight", 1, communityRouletteMaxSafeInteger)
			if err != nil {
				return "", err
			}
		}
		action.Data = map[string]any{"label": label, "multiplier": multiplier, "weight": weight}
	case "remove", "update":
		itemID, err := communityRouletteTextAny(args[1], "item_id", 120)
		if err != nil {
			return "", err
		}
		action.ItemID = itemID
		if def.name == "update" {
			multiplier, err := communityRouletteIntegerNumber(communityRouletteHandlerNumber(args[2]), "multiplier", 1, 10000)
			if err != nil {
				return "", err
			}
			data := map[string]any{"multiplier": multiplier}
			if len(args) > 3 {
				weight, err := communityRouletteIntegerNumber(communityRouletteHandlerNumber(args[3]), "weight", 1, communityRouletteMaxSafeInteger)
				if err != nil {
					return "", err
				}
				data["weight"] = weight
			}
			action.Data = data
		}
	case "start":
		action.Data = map[string]any{}
	}
	var actor *communityRouletteActor
	if def.name == "start" {
		actor = &communityRouletteActor{
			UserID:          c.UserID,
			UserLogin:       c.UserLogin,
			UserDisplayName: c.UserDisplayName,
			Argument:        communityTruncateRunes(c.Argument, 2000),
		}
	}
	result, err := communityRouletteExecute(ctx, call.Env, channel, action, actor)
	if err != nil {
		return "", err
	}
	if def.name == "add" {
		return result, nil
	}
	return "", nil
}

func communityRouletteRecordDeleteActivity(ctx context.Context, env *platform.Env, channel string, c *ast.Context, selected bson.M) {
	if selected == nil {
		return
	}
	actor := ast.Actor{}
	if c.UserID != "" {
		actor = ast.Actor{ID: c.UserID, Login: c.UserLogin, Name: c.UserDisplayName}
	}
	alias := doc.String(selected, "alias")
	name := doc.String(selected, "name")
	prizes := len(doc.Array(selected, "items"))
	data := map[string]any{
		"alias":    alias,
		"roulette": name,
		"prizes":   prizes,
		"command":  nil,
		"source":   nil,
	}
	if c.CommandName != "" {
		data["command"] = c.CommandName
	}
	if c.ScopeType != "" {
		data["source"] = c.ScopeType
	}
	if env == nil || env.Mongo == nil {
		return
	}
	row := ast.BuildActivityRow(ast.ActivityInput{
		Kind:      "system",
		Name:      "roulette.delete",
		ChannelID: channel,
		Actor:     actor,
		Text:      "Roulette “" + name + "” (" + alias + ") was deleted by a command",
		Data:      data,
	}, communityNow(env))
	if row == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 1500*time.Millisecond)
	defer cancel()
	database, err := env.Mongo.Database(writeCtx, "ASTActivity")
	if err != nil || database == nil {
		return
	}
	_, _ = database.Collection("activity_logs").InsertOne(writeCtx, row)
}

func communityRegisterRoulette(r *ast.Registry, _ Adapters) error {
	baseKeywords := []string{"roulette", "wheel", "reel", "ruleta", "sorteo"}
	for _, def := range communityRouletteDefinitions() {
		syntax := "roulette." + def.name
		if def.syntax != "" {
			syntax += " " + def.syntax
		}
		keywords := append([]string{}, baseKeywords...)
		keywords = append(keywords, def.keywords...)
		if err := r.Register("roulette."+def.name, communityRouletteHandler(def), ast.FunctionMeta{
			Description:  def.description,
			Syntax:       syntax,
			Category:     "roulette",
			Examples:     append([]string{}, def.examples...),
			MinUserLevel: def.minLevel,
			Destructive:  def.destructive,
			Keywords:     keywords,
		}); err != nil {
			return err
		}
	}
	return nil
}
