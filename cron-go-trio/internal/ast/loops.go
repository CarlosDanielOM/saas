package ast

import "context"

type loopOutcome int

const (
	loopNormal loopOutcome = iota
	loopBroke
	loopContinued
)

// evalForLoop runs range and foreach loops within the plan's depth and
// iteration limits. Loop values are copied per iteration; the context the
// loop returns carries the outer loop values back.
func (e *Engine) evalForLoop(ctx context.Context, n *Node, ec *ExecutionContext) (Value, *ExecutionContext, error) {
	depth := ec.LoopDepth
	if depth >= MaxLoopDepth(ec.UserPlan) {
		return "", ec, nil
	}
	maxIterations := MaxLoopIterations(ec.UserPlan)
	base := cloneLoopVars(ec.LoopVars)
	loopCtx := ec.Clone()
	loopCtx.LoopDepth = depth + 1
	loopCtx.LoopVars = base
	loopCtx.LoopExit = ""

	active := loopCtx
	settle := func(from *ExecutionContext, fallback map[string]string) *ExecutionContext {
		next := from.Clone()
		next.LoopDepth = loopCtx.LoopDepth
		if from.LoopVars != nil {
			next.LoopVars = cloneLoopVars(from.LoopVars)
		} else {
			next.LoopVars = cloneLoopVars(fallback)
		}
		next.LoopExit = ""
		return next
	}

	runBody := func() (loopOutcome, error) {
		body := active.Clone()
		body.LoopVars = cloneLoopVars(active.LoopVars)
		body.LoopExit = ""
		for _, bn := range n.Body {
			_, res, err := e.eval(ctx, bn, body)
			if err != nil {
				return loopNormal, err
			}
			if res.LoopVars != nil {
				body.LoopVars = cloneLoopVars(res.LoopVars)
			} else {
				body.LoopVars = cloneLoopVars(body.LoopVars)
			}
			body.LoopExit = res.LoopExit
			next := res.Clone()
			next.LoopDepth = loopCtx.LoopDepth
			next.LoopVars = cloneLoopVars(body.LoopVars)
			next.LoopExit = body.LoopExit
			active = next
			switch body.LoopExit {
			case LoopBreak:
				active.LoopExit = ""
				return loopBroke, nil
			case LoopContinue:
				active.LoopExit = ""
				return loopContinued, nil
			}
		}
		active.LoopExit = ""
		return loopNormal, nil
	}

	finish := func() (Value, *ExecutionContext, error) {
		out := active.Clone()
		out.LoopDepth = ec.LoopDepth
		out.LoopExit = ""
		out.LoopVars = ec.LoopVars
		return "", out, nil
	}

	iterations := 0
	if n.Mode == "foreach" {
		iterable := n.Iterable
		if iterable == nil {
			iterable = Lit("")
		}
		v, res, err := e.eval(ctx, iterable, loopCtx)
		if err != nil {
			return nil, res, err
		}
		active = settle(res, base)
		for _, item := range parseIterable(v) {
			if iterations >= maxIterations {
				break
			}
			if err := ctx.Err(); err != nil {
				return nil, active, err
			}
			if active.LoopVars == nil {
				active.LoopVars = map[string]string{}
			}
			active.LoopVars[n.LoopVar] = item
			outcome, err := runBody()
			if err != nil {
				return nil, active, err
			}
			iterations++
			if outcome == loopBroke {
				break
			}
		}
		return finish()
	}

	if n.Init != nil {
		_, res, err := e.eval(ctx, n.Init, loopCtx)
		if err != nil {
			return nil, res, err
		}
		active = settle(res, base)
	}
	for iterations < maxIterations {
		if err := ctx.Err(); err != nil {
			return nil, active, err
		}
		if n.Condition != nil {
			v, res, err := e.eval(ctx, n.Condition, active)
			if err != nil {
				return nil, res, err
			}
			active = settle(res, active.LoopVars)
			if !IsTruthy(v) {
				break
			}
		}
		outcome, err := runBody()
		if err != nil {
			return nil, active, err
		}
		iterations++
		if outcome == loopBroke {
			break
		}
		if n.Update != nil {
			_, res, err := e.eval(ctx, n.Update, active)
			if err != nil {
				return nil, res, err
			}
			active = settle(res, active.LoopVars)
		}
	}
	return finish()
}
