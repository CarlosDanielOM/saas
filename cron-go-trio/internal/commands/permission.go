package commands

import (
	"math"
	"regexp"
	"strconv"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

type expression struct {
	op, value string
	level     float64
	children  []*expression
}

var (
	loginPattern      = regexp.MustCompile("^[a-zA-Z0-9_]{1,25}$")
	idPattern         = regexp.MustCompile("^[0-9]{1,20}$")
	legacyLevelPrefix = regexp.MustCompile("^[+-]?[0-9]+")
)

// A Mixed policy must contain a number. BSON Decimal128 is an object in
// the original handler, even when it represents an integer.
func numericLevel(value any) (float64, bool) {
	switch value.(type) {
	case int, int32, int64, float32, float64:
		n := doc.Float(value)
		return n, doc.IsFinite(n)
	}
	return 0, false
}

func legacyLevel(value any) float64 {
	if n, ok := numericLevel(value); ok {
		return n
	}
	raw := legacyLevelPrefix.FindString(doc.Trimmed(value))
	n, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0
	}
	return n
}

// Always validate the entire stored expression before granting any
// permission, including the broadcaster override and short-circuit OR.
func validate(raw any, depth int, remaining *int) *expression {
	if depth > 4 || *remaining == 0 {
		return nil
	}
	*remaining--
	fields := doc.Map(raw)
	if len(fields) != 1 {
		return nil
	}
	for op, value := range fields {
		e := &expression{op: op}
		switch op {
		case "role":
			e.value = doc.String(value)
			if !ast.IsRoleTag(e.value) {
				return nil
			}
		case "level":
			level, ok := numericLevel(value)
			if !ok || level != math.Trunc(level) || level < 1 || level > 10 {
				return nil
			}
			e.level = level
		case "user":
			e.value = doc.String(value, "id")
			if len(doc.Map(value)) != 2 || !idPattern.MatchString(e.value) || !loginPattern.MatchString(doc.String(value, "login")) {
				return nil
			}
		case "not":
			child := validate(value, depth+1, remaining)
			if child == nil {
				return nil
			}
			e.children = []*expression{child}
		case "and", "or":
			items := doc.Array(value)
			if len(items) == 0 || len(items) > *remaining {
				return nil
			}
			for _, item := range items {
				child := validate(item, depth+1, remaining)
				if child == nil {
					return nil
				}
				e.children = append(e.children, child)
			}
		default:
			return nil
		}
		return e
	}
	return nil
}

// Synthetic requests can lack a user ID. In that case a named-account
// test remains unknown through negation.
type decision int

const (
	deny    decision = -1
	unknown decision = 0
	grant   decision = 1
)

func decide(b bool) decision {
	if b {
		return grant
	}
	return deny
}

func (e *expression) eval(p ast.Identity) decision {
	switch e.op {
	case "role":
		return decide(e.value == "everyone" || p.Has(e.value))
	case "level":
		return decide(float64(p.Level) >= e.level)
	case "user":
		if p.UserID == "" {
			return unknown
		}
		return decide(p.UserID == e.value)
	case "not":
		return -e.children[0].eval(p)
	default:
		decisive := decide(e.op == "or")
		result := -decisive
		for _, child := range e.children {
			answer := child.eval(p)
			if answer == decisive {
				return decisive
			}
			if answer == unknown {
				result = unknown
			}
		}
		return result
	}
}

func (e *expression) flatLeaves() []*expression {
	if e.op == "role" || e.op == "user" {
		return []*expression{e}
	}
	if e.op != "or" {
		return nil
	}
	for _, child := range e.children {
		if child.op != "role" && child.op != "user" {
			return nil
		}
	}
	return e.children
}

// The dashboard's flat allow/exclude rules give named accounts priority
// over roles, and specific roles priority over the Everyone default.
func (e *expression) access(p ast.Identity) bool {
	if p.Has("broadcaster") {
		return true
	}
	var allows, excludes []*expression
	switch e.op {
	case "and":
		if len(e.children) != 2 || e.children[1].op != "not" {
			return e.eval(p) == grant
		}
		allows = e.children[0].flatLeaves()
		excludes = e.children[1].children[0].flatLeaves()
		if allows == nil || excludes == nil {
			return e.eval(p) == grant
		}
	case "not":
		excludes = e.children[0].flatLeaves()
		if excludes == nil {
			return e.eval(p) == grant
		}
	default:
		allows = e.flatLeaves()
		if allows == nil {
			return e.eval(p) == grant
		}
	}
	for _, x := range excludes {
		if x.op == "user" && p.UserID == "" {
			return e.eval(p) == grant
		}
	}
	match := func(leaves []*expression, op string) bool {
		for _, leaf := range leaves {
			if op == "everyone" && leaf.op == "role" && leaf.value == "everyone" {
				return true
			}
			if leaf.op == op && leaf.value != "everyone" && leaf.eval(p) == grant {
				return true
			}
		}
		return false
	}
	for _, kind := range []string{"user", "role"} {
		if match(excludes, kind) {
			return false
		}
		if match(allows, kind) {
			return true
		}
	}
	if match(allows, "everyone") {
		return true
	}
	if match(excludes, "everyone") {
		return false
	}
	return len(allows) == 0
}

func allowed(origin string, p ast.Identity, policy, level any) bool {
	switch origin {
	case "authored":
		return true
	case "chat", "llm":
	default:
		return false
	}
	if policy == nil {
		return float64(p.Level) >= legacyLevel(level)
	}
	remaining := 25
	expr := validate(policy, 1, &remaining)
	return expr != nil && expr.access(p)
}
