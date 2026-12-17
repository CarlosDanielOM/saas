package activationreminder

import (
	"fmt"
	"math"
	"strconv"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// firstInactiveAccount mirrors user.accounts?.find(acc => !acc.actived). The
// first element whose actived field is JavaScript-falsy (missing, null, false,
// 0, empty string) wins.
func firstInactiveAccount(user map[string]any) bson.M {
	accounts := doc.Array(user, "accounts")
	for _, item := range accounts {
		account := doc.Map(item)
		if account == nil {
			continue
		}
		if !jsTruthy(doc.Get(account, "actived")) {
			return account
		}
	}
	return nil
}

func accountField(account bson.M, key string) any {
	if account == nil {
		return nil
	}
	return doc.Get(account, key)
}

func pickString(fallback string, values ...any) string {
	for _, value := range values {
		if jsTruthy(value) {
			return jsToString(value)
		}
	}
	return fallback
}

func userLanguage(user map[string]any) string {
	if language, ok := doc.Get(user, "language").(string); ok && language == "es" {
		return "es"
	}
	return "en"
}

func jsTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case int:
		return v != 0
	case int8:
		return v != 0
	case int16:
		return v != 0
	case int32:
		return v != 0
	case int64:
		return v != 0
	case uint:
		return v != 0
	case uint8:
		return v != 0
	case uint16:
		return v != 0
	case uint32:
		return v != 0
	case uint64:
		return v != 0
	case float32:
		f := float64(v)
		return f != 0 && !math.IsNaN(f)
	case float64:
		return v != 0 && !math.IsNaN(v)
	default:
		return true
	}
}

func jsToString(value any) string {
	switch v := value.(type) {
	case nil:
		return "undefined"
	case string:
		return v
	case bson.ObjectID:
		return v.Hex()
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return strconv.FormatInt(int64(v), 10)
	case int8:
		return strconv.FormatInt(int64(v), 10)
	case int16:
		return strconv.FormatInt(int64(v), 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case int64:
		return strconv.FormatInt(v, 10)
	case uint:
		return strconv.FormatUint(uint64(v), 10)
	case uint8:
		return strconv.FormatUint(uint64(v), 10)
	case uint16:
		return strconv.FormatUint(uint64(v), 10)
	case uint32:
		return strconv.FormatUint(uint64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case float32:
		return formatJSFloat(float64(v))
	case float64:
		return formatJSFloat(v)
	default:
		return fmt.Sprint(v)
	}
}

func formatJSFloat(value float64) string {
	switch {
	case math.IsNaN(value):
		return "NaN"
	case math.IsInf(value, 1):
		return "Infinity"
	case math.IsInf(value, -1):
		return "-Infinity"
	case value == 0:
		return "0"
	default:
		return strconv.FormatFloat(value, 'f', -1, 64)
	}
}
