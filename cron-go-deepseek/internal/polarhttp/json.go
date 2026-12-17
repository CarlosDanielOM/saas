package polarhttp

import (
	"bytes"
	"encoding/json"
)

// decodeJSON requires a non-empty valid JSON document on successful reads,
// matching response.json(). out == nil still validates the payload instead of
// accepting an empty or malformed success response.
func decodeJSON(payload []byte, out any) error {
	if len(bytes.TrimSpace(payload)) == 0 {
		return ErrEmptyResponse
	}
	if out == nil {
		var discard any
		return json.Unmarshal(payload, &discard)
	}
	return json.Unmarshal(payload, out)
}
