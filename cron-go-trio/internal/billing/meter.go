package billing

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	MeterID         = "5103e79b-fd74-4ba8-a287-f95574f9addf"
	CacheTTLSeconds = 300
	CacheVersion    = 3
)

type Credits struct {
	Version       int     `json:"version"`
	Used          float64 `json:"used"`
	Limit         float64 `json:"limit"`
	Balance       float64 `json:"balance"`
	MeterID       string  `json:"meterId"`
	UpdatedAt     string  `json:"updatedAt"`
	Status        string  `json:"status"`
	Available     bool    `json:"available"`
	HasCreditPack bool    `json:"hasCreditPack,omitempty"`
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func number(raw any) (float64, bool) {
	var v float64
	switch x := raw.(type) {
	case float64:
		v = x
	case float32:
		v = float64(x)
	case int:
		v = float64(x)
	case int32:
		v = float64(x)
	case int64:
		v = float64(x)
	case json.Number:
		var err error
		v, err = x.Float64()
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	if !finite(v) {
		return 0, false
	}
	return v, true
}

func meterNumber(m map[string]any, key string) (float64, bool) {
	v, present := m[key]
	if v == nil {
		return 0, present
	}
	if s, ok := v.(string); ok {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, true
		}
		n, err := strconv.ParseFloat(s, 64)
		if err != nil || !finite(n) {
			return 0, false
		}
		return n, true
	}
	return number(v)
}

// Free packs add to the normal allowance unless Polar has already included
// the subscription. Preserve a negative signed balance (debt) across purchases.
func BuildCredits(meter map[string]any, tier string, at time.Time) Credits {
	plan := float64(CreditLimit(tier))
	polarLimit, _ := meterNumber(meter, "limit")
	credited, _ := meterNumber(meter, "credited_units")
	consumed, _ := meterNumber(meter, "consumed_units")
	balance, hasBalance := meterNumber(meter, "balance")
	var used float64
	switch {
	case consumed > 0:
		used = consumed
	case credited > 0 && hasBalance:
		used = max(0, credited-balance)
	case balance < 0:
		used = -balance
	}
	used = math.Round(used)
	remaining := max(0, math.Round(balance))
	includes := meter["includesPlanCredits"] == true
	pack := tier == Free && credited > 0
	hasPack := pack && (!includes || credited > plan)
	if pack && !includes {
		plan += credited
	}
	limit := math.Round(max(plan, polarLimit, credited, remaining))
	left := limit - used
	if balance > 0 {
		left = max(left, remaining)
	}
	status := "available"
	if left <= 0 {
		status = "exhausted"
	}
	return Credits{Version: CacheVersion, Used: used, Limit: limit, Balance: left, MeterID: MeterID, UpdatedAt: timestamp(at), Available: true, Status: status, HasCreditPack: hasPack}
}
