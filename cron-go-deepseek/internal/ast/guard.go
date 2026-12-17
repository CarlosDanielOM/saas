package ast

import "context"

type aiToolExecutionContextKey struct{}

// WithAIToolExecution marks ctx as executing inside the LLM AST_PARSER tool.
// The marker travels through deferred command references so direct $(ai)
// calls and new deferred timers cannot start another provider call.
func WithAIToolExecution(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, aiToolExecutionContextKey{}, true)
}

// IsAIToolExecutionContext reports whether ctx belongs to the LLM AST_PARSER
// tool execution tree.
func IsAIToolExecutionContext(ctx context.Context) bool {
	return ctx != nil && ctx.Value(aiToolExecutionContextKey{}) != nil
}

func nodeMatches(node Node, match func(Node) bool) bool {
	if node == nil {
		return false
	}
	if match(node) {
		return true
	}
	checkAccessor := func(accessor *ArrayAccessor) bool {
		if accessor == nil {
			return false
		}
		return nodeMatches(accessor.Index, match)
	}
	switch typed := node.(type) {
	case *RootNode:
		for _, child := range typed.Children {
			if nodeMatches(child, match) {
				return true
			}
		}
	case *FunctionNode:
		for _, arg := range typed.Args {
			if nodeMatches(arg, match) {
				return true
			}
		}
	case *SetVarNode:
		return nodeMatches(typed.Value, match) || checkAccessor(typed.Accessor) || nodeMatches(typed.UserSelector, match)
	case *GetVarNode:
		return checkAccessor(typed.Accessor) || nodeMatches(typed.UserSelector, match)
	case *ExistsNode:
		return checkAccessor(typed.Accessor) || nodeMatches(typed.UserSelector, match)
	case *DeleteVarNode:
		return checkAccessor(typed.Accessor) || nodeMatches(typed.UserSelector, match)
	case *CommandRefNode:
		for _, arg := range typed.Args {
			if nodeMatches(arg, match) {
				return true
			}
		}
	case *LoopAssignNode:
		return nodeMatches(typed.Value, match)
	case *BinaryExpressionNode:
		return nodeMatches(typed.Left, match) || nodeMatches(typed.Right, match)
	case *UnaryExpressionNode:
		return nodeMatches(typed.Argument, match)
	case *TernaryExpressionNode:
		return nodeMatches(typed.Test, match) || nodeMatches(typed.Consequent, match) || nodeMatches(typed.Alternate, match)
	case *TemplateNode:
		for _, segment := range typed.Segments {
			if nodeMatches(segment.Node, match) {
				return true
			}
		}
	case *ArrayLiteralNode:
		for _, item := range typed.Items {
			if nodeMatches(item, match) {
				return true
			}
		}
		return checkAccessor(typed.Accessor)
	case *ForLoopNode:
		for _, child := range []Node{typed.Init, typed.Condition, typed.Update, typed.Iterable} {
			if nodeMatches(child, match) {
				return true
			}
		}
		for _, bodyNode := range typed.Body {
			if nodeMatches(bodyNode, match) {
				return true
			}
		}
	}
	return false
}

// NodeContainsFunction reports whether node contains a call to the named AST
// function, including inside deferred timer bodies.
func NodeContainsFunction(node Node, name string) bool {
	return nodeMatches(node, func(candidate Node) bool {
		function, ok := candidate.(*FunctionNode)
		return ok && function.Name == name
	})
}

// NodeContainsCommandRef reports whether node defers a stored command
// reference whose body cannot be inspected here.
func NodeContainsCommandRef(node Node) bool {
	return nodeMatches(node, func(candidate Node) bool {
		_, ok := candidate.(*CommandRefNode)
		return ok
	})
}
