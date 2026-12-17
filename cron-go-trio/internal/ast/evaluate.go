package ast

import (
	"context"
	"math"
	"strings"
)

func (e *Engine) eval(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	if err := ctx.Err(); err != nil {
		return nil, ec, err
	}
	if n == nil {
		return "", ec, nil
	}
	switch n.Type {
	case NodeLiteral:
		return n.Literal, ec, nil

	case NodeLoopVar:
		if v, ok := ec.LoopVars[n.Name]; ok {
			return v, ec, nil
		}
		return "#" + n.Name, ec, nil

	case NodeLoopAssign:
		var next Value
		cur := ec
		if n.Value != nil {
			v, out, err := e.eval(ctx, n.Value, ec)
			if err != nil {
				return nil, out, err
			}
			next, cur = v, out
		}
		current, has := cur.LoopVars[n.Name]
		resolved := applyLoopAssignment(current, has, n.Operator, next)
		if cur.LoopVars == nil {
			cur.LoopVars = map[string]string{}
		}
		cur.LoopVars[n.Name] = resolved
		return resolved, cur, nil

	case NodeGetVar:
		return e.evalGetVar(ctx, n, ec)
	case NodeSetVar:
		return e.evalSetVar(ctx, n, ec)
	case NodeExists:
		return e.evalExists(ctx, n, ec)
	case NodeDeleteVar:
		return e.evalDeleteVar(ctx, n, ec)

	case NodeFunction:
		return e.evalFunction(ctx, n, ec)

	case NodeBinary:
		left, lc, err := e.eval(ctx, n.Left, ec)
		if err != nil {
			return nil, lc, err
		}
		right, rc, err := e.eval(ctx, n.Right, lc)
		if err != nil {
			return nil, rc, err
		}
		return binary(n.Operator, left, right), rc, nil

	case NodeUnary:
		v, out, err := e.eval(ctx, n.Argument, ec)
		if err != nil {
			return nil, out, err
		}
		num := toNumberSafe(v)
		if n.Operator == "-" {
			num = -num
		}
		return FormatNumber(num), out, nil

	case NodeTernary:
		test, tc, err := e.eval(ctx, n.Test, ec)
		if err != nil {
			return nil, tc, err
		}
		branch := n.Else
		if IsTruthy(test) {
			branch = n.Then
		}
		return e.eval(ctx, branch, tc)

	case NodeTemplate:
		var b strings.Builder
		cur := ec
		for _, seg := range n.Segments {
			if seg.Expr == nil {
				b.WriteString(seg.Text)
				continue
			}
			v, out, err := e.eval(ctx, seg.Expr, cur)
			if err != nil {
				return nil, out, err
			}
			cur = out
			b.WriteString(Text(v))
		}
		return b.String(), cur, nil

	case NodeArrayLiteral:
		return e.evalArrayLiteral(ctx, n, ec)

	case NodeForLoop:
		return e.evalForLoop(ctx, n, ec)

	case NodeCustom:
		// This diagnostic is the complete custom-node result in evaluator.ts.
		// A saved node's data is opaque and must never be executed.
		return "[Custom node not implemented: " + n.CustomType + "]", ec, nil

	case NodeCommandRef:
		return e.evalCommandRef(ctx, n, ec)

	case NodeRoot:
		var parts []string
		cur := ec
		for _, child := range n.Children {
			v, out, err := e.eval(ctx, child, cur)
			if err != nil {
				return nil, out, err
			}
			cur = out
			if v != nil {
				if s, isStr := v.(string); !isStr || s != "" {
					parts = append(parts, JSString(v))
				}
			}
		}
		return strings.Join(parts, " "), cur, nil
	}
	return "", ec, nil
}

func (e *Engine) evalFunction(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	// Timer bodies are programs to execute later, never eager arguments.
	if n.Name == ReservedTimer {
		return e.evalTimer(ctx, n, ec)
	}
	args := make([]Value, 0, len(n.Args))
	cur := ec
	for _, arg := range n.Args {
		v, out, err := e.eval(ctx, arg, cur)
		if err != nil {
			return nil, out, err
		}
		cur = out
		args = append(args, v)
	}
	entry, ok := e.functions.Lookup(n.Name)
	if !ok {
		return "[Unknown function: " + n.Name + "]", cur, nil
	}
	// Only AI-generated AST is gated here; authored AST is gated by its
	// command level or event ownership.
	required := entry.Metadata.RequiredLevel()
	actual := cur.UserLevel
	if !cur.SkipFunctionPermissions && actual < required {
		return PermissionDeniedMessage(n.Name, required, actual), cur, nil
	}
	v, err := e.invoke(ctx, entry, args, cur)
	if err != nil {
		return nil, cur, err
	}
	return v, cur, nil
}

func (e *Engine) evalArrayLiteral(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	values := make([]string, 0, len(n.Items))
	cur := ec
	for _, item := range n.Items {
		v, out, err := e.eval(ctx, item, cur)
		if err != nil {
			return nil, out, err
		}
		cur = out
		values = append(values, Text(v))
	}
	if n.Accessor != nil {
		switch n.Accessor.Type {
		case AccessIndex:
			iv, out, err := e.eval(ctx, n.Accessor.Index, cur)
			if err != nil {
				return nil, out, err
			}
			if idx := resolveArrayIndex(iv, len(values)); idx >= 0 {
				return values[idx], out, nil
			}
			return "", out, nil
		case AccessRandom:
			if len(values) == 0 {
				return "", cur, nil
			}
			return values[e.randomIndex(len(values))], cur, nil
		case AccessLength:
			return FormatNumber(float64(len(values))), cur, nil
		}
	}
	return values, cur, nil
}

func binary(op string, left, right Value) Value {
	switch op {
	case "+", "-", "*", "/", "%":
		l, r := toNumberSafe(left), toNumberSafe(right)
		var result float64
		switch op {
		case "+":
			result = l + r
		case "-":
			result = l - r
		case "*":
			result = l * r
		case "/":
			if r != 0 {
				result = l / r
			}
		case "%":
			if r != 0 {
				result = math.Mod(l, r)
			}
		}
		if !isInteger(result) {
			result = jsRound(result*1000000) / 1000000
		}
		return FormatNumber(result)
	case "==", "!=", ">=", "<=", ">", "<", "=", "~=", "<>":
		if safeCompare(JSString(left), op, JSString(right)) {
			return "true"
		}
		return "false"
	}
	return ""
}

// isStrictNumber matches ^-?\d+(\.\d+)?$.
func isStrictNumber(s string) bool {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	start := i
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	if i == start {
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		fracStart := i
		for i < len(s) && isDigit(s[i]) {
			i++
		}
		if i == fracStart {
			return false
		}
	}
	return i == len(s)
}

// safeCompare compares numerically only when both sides are plain numbers;
// otherwise case-insensitively for equality and by UTF-8 bytes for order.
func safeCompare(left, op, right string) bool {
	l, r := Trim(left), Trim(right)
	numeric := isStrictNumber(l) && isStrictNumber(r)
	var ln, rn float64
	if numeric {
		ln, rn = StringToNumber(l), StringToNumber(r)
	}
	switch op {
	case "==", "=":
		if numeric {
			return ln == rn
		}
		return Lower(l) == Lower(r)
	case "!=", "<>":
		if numeric {
			return ln != rn
		}
		return Lower(l) != Lower(r)
	case ">":
		if numeric {
			return ln > rn
		}
		return l > r
	case "<":
		if numeric {
			return ln < rn
		}
		return l < r
	case ">=":
		if numeric {
			return ln >= rn
		}
		return l >= r
	case "<=":
		if numeric {
			return ln <= rn
		}
		return l <= r
	case "~=":
		return strings.Contains(Lower(l), Lower(r))
	}
	return false
}

// applyLoopAssignment applies =, +=, -=, *=, /=, %=, ++ and -- to a loop
// value.
func applyLoopAssignment(current string, has bool, op string, value Value) string {
	cur := Value(current)
	if !has {
		cur = nil
	}
	switch op {
	case "++":
		return FormatNumber(toNumberSafe(cur) + 1)
	case "--":
		return FormatNumber(toNumberSafe(cur) - 1)
	}
	next := Text(value)
	switch op {
	case "=":
		return next
	case "+=":
		l, r := StringToNumber(Text(cur)), StringToNumber(next)
		if !math.IsNaN(l) && !math.IsInf(l, 0) && !math.IsNaN(r) && !math.IsInf(r, 0) {
			return FormatNumber(l + r)
		}
		return Text(cur) + next
	}
	l, r := toNumberSafe(cur), toNumberSafe(next)
	switch op {
	case "-=":
		return FormatNumber(l - r)
	case "*=":
		return FormatNumber(l * r)
	case "/=":
		if r == 0 {
			return "0"
		}
		return FormatNumber(l / r)
	case "%=":
		if r == 0 {
			return "0"
		}
		return FormatNumber(math.Mod(l, r))
	}
	return next
}
