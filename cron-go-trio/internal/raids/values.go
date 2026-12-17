package raids

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/shared"
)

func str(v any) string     { return doc.String(v) }
func ms(v any) int64       { return doc.Int(v) }
func date(v any) time.Time { return doc.Time(v).Truncate(time.Millisecond) }
func textValue(v any) string {
	if !doc.Truthy(v) {
		return ""
	}
	if validNumber(v) {
		return doc.FormatNumber(doc.Float(v))
	}
	if v == true {
		return "true"
	}
	return doc.String(v)
}

func validNumber(v any) bool { return shared.IsFiniteNumber(v) }

func identity(parts ...string) string {
	raw, err := doc.Marshal(parts)
	if err != nil {
		panic(err)
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}
