package doc

import (
	"fmt"
	"strconv"
)

// EvalPair decodes the two-element Lua reply used by the follow-defense and
// raid state projections: [changedFlag, rawState]. Numeric flags and string or
// byte-slice payloads are accepted in the shapes returned by go-redis.
func EvalPair(result any) (int64, string, error) {
	switch values := result.(type) {
	case []any:
		var changed int64
		var raw string
		if len(values) > 0 {
			switch n := values[0].(type) {
			case int64:
				changed = n
			case int:
				changed = int64(n)
			case uint64:
				changed = int64(n)
			case string:
				changed, _ = strconv.ParseInt(n, 10, 64)
			case []byte:
				changed, _ = strconv.ParseInt(string(n), 10, 64)
			}
		}
		if len(values) > 1 {
			switch text := values[1].(type) {
			case string:
				raw = text
			case []byte:
				raw = string(text)
			}
		}
		return changed, raw, nil
	default:
		return 0, "", fmt.Errorf("unexpected Lua result type %T", result)
	}
}
