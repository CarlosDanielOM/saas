package functions

import (
	"context"
	"strconv"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/platform"
)

type twitchInteractionRead func(snapshot *twitchInteractionSnapshot, argument string) string

func twitchInteractionHasResult(snapshot *twitchInteractionSnapshot) bool {
	if snapshot == nil {
		return false
	}
	return snapshot.Status == "active" || snapshot.Status == "locked" || snapshot.Status == "ended"
}

func twitchInteractionLeaders(snapshot *twitchInteractionSnapshot) []twitchInteractionOption {
	if snapshot == nil || len(snapshot.Options) == 0 {
		return nil
	}
	top := snapshot.Options[0].Value
	for _, option := range snapshot.Options[1:] {
		if option.Value > top {
			top = option.Value
		}
	}
	leaders := make([]twitchInteractionOption, 0)
	for _, option := range snapshot.Options {
		if option.Value == top {
			leaders = append(leaders, option)
		}
	}
	return leaders
}

func twitchInteractionFindOption(snapshot *twitchInteractionSnapshot, reference string) *twitchInteractionOption {
	if snapshot == nil {
		return nil
	}
	wanted := strings.TrimSpace(reference)
	if wanted == "" {
		return nil
	}
	var byTitle *twitchInteractionOption
	for i := range snapshot.Options {
		if snapshot.Options[i].Title == wanted {
			candidate := snapshot.Options[i]
			byTitle = &candidate
			break
		}
	}
	if byTitle == nil {
		lowerWanted := strings.ToLower(wanted)
		for i := range snapshot.Options {
			if twitchTrimLower(snapshot.Options[i].Title) == lowerWanted {
				candidate := snapshot.Options[i]
				byTitle = &candidate
				break
			}
		}
	}
	if byTitle != nil {
		return byTitle
	}
	if len(wanted) >= 1 && len(wanted) <= 2 && asciiDigits(wanted) {
		index, err := strconv.Atoi(wanted)
		if err != nil || index < 1 || index > len(snapshot.Options) {
			return nil
		}
		candidate := snapshot.Options[index-1]
		return &candidate
	}
	return nil
}

func twitchInteractionOptionValue(pick func(twitchInteractionOption) int64) twitchInteractionRead {
	return func(snapshot *twitchInteractionSnapshot, argument string) string {
		option := twitchInteractionFindOption(snapshot, argument)
		if option == nil {
			return ""
		}
		return ValueString(pick(*option))
	}
}

func twitchInteractionPollReads() map[string]twitchInteractionRead {
	return map[string]twitchInteractionRead{
		"title":  func(snapshot *twitchInteractionSnapshot, _ string) string { return snapshot.Title },
		"status": func(snapshot *twitchInteractionSnapshot, _ string) string { return snapshot.Status },
		"options": func(snapshot *twitchInteractionSnapshot, _ string) string {
			values := make([]any, 0, len(snapshot.Options))
			for _, option := range snapshot.Options {
				values = append(values, option.Title)
			}
			return twitchJSONList(values)
		},
		"values": func(snapshot *twitchInteractionSnapshot, _ string) string {
			values := make([]any, 0, len(snapshot.Options))
			for _, option := range snapshot.Options {
				values = append(values, option.Value)
			}
			return twitchJSONList(values)
		},
		"total": func(snapshot *twitchInteractionSnapshot, _ string) string {
			return ValueString(twitchInteractionTotal(snapshot))
		},
		"votes": twitchInteractionOptionValue(func(option twitchInteractionOption) int64 { return option.Value }),
		"result": func(snapshot *twitchInteractionSnapshot, _ string) string {
			if !twitchInteractionHasResult(snapshot) {
				return ""
			}
			leaders := twitchInteractionLeaders(snapshot)
			if len(leaders) == 1 {
				return leaders[0].Title
			}
			return ""
		},
		"tied": func(snapshot *twitchInteractionSnapshot, _ string) string {
			if !twitchInteractionHasResult(snapshot) {
				return ""
			}
			leaders := twitchInteractionLeaders(snapshot)
			if len(leaders) <= 1 {
				return ""
			}
			values := make([]any, 0, len(leaders))
			for _, option := range leaders {
				values = append(values, option.Title)
			}
			return twitchJSONList(values)
		},
	}
}

func twitchInteractionPredictionReads() map[string]twitchInteractionRead {
	return map[string]twitchInteractionRead{
		"title":  func(snapshot *twitchInteractionSnapshot, _ string) string { return snapshot.Title },
		"status": func(snapshot *twitchInteractionSnapshot, _ string) string { return snapshot.Status },
		"options": func(snapshot *twitchInteractionSnapshot, _ string) string {
			values := make([]any, 0, len(snapshot.Options))
			for _, option := range snapshot.Options {
				values = append(values, option.Title)
			}
			return twitchJSONList(values)
		},
		"values": func(snapshot *twitchInteractionSnapshot, _ string) string {
			values := make([]any, 0, len(snapshot.Options))
			for _, option := range snapshot.Options {
				values = append(values, option.Value)
			}
			return twitchJSONList(values)
		},
		"total": func(snapshot *twitchInteractionSnapshot, _ string) string {
			return ValueString(twitchInteractionTotal(snapshot))
		},
		"points": twitchInteractionOptionValue(func(option twitchInteractionOption) int64 { return option.Value }),
		"users":  twitchInteractionOptionValue(func(option twitchInteractionOption) int64 { return option.Users }),
		"result": func(snapshot *twitchInteractionSnapshot, _ string) string {
			if snapshot.Status != "ended" || snapshot.WinnerID == nil {
				return ""
			}
			for _, option := range snapshot.Options {
				if option.ID == *snapshot.WinnerID {
					return option.Title
				}
			}
			return ""
		},
	}
}

func twitchInteractionRunSnapshot(ctx context.Context, call *ast.Call, kind string) *twitchInteractionSnapshot {
	astCtx := call.Context
	key := "interaction:" + kind
	if astCtx != nil {
		reads := sharedReads(astCtx)
		if reads != nil {
			if cached, ok := reads[key]; ok {
				if snapshot, ok := cached.(*twitchInteractionSnapshot); ok && snapshot != nil {
					return snapshot
				}
			}
		}
	}
	now := float64(platform.Now(call.Env).UnixMilli())
	eventType := ""
	eventData := map[string]any(nil)
	if astCtx != nil {
		if raw, ok := astCtx.EventsubData["type"]; ok && raw != nil {
			eventType = ValueString(raw)
		}
		eventData = astCtx.EventData
	}
	var fromEvent *twitchInteractionSnapshot
	if strings.HasPrefix(eventType, "channel."+kind+".") {
		fromEvent = twitchEventSnapshot(eventType, eventData, now)
	} else if eventType == "" {
		fromEvent = twitchPayloadSnapshot(kind, eventData, now)
	}
	var snapshot twitchInteractionSnapshot
	if fromEvent != nil {
		snapshot = *fromEvent
	} else {
		channel := ""
		if astCtx != nil {
			channel = astCtx.BroadcasterID
		}
		snapshot = twitchReadInteraction(ctx, call.Env, channel, kind)
	}
	copy := snapshot
	if astCtx != nil {
		if reads := sharedReads(astCtx); reads != nil {
			reads[key] = &copy
		}
	}
	return &copy
}

func twitchInteractionHandler(kind string, read twitchInteractionRead) ast.Handler {
	return func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
		snapshot := twitchInteractionRunSnapshot(ctx, call, kind)
		argument := strings.TrimSpace(JoinArgs(args, 0))
		return read(snapshot, argument), nil
	}
}

type twitchInteractionMetaSpec struct {
	name        string
	description string
	syntax      string
	examples    []string
	keywords    []string
}

func registerInteractionFunctions(r *ast.Registry, _ Adapters) error {
	pollReads := twitchInteractionPollReads()
	predictionReads := twitchInteractionPredictionReads()
	pollSpecs := []twitchInteractionMetaSpec{
		{
			name:        "title",
			description: "Returns the question of the running poll, or of the latest poll when none is running.",
			syntax:      "poll.title",
			examples:    []string{"poll.title"},
			keywords:    []string{"poll question", "poll title", "pregunta encuesta"},
		},
		{
			name:        "status",
			description: "Returns the state of the latest poll: active, ended, canceled, none (no poll yet) or unavailable (Twitch could not be read). A poll ended early on Twitch counts as ended; a poll stopped with cancel.poll or deleted on Twitch counts as canceled.",
			syntax:      "poll.status",
			examples:    []string{"poll.status"},
			keywords:    []string{"poll status", "poll running", "poll ended", "estado encuesta"},
		},
		{
			name:        "options",
			description: "Returns the options of the latest poll as a list, in Twitch order. Loop over it with *(for #o in $(poll.options) { ... }).",
			syntax:      "poll.options",
			examples:    []string{"poll.options"},
			keywords:    []string{"poll options", "poll choices", "opciones encuesta"},
		},
		{
			name:        "values",
			description: "Returns the vote counts of the latest poll as a list, in the same order as poll.options. Counts include Channel Points votes.",
			syntax:      "poll.values",
			examples:    []string{"poll.values"},
			keywords:    []string{"poll votes list", "vote counts", "votos encuesta"},
		},
		{
			name:        "total",
			description: "Returns the total number of votes of the latest poll (0 when nobody voted).",
			syntax:      "poll.total",
			examples:    []string{"poll.total"},
			keywords:    []string{"total votes", "votos totales"},
		},
		{
			name:        "votes",
			description: "Returns the votes of one option of the latest poll, by its exact title or its number (starting at 1). Empty when no option is given or it does not exist.",
			syntax:      "poll.votes option",
			examples:    []string{"poll.votes Pizza", "poll.votes 1"},
			keywords:    []string{"option votes", "votes for", "votos de opcion"},
		},
		{
			name:        "result",
			description: "Returns the option in first place of the latest poll: the current leader while it runs, the winner once it ended. Empty on a tie, when nobody voted, and for a canceled poll.",
			syntax:      "poll.result",
			examples:    []string{"poll.result"},
			keywords:    []string{"poll winner", "poll leader", "ganador encuesta", "resultado encuesta"},
		},
		{
			name:        "tied",
			description: "Returns the options tied for first place in the latest poll as a list, or empty text when one option leads. Works as a condition (empty is false) and as a loop list. With no votes every option is tied; check poll.total first to treat that differently.",
			syntax:      "poll.tied",
			examples:    []string{"poll.tied", "roulette.fill polls $(poll.tied)"},
			keywords:    []string{"poll tie", "tied options", "tie breaker", "empate encuesta", "desempate"},
		},
	}
	predictionSpecs := []twitchInteractionMetaSpec{
		{
			name:        "title",
			description: "Returns the question of the running prediction, or of the latest prediction when none is running.",
			syntax:      "prediction.title",
			examples:    []string{"prediction.title"},
			keywords:    []string{"prediction question", "prediction title", "pregunta prediccion"},
		},
		{
			name:        "status",
			description: "Returns the state of the latest prediction: active, locked (betting closed), ended (a winner was chosen), canceled (points refunded), none (no prediction yet) or unavailable (Twitch could not be read).",
			syntax:      "prediction.status",
			examples:    []string{"prediction.status"},
			keywords:    []string{"prediction status", "prediction locked", "estado prediccion"},
		},
		{
			name:        "options",
			description: "Returns the outcomes of the latest prediction as a list, in Twitch order. Loop over it with *(for #o in $(prediction.options) { ... }).",
			syntax:      "prediction.options",
			examples:    []string{"prediction.options"},
			keywords:    []string{"prediction options", "prediction outcomes", "opciones prediccion"},
		},
		{
			name:        "values",
			description: "Returns the Channel Points bet on each outcome of the latest prediction as a list, in the same order as prediction.options.",
			syntax:      "prediction.values",
			examples:    []string{"prediction.values"},
			keywords:    []string{"prediction points list", "puntos prediccion"},
		},
		{
			name:        "total",
			description: "Returns the total Channel Points bet in the latest prediction.",
			syntax:      "prediction.total",
			examples:    []string{"prediction.total"},
			keywords:    []string{"total points", "puntos totales"},
		},
		{
			name:        "points",
			description: "Returns the Channel Points bet on one outcome of the latest prediction, by its exact title or its number (starting at 1). Empty when no outcome is given or it does not exist.",
			syntax:      "prediction.points option",
			examples:    []string{"prediction.points Yes", "prediction.points 1"},
			keywords:    []string{"outcome points", "points bet", "puntos apostados"},
		},
		{
			name:        "users",
			description: "Returns how many viewers bet on one outcome of the latest prediction, by its exact title or its number (starting at 1). Empty when no outcome is given or it does not exist.",
			syntax:      "prediction.users option",
			examples:    []string{"prediction.users Yes", "prediction.users 2"},
			keywords:    []string{"outcome users", "predictors", "cuantos apostaron"},
		},
		{
			name:        "result",
			description: "Returns the winning outcome of the latest prediction once the streamer has chosen it. Empty while it runs and when it was canceled.",
			syntax:      "prediction.result",
			examples:    []string{"prediction.result"},
			keywords:    []string{"prediction winner", "winning outcome", "ganador prediccion", "resultado prediccion"},
		},
	}
	for _, spec := range pollSpecs {
		keywords := append([]string{"poll", "encuesta"}, spec.keywords...)
		meta := ast.FunctionMeta{
			Description:  spec.description,
			Syntax:       spec.syntax,
			Category:     "channel",
			Examples:     append([]string(nil), spec.examples...),
			MinUserLevel: 1,
			Keywords:     keywords,
		}
		if err := r.Register("poll."+spec.name, twitchInteractionHandler("poll", pollReads[spec.name]), meta); err != nil {
			return err
		}
	}
	for _, spec := range predictionSpecs {
		keywords := append([]string{"prediction", "prediccion"}, spec.keywords...)
		meta := ast.FunctionMeta{
			Description:  spec.description,
			Syntax:       spec.syntax,
			Category:     "channel",
			Examples:     append([]string(nil), spec.examples...),
			MinUserLevel: 1,
			Keywords:     keywords,
		}
		if err := r.Register("prediction."+spec.name, twitchInteractionHandler("prediction", predictionReads[spec.name]), meta); err != nil {
			return err
		}
	}
	return nil
}
