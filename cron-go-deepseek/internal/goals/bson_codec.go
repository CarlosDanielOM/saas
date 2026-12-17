package goals

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func rawInt64(raw map[string]any, key string) int64 {
	if raw == nil {
		return 0
	}
	value, ok := raw[key]
	if !ok || value == nil {
		return 0
	}
	number, ok := safeIntegerValue(value)
	if !ok {
		return 0
	}
	return number
}

func rawOptionalInt64(raw map[string]any, key string) *int64 {
	if raw == nil {
		return nil
	}
	value, ok := raw[key]
	if !ok || value == nil {
		return nil
	}
	number, ok := safeIntegerValue(value)
	if !ok {
		return nil
	}
	return &number
}

func rawOptionalString(raw map[string]any, key string) *string {
	if raw == nil {
		return nil
	}
	value, ok := raw[key]
	if !ok || value == nil {
		return nil
	}
	text, ok := value.(string)
	if !ok {
		return nil
	}
	return &text
}

func decodeGoalAction(raw map[string]any) *GoalAction {
	if raw == nil {
		return nil
	}
	actionType, _ := raw["type"].(string)
	text, _ := raw["text"].(string)
	return &GoalAction{Type: GoalActionType(actionType), Text: text}
}

func decodeGoalActions(raw map[string]any) *GoalActions {
	if raw == nil {
		return nil
	}
	actions := &GoalActions{}
	if completion, ok := raw["completion"]; ok && completion != nil {
		actions.Completion = decodeGoalAction(doc.Map(completion))
	}
	if failure, ok := raw["failure"]; ok && failure != nil {
		actions.Failure = decodeGoalAction(doc.Map(failure))
	}
	return actions
}

func decodeTwitchGoalAction(raw map[string]any) *TwitchGoalAction {
	if raw == nil {
		return nil
	}
	actionType, _ := raw["type"].(string)
	text, _ := raw["text"].(string)
	return &TwitchGoalAction{
		GoalAction: GoalAction{Type: GoalActionType(actionType), Text: text},
		ArmedAt:    rawInt64(raw, "armedAt"),
	}
}

func decodeTwitchGoalRule(raw map[string]any) TwitchGoalRule {
	if raw == nil {
		return TwitchGoalRule{}
	}
	typ, _ := raw["type"].(string)
	rule := TwitchGoalRule{Type: TwitchGoalType(typ)}
	if completion, ok := raw["completion"]; ok && completion != nil {
		rule.Completion = decodeTwitchGoalAction(doc.Map(completion))
	}
	if failure, ok := raw["failure"]; ok && failure != nil {
		rule.Failure = decodeTwitchGoalAction(doc.Map(failure))
	}
	return rule
}

func decodeGoalCurrency(raw map[string]any) *GoalCurrency {
	if raw == nil {
		return nil
	}
	code, _ := raw["code"].(string)
	currency := &GoalCurrency{
		Code:              code,
		BitValue:          rawInt64(raw, "bitValue"),
		SubscriptionValue: rawInt64(raw, "subscriptionValue"),
		Items:             make([]GoalCurrencyItem, 0),
	}
	if arr := doc.Array(raw, "items"); arr != nil {
		for _, element := range arr {
			itemRaw := doc.Map(element)
			if itemRaw == nil {
				continue
			}
			key, _ := itemRaw["key"].(string)
			item := GoalCurrencyItem{
				Key:            key,
				Label:          rawOptionalString(itemRaw, "label"),
				UnitAmount:     rawInt64(itemRaw, "unitAmount"),
				FeeBasisPoints: rawInt64(itemRaw, "feeBasisPoints"),
			}
			currency.Items = append(currency.Items, item)
		}
	}
	return currency
}

func decodeGoal(raw map[string]any) Goal {
	if raw == nil {
		return Goal{}
	}
	id, _ := raw["id"].(string)
	name, _ := raw["name"].(string)
	metric, _ := raw["metric"].(string)
	mode, _ := raw["mode"].(string)
	timeZone, _ := raw["timeZone"].(string)
	goal := Goal{
		ID:            id,
		Name:          name,
		Metric:        GoalMetric(metric),
		Mode:          GoalMode(mode),
		Target:        rawInt64(raw, "target"),
		CreatedAt:     rawInt64(raw, "createdAt"),
		StartsAt:      rawInt64(raw, "startsAt"),
		EndsAt:        rawOptionalInt64(raw, "endsAt"),
		WindowSeconds: rawOptionalInt64(raw, "windowSeconds"),
		TimeZone:      timeZone,
	}
	if actionsValue, ok := raw["actions"]; ok && actionsValue != nil {
		goal.Actions = decodeGoalActions(doc.Map(actionsValue))
	}
	if currencyValue, ok := raw["currency"]; ok && currencyValue != nil {
		goal.Currency = decodeGoalCurrency(doc.Map(currencyValue))
	}
	return goal
}

func decodeGoalOutcome(raw map[string]any) GoalOutcome {
	if raw == nil {
		return GoalOutcome{}
	}
	phase, _ := raw["phase"].(string)
	status, _ := raw["actionStatus"].(string)
	suppressed, _ := raw["actionSuppressed"].(string)
	return GoalOutcome{
		Phase:            GoalOutcomePhase(phase),
		Sequence:         rawInt64(raw, "sequence"),
		At:               rawInt64(raw, "at"),
		ActionStatus:     GoalActionStatus(status),
		ActionSuppressed: GoalSuppressed(suppressed),
	}
}

// GoalSet is the decoded channel_goals document.
type GoalSet struct {
	ID             string
	Revision       int64
	Goals          []Goal
	Outcomes       map[string]GoalOutcome
	MonthlyCursors map[string]string
	TwitchActions  []TwitchGoalRule
}

// GoalProgress is the progress subset loaded during completion.
type GoalProgress struct {
	Outcomes       map[string]GoalOutcome
	MonthlyCursors map[string]string
	TwitchActions  []TwitchGoalRule
}

func decodeOutcomes(raw map[string]any) map[string]GoalOutcome {
	outcomes := make(map[string]GoalOutcome)
	if raw == nil {
		return outcomes
	}
	for key, value := range raw {
		entry := doc.Map(value)
		if entry == nil {
			continue
		}
		outcomes[key] = decodeGoalOutcome(entry)
	}
	return outcomes
}

func decodeMonthlyCursors(raw map[string]any) map[string]string {
	cursors := make(map[string]string)
	if raw == nil {
		return cursors
	}
	for key, value := range raw {
		if text, ok := value.(string); ok {
			cursors[key] = text
		}
	}
	return cursors
}

func decodeTwitchRules(value any) []TwitchGoalRule {
	arr := doc.Array(value)
	if arr == nil {
		return nil
	}
	rules := make([]TwitchGoalRule, 0, len(arr))
	for _, element := range arr {
		raw := doc.Map(element)
		if raw == nil {
			continue
		}
		rules = append(rules, decodeTwitchGoalRule(raw))
	}
	return rules
}

func decodeGoalSetDocument(raw map[string]any) *GoalSet {
	if raw == nil {
		return nil
	}
	id, _ := raw["_id"].(string)
	if id == "" {
		if oid, ok := raw["_id"].(bson.ObjectID); ok {
			id = oid.Hex()
		}
	}
	goalSet := &GoalSet{
		ID:             id,
		Revision:       rawInt64(raw, "revision"),
		Goals:          make([]Goal, 0),
		Outcomes:       decodeOutcomes(doc.Map(raw, "outcomes")),
		MonthlyCursors: decodeMonthlyCursors(doc.Map(raw, "monthlyCursors")),
		TwitchActions:  decodeTwitchRules(raw["twitchActions"]),
	}
	if arr := doc.Array(raw, "goals"); arr != nil {
		for _, element := range arr {
			goalRaw := doc.Map(element)
			if goalRaw == nil {
				continue
			}
			goalSet.Goals = append(goalSet.Goals, decodeGoal(goalRaw))
		}
	}
	return goalSet
}

func decodeGoalProgress(raw map[string]any) *GoalProgress {
	if raw == nil {
		return nil
	}
	return &GoalProgress{
		Outcomes:       decodeOutcomes(doc.Map(raw, "outcomes")),
		MonthlyCursors: decodeMonthlyCursors(doc.Map(raw, "monthlyCursors")),
		TwitchActions:  decodeTwitchRules(raw["twitchActions"]),
	}
}

func encodeGoalAction(action GoalAction) bson.M {
	return bson.M{"type": string(action.Type), "text": action.Text}
}

func encodeGoalActions(actions *GoalActions) bson.M {
	out := bson.M{}
	if actions == nil {
		return out
	}
	if actions.Completion != nil {
		out["completion"] = encodeGoalAction(*actions.Completion)
	}
	if actions.Failure != nil {
		out["failure"] = encodeGoalAction(*actions.Failure)
	}
	return out
}

func encodeGoalCurrency(currency *GoalCurrency) bson.M {
	if currency == nil {
		return nil
	}
	items := make(bson.A, 0, len(currency.Items))
	for _, item := range currency.Items {
		entry := bson.M{
			"key":            item.Key,
			"unitAmount":     float64(item.UnitAmount),
			"feeBasisPoints": float64(item.FeeBasisPoints),
		}
		if item.Label != nil {
			entry["label"] = *item.Label
		}
		items = append(items, entry)
	}
	return bson.M{
		"code":              currency.Code,
		"bitValue":          float64(currency.BitValue),
		"subscriptionValue": float64(currency.SubscriptionValue),
		"items":             items,
	}
}

func encodeGoal(goal Goal) bson.M {
	out := bson.M{
		"id":        goal.ID,
		"name":      goal.Name,
		"metric":    string(goal.Metric),
		"mode":      string(goal.Mode),
		"target":    float64(goal.Target),
		"createdAt": float64(goal.CreatedAt),
		"startsAt":  float64(goal.StartsAt),
	}
	if goal.Actions != nil {
		out["actions"] = encodeGoalActions(goal.Actions)
	}
	if goal.EndsAt != nil {
		out["endsAt"] = float64(*goal.EndsAt)
	}
	if goal.WindowSeconds != nil {
		out["windowSeconds"] = float64(*goal.WindowSeconds)
	}
	if goal.Currency != nil {
		out["currency"] = encodeGoalCurrency(goal.Currency)
	}
	if goal.TimeZone != "" {
		out["timeZone"] = goal.TimeZone
	}
	return out
}

func encodeGoals(goals []Goal) bson.A {
	out := make(bson.A, 0, len(goals))
	for _, goal := range goals {
		out = append(out, encodeGoal(goal))
	}
	return out
}

func encodeGoalOutcome(outcome GoalOutcome) bson.M {
	out := bson.M{
		"phase":        string(outcome.Phase),
		"sequence":     float64(outcome.Sequence),
		"at":           float64(outcome.At),
		"actionStatus": string(outcome.ActionStatus),
	}
	if outcome.ActionSuppressed != "" {
		out["actionSuppressed"] = string(outcome.ActionSuppressed)
	}
	return out
}

func encodeTwitchGoalAction(action TwitchGoalAction) bson.M {
	return bson.M{
		"type":    string(action.Type),
		"text":    action.Text,
		"armedAt": float64(action.ArmedAt),
	}
}

func encodeTwitchRules(rules []TwitchGoalRule) bson.A {
	out := make(bson.A, 0, len(rules))
	for _, rule := range rules {
		entry := bson.M{"type": string(rule.Type)}
		if rule.Completion != nil {
			entry["completion"] = encodeTwitchGoalAction(*rule.Completion)
		}
		if rule.Failure != nil {
			entry["failure"] = encodeTwitchGoalAction(*rule.Failure)
		}
		out = append(out, entry)
	}
	return out
}

// Contribution is one goal_contributions document.
type Contribution struct {
	Channel    string
	Goal       string
	OccurredAt int64
	Amount     int64
	ExpiresAt  *time.Time
}

func encodeContribution(contribution Contribution) bson.M {
	out := bson.M{
		"channel":    contribution.Channel,
		"goal":       contribution.Goal,
		"occurredAt": float64(contribution.OccurredAt),
		"amount":     float64(contribution.Amount),
	}
	if contribution.ExpiresAt != nil {
		out["expiresAt"] = contribution.ExpiresAt.UTC()
	}
	return out
}

func decodeContribution(raw map[string]any) *Contribution {
	if raw == nil {
		return nil
	}
	channel, _ := raw["channel"].(string)
	goal, _ := raw["goal"].(string)
	contribution := &Contribution{
		Channel:    channel,
		Goal:       goal,
		OccurredAt: rawInt64(raw, "occurredAt"),
		Amount:     rawInt64(raw, "amount"),
	}
	if value, ok := raw["expiresAt"]; ok && value != nil {
		switch v := value.(type) {
		case time.Time:
			expires := v
			contribution.ExpiresAt = &expires
		case bson.DateTime:
			expires := v.Time()
			contribution.ExpiresAt = &expires
		}
	}
	return contribution
}

// CustomReceipt is one goal_custom_receipts document.
type CustomReceipt struct {
	ID              string
	Channel         string
	Fingerprint     string
	ItemKey         string
	Quantity        int64
	OccurredAt      float64
	JournaledAt     float64
	TimestampsValid bool
}

func encodeCustomReceipt(receipt CustomReceipt) bson.M {
	return bson.M{
		"channel":     receipt.Channel,
		"fingerprint": receipt.Fingerprint,
		"itemKey":     receipt.ItemKey,
		"quantity":    float64(receipt.Quantity),
		"occurredAt":  receipt.OccurredAt,
		"journaledAt": receipt.JournaledAt,
	}
}

func decodeCustomReceipt(raw map[string]any) *CustomReceipt {
	if raw == nil {
		return nil
	}
	id, _ := raw["_id"].(string)
	if id == "" {
		if oid, ok := raw["_id"].(bson.ObjectID); ok {
			id = oid.Hex()
		}
	}
	channel, _ := raw["channel"].(string)
	fingerprint, _ := raw["fingerprint"].(string)
	itemKey, _ := raw["itemKey"].(string)
	receipt := &CustomReceipt{
		ID:          id,
		Channel:     channel,
		Fingerprint: fingerprint,
		ItemKey:     itemKey,
		Quantity:    rawInt64(raw, "quantity"),
	}
	occurred, occurredOK := finiteNumber(raw["occurredAt"])
	journaled, journaledOK := finiteNumber(raw["journaledAt"])
	receipt.OccurredAt = occurred
	receipt.JournaledAt = journaled
	receipt.TimestampsValid = occurredOK && journaledOK
	return receipt
}

func encodeStoredTwitchGoals(stored *StoredTwitchGoals) bson.M {
	if stored == nil {
		return bson.M{}
	}
	goals := make(bson.A, 0, len(stored.Goals))
	for _, goal := range stored.Goals {
		entry := bson.M{
			"id":           goal.ID,
			"type":         string(goal.Type),
			"description":  goal.Description,
			"current":      float64(goal.Current),
			"target":       float64(goal.Target),
			"startedAt":    goal.StartedAt,
			"phase":        string(goal.Phase),
			"achieved":     nil,
			"endedAt":      nil,
			"eventAt":      nil,
			"seenAt":       nil,
			"missingSince": nil,
			"seenBelow":    goal.SeenBelow,
			"aboveSeenAt":  nil,
			"reachedAt":    nil,
			"reachedBy":    nil,
		}
		if goal.Achieved != nil {
			entry["achieved"] = *goal.Achieved
		}
		if goal.EndedAt != nil {
			entry["endedAt"] = *goal.EndedAt
		}
		if goal.EventAt != nil {
			entry["eventAt"] = *goal.EventAt
		}
		if goal.SeenAt != nil {
			entry["seenAt"] = *goal.SeenAt
		}
		if goal.MissingSince != nil {
			entry["missingSince"] = *goal.MissingSince
		}
		if goal.AboveSeenAt != nil {
			entry["aboveSeenAt"] = *goal.AboveSeenAt
		}
		if goal.ReachedAt != nil {
			entry["reachedAt"] = *goal.ReachedAt
		}
		if goal.ReachedBy != "" {
			entry["reachedBy"] = goal.ReachedBy
		}
		goals = append(goals, entry)
	}
	receipts := make(bson.A, 0, len(stored.Receipts))
	for _, receipt := range stored.Receipts {
		receipts = append(receipts, receipt)
	}
	var access any
	if stored.Access != "" {
		access = stored.Access
	}
	var checkedAt any
	if stored.CheckedAt != nil {
		checkedAt = *stored.CheckedAt
	}
	return bson.M{
		"goals":     goals,
		"receipts":  receipts,
		"access":    access,
		"checkedAt": checkedAt,
	}
}

func decodeTwitchGoal(raw map[string]any) TwitchGoal {
	if raw == nil {
		return TwitchGoal{}
	}
	id, _ := raw["id"].(string)
	typ, _ := raw["type"].(string)
	description, _ := raw["description"].(string)
	startedAt, _ := raw["startedAt"].(string)
	phase, _ := raw["phase"].(string)
	reachedBy, _ := raw["reachedBy"].(string)
	goal := TwitchGoal{
		ID:           id,
		Type:         TwitchGoalType(typ),
		Description:  description,
		Current:      rawInt64(raw, "current"),
		Target:       rawInt64(raw, "target"),
		StartedAt:    startedAt,
		Phase:        TwitchGoalPhase(phase),
		EndedAt:      rawOptionalString(raw, "endedAt"),
		EventAt:      rawOptionalString(raw, "eventAt"),
		SeenAt:       rawOptionalString(raw, "seenAt"),
		MissingSince: rawOptionalString(raw, "missingSince"),
		SeenBelow:    doc.Bool(raw, "seenBelow"),
		AboveSeenAt:  rawOptionalString(raw, "aboveSeenAt"),
		ReachedAt:    rawOptionalString(raw, "reachedAt"),
		ReachedBy:    reachedBy,
	}
	if achieved, ok := raw["achieved"]; ok && achieved != nil {
		if flag, ok := achieved.(bool); ok {
			goal.Achieved = &flag
		}
	}
	return goal
}

func decodeStoredTwitchGoals(raw map[string]any) *StoredTwitchGoals {
	if raw == nil {
		return nil
	}
	stored := &StoredTwitchGoals{
		Goals:    make([]TwitchGoal, 0),
		Receipts: make([]string, 0),
	}
	if goals := doc.Array(raw, "goals"); goals != nil {
		for _, element := range goals {
			goalRaw := doc.Map(element)
			if goalRaw == nil {
				continue
			}
			stored.Goals = append(stored.Goals, decodeTwitchGoal(goalRaw))
		}
	}
	if receipts := doc.Array(raw, "receipts"); receipts != nil {
		for _, element := range receipts {
			if text, ok := element.(string); ok {
				stored.Receipts = append(stored.Receipts, text)
			}
		}
	}
	if access, ok := raw["access"].(string); ok {
		stored.Access = access
	}
	stored.CheckedAt = rawOptionalString(raw, "checkedAt")
	return stored
}
