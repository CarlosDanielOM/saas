package platform

import (
	"bytes"
	"encoding/json"

	"dimacron/internal/wire"
)

// PrettyJSON formats value like JSON.stringify(value, null, 2): two-space
// indentation, no HTML escaping, literal UTF-8 and no trailing newline. It
// returns "{}" when value cannot be encoded.
func PrettyJSON(value any) string {
	compact, err := wire.MarshalJSON(value)
	if err != nil {
		return "{}"
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", "  "); err != nil {
		return "{}"
	}
	return out.String()
}
