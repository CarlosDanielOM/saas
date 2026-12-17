package goals

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func mustGoal(t *testing.T, value any, plan GoalPlan, id string, now int64) *Goal {
	t.Helper()
	goal, err := NewGoal(value, plan, id, now)
	if err != nil {
		t.Fatalf("NewGoal error: %v", err)
	}
	return goal
}

func requireGoalErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var goalErr *GoalError
	if !errors.As(err, &goalErr) || goalErr.Code != code {
		t.Fatalf("error = %v, want GoalError code %q", err, code)
	}
}

func baseGoalInput() map[string]any {
	return map[string]any{
		"name":   "Community goal",
		"metric": "follows",
		"mode":   "total",
		"target": float64(100),
	}
}

func TestPlanLimitsAndMetrics(t *testing.T) {
	if GoalLimit(GoalPlanFree) != 2 || GoalLimit(GoalPlanPremium) != 3 || GoalLimit(GoalPlanPro) != 4 {
		t.Fatalf("limits = %d %d %d", GoalLimit(GoalPlanFree), GoalLimit(GoalPlanPremium), GoalLimit(GoalPlanPro))
	}
	free := GoalMetrics(GoalPlanFree)
	if len(free) != 2 || free[0] != GoalMetricFollows || free[1] != GoalMetricSubs {
		t.Fatalf("free metrics = %v", free)
	}
	paid := GoalMetrics(GoalPlanPremium)
	if len(paid) != 4 || paid[2] != GoalMetricBits || paid[3] != GoalMetricCurrency {
		t.Fatalf("paid metrics = %v", paid)
	}
}

func TestNewGoalValidation(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC).UnixMilli()
	base := baseGoalInput()
	bits := baseGoalInput()
	bits["metric"] = "bits"
	if _, err := NewGoal(bits, GoalPlanFree, "g", now); err == nil {
		t.Fatal("free bits goal must be rejected")
	} else {
		requireGoalErrorCode(t, err, "plan_required")
	}
	paidBits := mustGoal(t, bits, GoalPlanPremium, "g", now)
	if paidBits.Metric != GoalMetricBits {
		t.Fatalf("metric = %q", paidBits.Metric)
	}
	for _, metric := range []string{"follows", "subs"} {
		input := baseGoalInput()
		input["metric"] = metric
		input["mode"] = "current"
		goal := mustGoal(t, input, GoalPlanFree, "g", now)
		if goal.Mode != GoalModeCurrent || Eligible(*goal, now, now) {
			t.Fatalf("current goal eligibility = %v mode=%q", Eligible(*goal, now, now), goal.Mode)
		}
	}
	for _, plan := range []GoalPlan{GoalPlanPremium, GoalPlanPro} {
		input := baseGoalInput()
		input["metric"] = "bits"
		input["mode"] = "current"
		if _, err := NewGoal(input, plan, "g", now); err == nil {
			t.Fatalf("bits current must be rejected on %s", plan)
		}
	}
	totalGoal := mustGoal(t, base, GoalPlanFree, "g", now)
	if totalGoal.Mode != GoalModeTotal {
		t.Fatalf("total mode = %q", totalGoal.Mode)
	}
	if totalGoal.Actions == nil || totalGoal.Actions.Completion != nil || totalGoal.Actions.Failure != nil {
		t.Fatalf("default actions = %#v", totalGoal.Actions)
	}
	for _, target := range []any{float64(0), float64(-1), float64(1.5), math.NaN(), math.Inf(1), "100", int64(1_000_000_001)} {
		input := baseGoalInput()
		input["target"] = target
		if _, err := NewGoal(input, GoalPlanFree, "g", now); err == nil {
			t.Fatalf("target %v must be rejected", target)
		}
	}
	invalidValues := []any{
		nil,
		[]any{},
		map[string]any{},
	}
	for _, value := range invalidValues {
		if _, err := NewGoal(value, GoalPlanFree, "g", now); err == nil {
			t.Fatalf("invalid input %#v must be rejected", value)
		}
	}
	for _, mutate := range []func(map[string]any){
		func(m map[string]any) { m["name"] = "   " },
		func(m map[string]any) { m["metric"] = "donations" },
		func(m map[string]any) { m["mode"] = "unknown" },
		func(m map[string]any) { m["mode"] = "rolling"; m["windowSeconds"] = float64(90*86400 + 1) },
	} {
		input := baseGoalInput()
		mutate(input)
		if _, err := NewGoal(input, GoalPlanFree, "g", now); err == nil {
			t.Fatalf("input %#v must be rejected", input)
		}
	}
}

func TestEligibilityBoundaries(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC).UnixMilli()
	total := mustGoal(t, baseGoalInput(), GoalPlanFree, "g", now)
	if Eligible(*total, now-1, now) || !Eligible(*total, now, now) || Eligible(*total, now+1, now) {
		t.Fatal("total eligibility must start at creation and include occurredAt == now")
	}
	fixedInput := baseGoalInput()
	fixedInput["mode"] = "fixed"
	fixedInput["startsAt"] = time.UnixMilli(now + 1000).UTC().Format(time.RFC3339Nano)
	fixedInput["endsAt"] = time.UnixMilli(now + 2000).UTC().Format(time.RFC3339Nano)
	fixed := mustGoal(t, fixedInput, GoalPlanFree, "g", now)
	if Eligible(*fixed, now+999, now+3000) || !Eligible(*fixed, now+1000, now+3000) || Eligible(*fixed, now+2000, now+3000) {
		t.Fatal("fixed must be start-inclusive and end-exclusive")
	}
	rollingInput := baseGoalInput()
	rollingInput["mode"] = "rolling"
	rollingInput["windowSeconds"] = float64(60)
	rolling := mustGoal(t, rollingInput, GoalPlanFree, "g", now)
	if !Eligible(*rolling, now, now+59_999) || Eligible(*rolling, now, now+60_000) {
		t.Fatal("rolling expiry must be strict at boundary")
	}
	staleFixed := baseGoalInput()
	staleFixed["mode"] = "fixed"
	staleFixed["startsAt"] = time.UnixMilli(now - 120_000).UTC().Format(time.RFC3339Nano)
	staleFixed["endsAt"] = time.UnixMilli(now + 2000).UTC().Format(time.RFC3339Nano)
	if _, err := NewGoal(staleFixed, GoalPlanFree, "g", now); err == nil {
		t.Fatal("fixed start before now-60s must be rejected")
	}
}

func TestActionsValidationAndMultibyte(t *testing.T) {
	empty, err := ParseGoalActions(nil, GoalModeTotal)
	if err != nil || empty == nil || empty.Completion != nil || empty.Failure != nil {
		t.Fatalf("empty actions = %#v err=%v", empty, err)
	}
	literal := "$(chat.send literal)"
	actions, err := ParseGoalActions(map[string]any{
		"completion": map[string]any{"type": "message", "text": literal},
	}, GoalModeTotal)
	if err != nil || actions.Completion == nil || actions.Completion.Text != literal || actions.Completion.Type != GoalActionMessage {
		t.Fatalf("literal actions = %#v err=%v", actions, err)
	}
	for _, mode := range []GoalMode{GoalModeFixed, GoalModeRolling} {
		parsed, err := ParseGoalActions(map[string]any{
			"failure": map[string]any{"type": "ast", "text": "$(chat.send failed)"},
		}, mode)
		if err != nil || parsed.Failure == nil || parsed.Failure.Type != GoalActionAST {
			t.Fatalf("mode %s failure actions = %#v err=%v", mode, parsed, err)
		}
	}
	invalid := []any{
		[]any{},
		map[string]any{"unexpected": map[string]any{}},
		map[string]any{"completion": map[string]any{"type": "other", "text": "x"}},
		map[string]any{"completion": map[string]any{"type": []any{"message"}, "text": "x"}},
		map[string]any{"completion": map[string]any{"type": "message", "text": " "}},
		map[string]any{"completion": map[string]any{"type": "message", "text": strings.Repeat("x", 501)}},
		map[string]any{"completion": map[string]any{"type": "ast", "text": strings.Repeat("x", 4001)}},
		map[string]any{"failure": nil},
	}
	for _, value := range invalid {
		if _, err := ParseGoalActions(value, GoalModeRolling); err == nil {
			t.Fatalf("invalid actions %#v must be rejected", value)
		}
	}
	for _, mode := range []GoalMode{GoalModeTotal, GoalModeCurrent} {
		if _, err := ParseGoalActions(map[string]any{
			"failure": map[string]any{"type": "message", "text": "x"},
		}, mode); err == nil {
			t.Fatalf("failure action must be rejected in %s", mode)
		}
	}
	// Native UTF-8: 500 emoji are 500 code points (and 2000 bytes) and fit.
	emoji := strings.Repeat("😀", 500)
	parsed, err := ParseGoalActions(map[string]any{
		"completion": map[string]any{"type": "message", "text": "  " + emoji + "  "},
	}, GoalModeTotal)
	if err != nil || parsed.Completion == nil || parsed.Completion.Text != emoji || len(parsed.Completion.Text) != 2000 {
		t.Fatalf("multibyte action len=%d err=%v", len(parsed.Completion.Text), err)
	}
	if _, err := ParseGoalActions(map[string]any{
		"completion": map[string]any{"type": "message", "text": strings.Repeat("😀", 501)},
	}, GoalModeTotal); err == nil {
		t.Fatal("501 code points must be rejected")
	}
	name, err := GoalLabel("  " + strings.Repeat("é", 80) + "  ")
	if err != nil || name != strings.Repeat("é", 80) {
		t.Fatalf("label=%q err=%v", name, err)
	}
	if _, err := GoalLabel(strings.Repeat("é", 81)); err == nil {
		t.Fatal("81 code point label must be rejected")
	}
	if _, err := GoalLabel(strings.Repeat("😀", 40)); err != nil {
		t.Fatalf("40 emoji label failed: %v", err)
	}
}

func TestNextGoalOutcomeTransitions(t *testing.T) {
	now := time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC).UnixMilli()
	rollingInput := baseGoalInput()
	rollingInput["mode"] = "rolling"
	rollingInput["windowSeconds"] = float64(60)
	rolling := mustGoal(t, rollingInput, GoalPlanFree, "g", now)
	completed := &GoalOutcome{Phase: GoalPhaseCompleted, Sequence: 1, At: now, ActionStatus: GoalActionFinished}
	failed := &GoalOutcome{Phase: GoalPhaseFailed, Sequence: 2, At: now, ActionStatus: GoalActionFinished}
	expectPhase := func(got *GoalOutcomePhase, want GoalOutcomePhase) {
		t.Helper()
		if want == "" {
			if got != nil {
				t.Fatalf("phase = %v, want nil", *got)
			}
			return
		}
		if got == nil || *got != want {
			t.Fatalf("phase = %v, want %q", got, want)
		}
	}
	expectPhase(NextGoalOutcome(*rolling, 99, nil, now), "")
	expectPhase(NextGoalOutcome(*rolling, 100, nil, now), GoalPhaseCompleted)
	expectPhase(NextGoalOutcome(*rolling, 120, completed, now), "")
	expectPhase(NextGoalOutcome(*rolling, 99, completed, now), GoalPhaseFailed)
	expectPhase(NextGoalOutcome(*rolling, 0, failed, now), "")
	expectPhase(NextGoalOutcome(*rolling, 100, failed, now), GoalPhaseCompleted)

	fixedInput := baseGoalInput()
	fixedInput["mode"] = "fixed"
	fixedInput["startsAt"] = time.UnixMilli(now + 1000).UTC().Format(time.RFC3339Nano)
	fixedInput["endsAt"] = time.UnixMilli(now + 2000).UTC().Format(time.RFC3339Nano)
	fixed := mustGoal(t, fixedInput, GoalPlanFree, "g", now)
	expectPhase(NextGoalOutcome(*fixed, 100, nil, now), "")
	expectPhase(NextGoalOutcome(*fixed, 99, nil, now+1999), "")
	expectPhase(NextGoalOutcome(*fixed, 99, nil, now+2000), GoalPhaseFailed)
	expectPhase(NextGoalOutcome(*fixed, 100, nil, now+2000), GoalPhaseCompleted)
	for _, mode := range []GoalMode{GoalModeFixed, GoalModeTotal, GoalModeCurrent} {
		copied := *fixed
		copied.Mode = mode
		for _, phase := range []GoalOutcomePhase{GoalPhaseCompleted, GoalPhaseFailed} {
			expectPhase(NextGoalOutcome(copied, 100, &GoalOutcome{Phase: phase, Sequence: 1, At: now, ActionStatus: GoalActionError}, now+3000), "")
		}
	}
}

func currencyInput(mutator func(map[string]any)) map[string]any {
	currency := map[string]any{
		"code":              "USD",
		"bitValue":          float64(1),
		"subscriptionValue": float64(175),
		"items": []any{map[string]any{
			"key":            "streamloots_chest",
			"label":          "Chest",
			"unitAmount":     float64(250),
			"feeBasisPoints": float64(1000),
		}},
	}
	if mutator != nil {
		mutator(currency)
	}
	return map[string]any{
		"name":     "Monthly support",
		"metric":   "currency",
		"target":   float64(25_000),
		"mode":     "monthly",
		"timeZone": "America/New_York",
		"currency": currency,
	}
}

func TestCurrencyGoalValidationAndArithmetic(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC).UnixMilli()
	if _, err := NewGoal(currencyInput(nil), GoalPlanFree, "goal", now); err == nil {
		t.Fatal("currency goals require Premium")
	} else {
		requireGoalErrorCode(t, err, "plan_required")
	}
	current := currencyInput(nil)
	current["mode"] = "current"
	delete(current, "timeZone")
	if _, err := NewGoal(current, GoalPlanPremium, "goal", now); err == nil {
		t.Fatal("currency current mode must be rejected")
	}
	goal := mustGoal(t, currencyInput(nil), GoalPlanPremium, "goal", now)
	if goal.StartsAt != now || goal.Currency == nil || goal.Currency.Code != "USD" || goal.TimeZone != "America/New_York" {
		t.Fatalf("goal = %#v", goal)
	}
	bitAmount, err := GoalWeightedAmount(goal.Currency.BitValue, 250)
	if err != nil {
		t.Fatal(err)
	}
	subAmount, err := GoalWeightedAmount(goal.Currency.SubscriptionValue, 3)
	if err != nil {
		t.Fatal(err)
	}
	if bitAmount+subAmount != 775 {
		t.Fatalf("weighted total = %d", bitAmount+subAmount)
	}
	delta, err := CustomGoalDelta(goal.Currency, "streamloots_chest", 1)
	if err != nil || delta == nil || *delta != 225 {
		t.Fatalf("delta = %v err=%v", delta, err)
	}
	currencyCopy := *goal.Currency
	currencyCopy.Items = []GoalCurrencyItem{{Key: "streamloots_chest", UnitAmount: 250, FeeBasisPoints: 2000}}
	delta, err = CustomGoalDelta(&currencyCopy, "streamloots_chest", 1)
	if err != nil || delta == nil || *delta != 200 {
		t.Fatalf("20%% fee delta = %v err=%v", delta, err)
	}
	rounded, err := GoalWeightedAmountWithFee(1, 3, 5000)
	if err != nil || rounded != 2 {
		t.Fatalf("rounded = %d err=%v", rounded, err)
	}
	if delta, err := CustomGoalDelta(goal.Currency, "other_item", 1); err != nil || delta != nil {
		t.Fatalf("missing item delta = %v err=%v", delta, err)
	}
	if _, err := GoalWeightedAmount(1_000_000_000, 1_000_000_000); err == nil {
		t.Fatal("overflowing currency contribution must be rejected")
	}
	for _, quantity := range []any{float64(0), float64(-1), float64(1.5), float64(maxSafeInteger), "1"} {
		if _, err := CustomGoalDelta(goal.Currency, "streamloots_chest", quantity); err == nil {
			t.Fatalf("quantity %v must be rejected", quantity)
		}
	}
	// Rounding is integer exact: 1 * 3 * (10000-5000) + 5000 over 10000 = 2.
	// Multibyte item labels stay valid UTF-8.
	mb := mustGoal(t, currencyInput(func(c map[string]any) {
		item := c["items"].([]any)[0].(map[string]any)
		item["label"] = "  Cofre ñ😀  "
	}), GoalPlanPremium, "goal", now)
	if mb.Currency.Items[0].Label == nil || *mb.Currency.Items[0].Label != "Cofre ñ😀" {
		t.Fatalf("multibyte label = %#v", mb.Currency.Items[0].Label)
	}
}

func TestCurrencyConfigurationRejections(t *testing.T) {
	now := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC).UnixMilli()
	invalid := []func(map[string]any){
		func(c map[string]any) { c["code"] = "JPY" },
		func(c map[string]any) { c["bitValue"] = float64(-1) },
		func(c map[string]any) { c["bitValue"] = float64(1.5) },
		func(c map[string]any) { c["subscriptionValue"] = "175" },
		func(c map[string]any) { c["items"].([]any)[0].(map[string]any)["feeBasisPoints"] = float64(10001) },
		func(c map[string]any) { c["items"].([]any)[0].(map[string]any)["unitAmount"] = float64(0) },
		func(c map[string]any) { c["items"].([]any)[0].(map[string]any)["key"] = "A.b" },
		func(c map[string]any) {
			item := c["items"].([]any)[0].(map[string]any)
			c["items"] = []any{item, item}
		},
		func(c map[string]any) {
			c["bitValue"] = float64(0)
			c["subscriptionValue"] = float64(0)
			c["items"] = []any{}
		},
		func(c map[string]any) {
			c["bitValue"] = float64(0)
			c["subscriptionValue"] = float64(0)
			c["items"].([]any)[0].(map[string]any)["feeBasisPoints"] = float64(10000)
		},
	}
	for i, mutate := range invalid {
		input := currencyInput(mutate)
		if _, err := NewGoal(input, GoalPlanPremium, "goal", now); err == nil {
			t.Fatalf("invalid currency case %d must be rejected", i)
		}
	}
	valid := currencyInput(func(c map[string]any) {
		c["bitValue"] = float64(0)
		c["subscriptionValue"] = float64(0)
	})
	goal := mustGoal(t, valid, GoalPlanPremium, "goal", now)
	if len(goal.Currency.Items) != 1 {
		t.Fatalf("items = %#v", goal.Currency.Items)
	}
}

func TestMonthlyCalendarAndTimeZones(t *testing.T) {
	format := func(ms int64) string {
		return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
	}
	march, err := GoalMonthForKey("2026-03", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	if format(march.StartsAt) != "2026-03-01T05:00:00.000Z" || format(march.EndsAt) != "2026-04-01T04:00:00.000Z" {
		t.Fatalf("march = %s %s", format(march.StartsAt), format(march.EndsAt))
	}
	at, err := GoalMonthAt(march.EndsAt-1, "America/New_York")
	if err != nil || at.Key != "2026-03" {
		t.Fatalf("end-1 month = %q err=%v", at.Key, err)
	}
	at, err = GoalMonthAt(march.EndsAt, "America/New_York")
	if err != nil || at.Key != "2026-04" {
		t.Fatalf("end month = %q err=%v", at.Key, err)
	}
	november, err := GoalMonthForKey("2026-11", "America/New_York")
	if err != nil || format(november.StartsAt) != "2026-11-01T04:00:00.000Z" || format(november.EndsAt) != "2026-12-01T05:00:00.000Z" {
		t.Fatalf("november = %#v err=%v", november, err)
	}
	december, err := GoalMonthForKey("2026-12", "America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	next, err := NextGoalMonth(december.Key, "America/New_York")
	if err != nil || next.Key != "2027-01" || format(december.EndsAt) != "2027-01-01T05:00:00.000Z" {
		t.Fatalf("next december = %#v err=%v", next, err)
	}
	kathmandu, err := GoalMonthForKey("2026-10", "Asia/Kathmandu")
	if err != nil || format(kathmandu.StartsAt) != "2026-09-30T18:15:00.000Z" {
		t.Fatalf("kathmandu = %#v err=%v", kathmandu, err)
	}
	if _, err := GoalMonthForKey("2026-13", "UTC"); err == nil {
		t.Fatal("invalid month key must be rejected")
	}
	for _, zone := range []string{"Mars/Olympus", "+05:00", " UTC", "UTC ", "", "Local"} {
		input := currencyInput(nil)
		input["timeZone"] = zone
		if _, err := NewGoal(input, GoalPlanPremium, "goal", time.Now().UnixMilli()); err == nil {
			t.Fatalf("time zone %q must be rejected", zone)
		}
	}
}

func TestTwitchGoalRuleValidationAndArmedAt(t *testing.T) {
	now := int64(1_800_000_000_000)
	rule, err := TwitchGoalRuleFrom("follow", map[string]any{
		"actions": map[string]any{
			"completion": map[string]any{"type": "message", "text": "A"},
			"failure":    map[string]any{"type": "ast", "text": "$(user)"},
		},
	}, nil, now)
	if err != nil || rule == nil || rule.Completion == nil || rule.Failure == nil || rule.Completion.ArmedAt != now {
		t.Fatalf("rule = %#v err=%v", rule, err)
	}
	unchanged, err := TwitchGoalRuleFrom("follow", map[string]any{
		"actions": map[string]any{
			"completion": map[string]any{"type": "message", "text": "A"},
			"failure":    map[string]any{"type": "message", "text": "B"},
		},
	}, rule, now+5000)
	if err != nil || unchanged.Completion.ArmedAt != now || unchanged.Failure.ArmedAt != now+5000 {
		t.Fatalf("armedAt preservation failed: %#v err=%v", unchanged, err)
	}
	removed, err := TwitchGoalRuleFrom("follow", map[string]any{"actions": map[string]any{}}, rule, now+6000)
	if err != nil || removed != nil {
		t.Fatalf("removed rule = %#v err=%v", removed, err)
	}
	for _, input := range []any{
		map[string]any{"name": "x"},
		map[string]any{"actions": map[string]any{"completion": map[string]any{"type": "shell", "text": "x"}}},
		map[string]any{"actions": map[string]any{"completion": map[string]any{"type": "message", "text": "x"}, "extra": nil}},
	} {
		if _, err := TwitchGoalRuleFrom("follow", input, nil, now); err == nil {
			t.Fatalf("invalid twitch rule %#v must fail", input)
		}
	}
	if _, err := TwitchGoalRuleFrom("follow", map[string]any{"actions": map[string]any{
		"failure": map[string]any{"type": "message", "text": "x"},
	}}, nil, now); err != nil {
		t.Fatalf("twitch rules use fixed mode (failure allowed): %v", err)
	}
}
