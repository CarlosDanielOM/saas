package shared

import "dimacron/internal/doc"

// IsFiniteNumber accepts finite numeric values from decoded BSON or JSON
// and native ints, without coercing strings or booleans.
func IsFiniteNumber(v any) bool {
	switch v.(type) {
	case int, int32, int64, float32, float64:
		return doc.IsFinite(doc.Float(v))
	}
	return false
}
