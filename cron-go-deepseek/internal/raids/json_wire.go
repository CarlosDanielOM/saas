package raids

import "dimacron/internal/wire"

// MarshalJSONNoEscape mirrors JSON.stringify's native UTF-8 output through
// the shared wire helper: HTML characters and U+2028/U+2029 stay literal, and
// no trailing newline is written.
func MarshalJSONNoEscape(value any) ([]byte, error) {
	return wire.MarshalJSON(value)
}
