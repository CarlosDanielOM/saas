package twitch

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// PlanCacheVersionField is internal cache metadata, never returned in accounts.
const PlanCacheVersionField = "__polar_plan_version"

const (
	accountsListKey  = "twitch:accounts"
	streamersByIDKey = "streamers:by:id"
	accountScanMatch = "accounts:twitch:*:data"
)

// PlanCacheFenceKey is the per-account plan fence written by billing.
func PlanCacheFenceKey(id string) string { return "twitch:" + id + ":ai:credits:plan-version" }

// PlanCacheVersion is planCacheVersion(at, key): 13-digit epoch milliseconds,
// a colon and the event key, or "" when either is missing.
func PlanCacheVersion(at *time.Time, key string) string {
	if at == nil || key == "" {
		return ""
	}
	return planVersionFromMillis(at.UnixMilli(), key)
}

func planVersionFromMillis(ms int64, key string) string {
	digits := strconv.FormatInt(ms, 10)
	if len(digits) < 13 {
		digits = strings.Repeat("0", 13-len(digits)) + digits
	}
	return fmt.Sprintf("%s:%s", digits, key)
}

func accountDataKey(id string) string { return "accounts:twitch:" + id + ":data" }

// cacheField keeps the insertion order of the TypeScript cache object.
type cacheField struct{ key, value string }

type cacheRecord []cacheField

func (r cacheRecord) pairs(version string) []string {
	out := make([]string, 0, 2*len(r)+2)
	for _, f := range r {
		out = append(out, f.key, f.value)
	}
	return append(out, PlanCacheVersionField, version)
}

func (r cacheRecord) toMap() map[string]string {
	out := make(map[string]string, len(r))
	for _, f := range r {
		out[f.key] = f.value
	}
	return out
}
