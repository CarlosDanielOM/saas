package ast

import (
	"context"
	"sort"
	"strings"
)

// MaxReferenceDepth bounds nested #(command) references.
const MaxReferenceDepth = 5

// ReferenceState is shared along one command call path. It is copied
// (as data) into timer snapshots.
type ReferenceState struct {
	VisitedCommands map[string]bool
	Depth           int
	Budget          *RefBudget
	TimerDepth      int
}

// CommandReferenceRequest is a deferred #(command) invocation. Delivery
// executes it after the surrounding message is sent.
type CommandReferenceRequest struct {
	// Effect is a forked provenance branch for authored AST; nil otherwise.
	Effect        *Effect
	ChannelID     string
	CommandName   string
	Argument      string
	EventData     map[string]any
	Authorization ExecutionAuthorization
	State         ReferenceState
}

// VisitedList returns the visited keys sorted (diagnostics, snapshots).
func (s ReferenceState) VisitedList() []string {
	out := make([]string, 0, len(s.VisitedCommands))
	for k := range s.VisitedCommands {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ApplyReferenceState installs a reference's call-path state on the context
// that will run the referenced command.
func (ec *ExecutionContext) ApplyReferenceState(s ReferenceState) {
	ec.VisitedCommands = map[string]bool{}
	for k, v := range s.VisitedCommands {
		if v {
			ec.VisitedCommands[k] = true
		}
	}
	ec.CommandRefDepth = s.Depth
	if s.Budget != nil {
		ec.Budget = s.Budget
	}
	ec.TimerDepth = s.TimerDepth
}

func (e *Engine) evalCommandRef(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	name := Lower(Trim(n.CommandName))
	depth := ec.CommandRefDepth
	key := ec.BroadcasterID + ":" + name
	if depth >= MaxReferenceDepth || ec.VisitedCommands[key] || ec.Budget.Remaining() <= 0 {
		return "", ec, nil
	}
	values := make([]string, 0, len(n.Args))
	cur := ec
	for _, arg := range n.Args {
		v, out, err := e.eval(ctx, arg, cur)
		if err != nil {
			return nil, out, err
		}
		cur = out
		values = append(values, Text(v))
	}
	if !cur.Budget.take() {
		return "", cur, nil
	}
	var effect *Effect
	if cur.SkipFunctionPermissions && cur.Authorization != nil && cur.Authorization.Origin == "authored" {
		effect = cur.Effect.Fork()
	}
	eventData := make(map[string]any, len(cur.EventData)+3)
	for k, v := range cur.EventData {
		eventData[k] = v
	}
	eventData["chatter_user_id"] = orText(cur.UserID, cur.BroadcasterID)
	eventData["chatter_user_login"] = orText(cur.UserLogin, cur.BroadcasterID)
	eventData["chatter_user_name"] = orText(cur.UserDisplayName, cur.UserLogin, cur.BroadcasterID)

	visited := make(map[string]bool, len(ec.VisitedCommands)+1)
	for k, v := range ec.VisitedCommands {
		if v {
			visited[k] = true
		}
	}
	visited[key] = true
	cur.Run.AddReference(CommandReferenceRequest{
		Effect:        effect,
		ChannelID:     cur.BroadcasterID,
		CommandName:   name,
		Argument:      strings.Join(values, " "),
		EventData:     eventData,
		Authorization: ResolveReferenceAuthorization(cur),
		State: ReferenceState{
			VisitedCommands: visited,
			Depth:           depth + 1,
			Budget:          cur.Budget,
			TimerDepth:      cur.TimerDepth,
		},
	})
	return "", cur, nil
}

func orText(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
