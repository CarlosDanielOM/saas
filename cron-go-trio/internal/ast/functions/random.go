package functions

import (
	"math"

	"dimacron/internal/ast"
)

func registerRandom(r *ast.Registry, d Deps) error {
	return registerBuiltin(r, "random", func(c *ast.Call) (ast.Value, error) {
		n := integerPrefix(textArg(c, 0))
		if n == 0 {
			n = 100
		}
		if n > 0 && n <= 1<<53 {
			return ast.FormatNumber(float64(d.Rand(int(n)))), nil
		}
		// Negative and very large limits use the source's floor(random * n).
		return ast.FormatNumber(math.Floor(float64(d.Rand(1<<53)) / (1 << 53) * n)), nil
	})
}
