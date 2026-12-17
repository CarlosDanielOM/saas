package functions

import (
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

func registerCount(r *ast.Registry, d Deps) error {
	for _, name := range []string{"count", "scount", "bits"} {
		if err := registerBuiltin(r, name, countValue); err != nil {
			return err
		}
	}
	return nil
}

func countValue(c *ast.Call) (ast.Value, error) {
	ec := c.Exec
	if c.Name == "bits" {
		if value, ok := doc.Lookup(ec.ExtraContext, "bits"); ok {
			if value == nil {
				return "null", nil
			}
			return ast.JSString(value), nil
		}
		return "0", nil
	}
	increment := 1.0
	if c.Name == "count" {
		raw := arg(c, 0)
		if !argumentTruthy(raw) {
			raw = ec.Argument
		}
		increment = integerPrefix(strings.ReplaceAll(ast.Text(raw), "+", ""))
	}
	ec.Count += increment
	ec.CountModified = true
	return ast.FormatNumber(ec.Count), nil
}
