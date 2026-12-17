package functions

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/roulette"
)

type rouletteDefinition struct {
	name, syntax, description string
	min, max                  int
	examples, keywords        []string
	destructive               bool
}

func registerRoulette(r *ast.Registry, d Deps) error {
	for _, def := range rouletteDefinitions {
		name := "roulette." + def.name
		level := 7
		if def.name == "result" {
			level = 1
		}
		syntax := ast.Trim(name + " " + def.syntax)
		meta := &ast.Metadata{
			Description: def.description, Category: "roulette", Syntax: syntax, MinUserLevel: level,
			Destructive: def.destructive, Examples: def.examples,
			Keywords: append([]string{"roulette", "wheel", "reel", "ruleta", "sorteo"}, def.keywords...),
		}
		if len(meta.Examples) == 0 {
			example := name
			if def.min > 0 {
				example += " giveaways"
			}
			meta.Examples = []string{example}
		}
		err := r.Register(name, func(c *ast.Call) (ast.Value, error) {
			if len(c.Args) < def.min || len(c.Args) > def.max {
				return "Error: " + name + ": Usage: $(" + syntax + ")", nil
			}
			value, err := rouletteCall(c, d, def.name)
			if err == nil {
				return value, nil
			}
			message := "storage temporarily unavailable"
			var refusal roulette.Error
			if errors.As(err, &refusal) {
				message = refusal.Error()
				if def.name == "create" && refusal == roulette.AliasConflict {
					message = "Roulette with that name already exists"
				}
			} else if d.Env.Log != nil {
				d.Env.Log.Error(name+" failed", nil)
			}
			return "Error: " + name + ": " + message, nil
		}, meta)
		if err != nil {
			return err
		}
	}
	return nil
}

func rouletteList(v ast.Value) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out, true
	}
	return nil, false
}

func rouletteFill(values []ast.Value) []string {
	if len(values) == 1 {
		single := values[0]
		if s, ok := single.(string); ok && strings.HasPrefix(ast.Trim(s), "[") {
			if parsed, ok := ast.ParseJSON(s); ok {
				single = parsed
			}
		}
		if list, ok := rouletteList(single); ok {
			values = list
		}
	}
	var out []string
	for _, entry := range values {
		items, ok := rouletteList(entry)
		if !ok {
			items = []any{entry}
		}
		for _, v := range items {
			if s := ast.Trim(ast.Text(v)); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func rouletteInteger(v ast.Value, field string) (int, error) {
	n := ast.ToNumber(v)
	if n < 1 || n > roulette.MaxSafe || math.Trunc(n) != n {
		return 0, roulette.Error(field + " must be an integer between 1 and 9007199254740991")
	}
	return int(n), nil
}

func rouletteArgs(c *ast.Call, op string) (roulette.Action, error) {
	a := roulette.Action{Operation: op}
	var err error
	if len(c.Args) > 0 {
		a.Reference, err = roulette.Text(c.Args[0], "roulette_id", 120)
		if err != nil {
			return a, err
		}
	}
	switch op {
	case "create":
		a.Reference = ast.Lower(a.Reference)
		a.Name = ast.Trim(join(c, 1))
		if a.Name == "" {
			a.Name = a.Reference
		}
	case "fill":
		a.Labels = rouletteFill(c.Args[1:])
		if len(a.Labels) == 0 {
			return a, roulette.Error("the list is empty; give at least one prize")
		}
	case "add", "update", "remove":
		if op == "add" {
			a.Label, err = roulette.Text(arg(c, 1), "item label", 120)
			a.Multiplier = 1
			a.Weight = 1
		} else {
			a.ItemID, err = roulette.Text(arg(c, 1), "item_id", 120)
		}
		if err != nil || op == "remove" {
			return a, err
		}
		if op == "update" || arg(c, 2) != nil {
			a.Multiplier, err = rouletteInteger(arg(c, 2), "multiplier")
			if err != nil {
				return a, err
			}
		}
		if arg(c, 3) != nil {
			a.Weight, err = rouletteInteger(arg(c, 3), "weight")
		}
	case "start":
		ec := c.Exec
		argument := doc.LimitRunes(ec.Argument, 2000)
		a.Actor = &roulette.Actor{UserID: ec.UserID, UserLogin: ec.UserLogin, UserDisplayName: ec.UserDisplayName, Argument: &argument}
	}
	return a, err
}

func rouletteCall(c *ast.Call, d Deps, op string) (string, error) {
	channel, err := roulette.Text(c.Exec.BroadcasterID, "channel", 120)
	if err != nil {
		return "", err
	}
	a, err := rouletteArgs(c, op)
	if err != nil {
		return "", err
	}
	db, err := d.Env.Mongo.Database(c.Ctx, "roulette")
	if err != nil {
		return "", err
	}
	service := roulette.New(db, d.Env)
	var selected *roulette.Wheel
	if op == "result" || op == "delete" {
		state, err := service.Snapshot(c.Ctx, channel)
		if err != nil {
			return "", err
		}
		selected, err = state.Find(a.Reference)
		if err != nil {
			return "", err
		}
		if op == "result" {
			for _, draw := range state.History {
				if draw.RouletteID == selected.ID {
					return draw.Winner.Label, nil
				}
			}
			return "", nil
		}
		a.Reference = selected.ID
	}
	result, err := service.Execute(c.Ctx, channel, a)
	if err != nil {
		return "", err
	}
	if op == "delete" {
		rouletteDeletion(c, d.Activity, channel, selected)
	}
	if op == "add" {
		return result, nil
	}
	return "", nil
}

func rouletteDeletion(c *ast.Call, rec ast.ActivityRecorder, id string, wheel *roulette.Wheel) {
	if rec == nil {
		return
	}
	ec := c.Exec
	var actor *ast.ActivityActor
	if ec.UserID != "" {
		actor = &ast.ActivityActor{ID: ec.UserID, Login: ec.UserLogin, Name: ec.UserDisplayName}
	}
	nullable := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	rec.RecordActivity(ast.ActivityInput{Kind: "system", Name: "roulette.delete", ChannelID: id, Actor: actor,
		Text: fmt.Sprintf("Roulette “%s” (%s) was deleted by a command", wheel.Name, wheel.Alias),
		Data: map[string]any{"alias": wheel.Alias, "roulette": wheel.Name, "prizes": len(wheel.Items), "command": nullable(ec.CommandName), "source": nullable(ec.ScopeType)}})
}
