package eventsub

// EventsubInsertDefaults returns the default document fields applied by the
// Mongoose eventsub schema on insert (setDefaultsOnInsert). Callers use a new
// map per operation; values mirror the schema defaults in
// schemas/eventsub.schema.ts.
func EventsubInsertDefaults() map[string]any {
	return map[string]any{
		"enabled":              true,
		"message":              "",
		"watchStreakEnabled":   true,
		"modiversaryMessage":   "",
		"modiversaryEnabled":   true,
		"endMessage":           "",
		"endEnabled":           false,
		"minViewers":           int32(2),
		"temporalBanMessage":   "",
		"clipEnabled":          false,
		"delay":                int32(0),
		"cheerTiers":           []any{},
		"todayFollows":         false,
		"remote_missing_since": nil,
	}
}

// InsertDefaultsForSet computes the fields that must go into $setOnInsert so an
// upserted document matches Mongoose setDefaultsOnInsert without overriding
// any explicit value already present in set.
func InsertDefaultsForSet(set map[string]any) map[string]any {
	defaults := EventsubInsertDefaults()
	out := make(map[string]any)
	for key, value := range defaults {
		if _, present := set[key]; !present {
			out[key] = value
		}
	}
	return out
}
