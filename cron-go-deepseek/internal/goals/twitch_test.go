package goals

import (
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var twitchTestNow = time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC).UnixMilli()

func twitchISO(offsetMs int64) string {
	return time.UnixMilli(twitchTestNow + offsetMs).UTC().Format("2006-01-02T15:04:05.000Z")
}

func twitchRaw(current any, extra map[string]any) map[string]any {
	raw := map[string]any{
		"id":                  "g1",
		"broadcaster_user_id": "1",
		"type":                "follow",
		"description":         "Road to 500",
		"current_amount":      current,
		"target_amount":       float64(500),
		"started_at":          twitchISO(-3_600_000),
	}
	for key, value := range extra {
		raw[key] = value
	}
	return raw
}

func twitchEvent(t *testing.T, kind string, current any, extra map[string]any) TwitchGoalObservation {
	t.Helper()
	observation, err := ParseTwitchGoalEvent("channel.goal."+kind, twitchRaw(current, extra))
	if err != nil {
		t.Fatalf("ParseTwitchGoalEvent(%s) error: %v", kind, err)
	}
	return observation
}

func twitchApply(t *testing.T, state *StoredTwitchGoals, kind string, current any, at int64, receipt string, extra map[string]any) *StoredTwitchGoals {
	t.Helper()
	return ReduceTwitchGoalEvent(state, twitchEvent(t, kind, current, extra), twitchISO(at), receipt, twitchTestNow+at)
}

func ptrString(value string) *string { return &value }

func TestParseTwitchGoalEventAndHelix(t *testing.T) {
	parsed, err := ParseTwitchGoalEvent("channel.goal.progress", twitchRaw("420", nil))
	if err != nil || parsed.Current != 420 {
		t.Fatalf("quoted number current = %d err=%v", parsed.Current, err)
	}
	helix, err := ParseHelixGoal(twitchRaw(float64(1), map[string]any{"type": "follower", "created_at": twitchISO(0)}))
	if err != nil || helix.Type != "follow" {
		t.Fatalf("helix follower = %#v err=%v", helix, err)
	}
	ended, err := ParseTwitchGoalEvent("channel.goal.end", twitchRaw(float64(500), map[string]any{
		"is_achieved": true, "ended_at": twitchISO(5),
	}))
	if err != nil || ended.Kind != "end" || ended.Achieved == nil || !*ended.Achieved || ended.EndedAt == nil || *ended.EndedAt != twitchISO(5) {
		t.Fatalf("ended = %#v err=%v", ended, err)
	}
	longDescription, err := ParseTwitchGoalEvent("channel.goal.progress", twitchRaw(float64(1), map[string]any{
		"description": strings.Repeat("x", 80),
	}))
	if err != nil || len(longDescription.Description) != 40 {
		t.Fatalf("description len=%d err=%v", len(longDescription.Description), err)
	}
	// Native UTF-8 truncation keeps valid code points, including 4-byte emoji.
	multibyte := strings.Repeat("😀", 45)
	mbParsed, err := ParseTwitchGoalEvent("channel.goal.progress", twitchRaw(float64(1), map[string]any{"description": multibyte}))
	if err != nil || !utf8.ValidString(mbParsed.Description) || utf8.RuneCountInString(mbParsed.Description) != 40 || mbParsed.Description != strings.Repeat("😀", 40) {
		t.Fatalf("multibyte description = %q err=%v", mbParsed.Description, err)
	}
	badCases := []map[string]any{
		{"id": "a.b"},
		{"id": "$x"},
		{"type": "donation"},
		{"current_amount": float64(-1)},
		{"current_amount": 1.5},
		{"started_at": "yesterday"},
	}
	for _, bad := range badCases {
		if _, err := ParseTwitchGoalEvent("channel.goal.progress", twitchRaw(float64(1), bad)); err == nil {
			t.Fatalf("bad row %#v must fail", bad)
		}
	}
	if _, err := ParseTwitchGoalEvent("channel.hype_train.begin", twitchRaw(float64(1), nil)); err == nil {
		t.Fatal("invalid subscription type must fail")
	}
}

func TestReduceTwitchGoalEventCrossingAndOrdering(t *testing.T) {
	state := twitchApply(t, nil, "begin", float64(400), 0, "r1", nil)
	if state == nil {
		t.Fatal("begin state nil")
	}
	state = twitchApply(t, state, "progress", float64(499), 1000, "r2", nil)
	if state == nil || state.Goals[0].ReachedAt != nil {
		t.Fatalf("499 must not reach: %#v", state)
	}
	state = twitchApply(t, state, "progress", float64(500), 2000, "r3", nil)
	if state == nil || state.Goals[0].ReachedAt == nil || *state.Goals[0].ReachedAt != twitchISO(2000) || state.Goals[0].ReachedBy != "event" {
		t.Fatalf("500 crossing = %#v", state)
	}
	state = twitchApply(t, state, "progress", float64(480), 3000, "r4", nil)
	state = twitchApply(t, state, "progress", float64(510), 4000, "r5", nil)
	if state.Goals[0].ReachedAt == nil || *state.Goals[0].ReachedAt != twitchISO(2000) {
		t.Fatalf("reachedAt moved: %#v", state.Goals[0])
	}
	first := twitchApply(t, nil, "progress", float64(520), 0, "x1", nil)
	if first == nil || first.Goals[0].ReachedBy != "baseline" {
		t.Fatalf("first seen reached must be baseline: %#v", first)
	}
	// Duplicates and older events change nothing; end is final.
	dup := twitchApply(t, nil, "progress", float64(450), 2000, "r1", nil)
	if twitchApply(t, dup, "progress", float64(460), 3000, "r1", nil) != nil {
		t.Fatal("duplicate receipt must return nil")
	}
	if twitchApply(t, dup, "progress", float64(300), 1000, "r2", nil) != nil {
		t.Fatal("older event must return nil")
	}
	ended := twitchApply(t, dup, "end", float64(470), 3000, "r3", map[string]any{
		"is_achieved": false, "ended_at": twitchISO(3000),
	})
	if ended == nil || ended.Goals[0].Phase != TwitchGoalPhaseEnded || ended.Goals[0].Achieved == nil || *ended.Goals[0].Achieved || ended.Goals[0].Current != 470 {
		t.Fatalf("ended = %#v", ended)
	}
	if twitchApply(t, ended, "progress", float64(600), 4000, "r4", nil) != nil {
		t.Fatal("progress after end must return nil")
	}
	if twitchApply(t, ended, "begin", float64(0), 5000, "r5", nil) != nil {
		t.Fatal("begin after end must return nil")
	}

	ordered := twitchApply(t, nil, "progress", float64(420), 2000, "r1", nil)
	if older := twitchApply(t, ordered, "begin", float64(400), 1000, "r2", nil); older != nil {
		t.Fatalf("older begin = %#v", older)
	}
	achievedEnd := twitchApply(t, ordered, "end", float64(480), 3000, "r3", map[string]any{
		"is_achieved": true, "ended_at": twitchISO(3000),
	})
	if achievedEnd == nil || achievedEnd.Goals[0].ReachedAt == nil || *achievedEnd.Goals[0].ReachedAt != twitchISO(3000) ||
		achievedEnd.Goals[0].ReachedBy != "event" || achievedEnd.Goals[0].Achieved == nil || !*achievedEnd.Goals[0].Achieved {
		t.Fatalf("achieved end = %#v", achievedEnd)
	}
}

func TestReduceTwitchGoalsHelix(t *testing.T) {
	row := func(current any, id string) TwitchGoalObservation {
		observation, err := ParseHelixGoal(twitchRaw(current, map[string]any{"id": id, "created_at": twitchISO(-3_600_000)}))
		if err != nil {
			t.Fatal(err)
		}
		return observation
	}
	state := ReduceTwitchGoalsHelix(nil, []TwitchGoalObservation{row(float64(510), "g1")}, twitchISO(0), twitchTestNow)
	if state.Goals[0].ReachedBy != "baseline" || state.Access != "ok" {
		t.Fatalf("first seen reached = %#v", state)
	}
	state = ReduceTwitchGoalsHelix(nil, []TwitchGoalObservation{row(float64(450), "g1")}, twitchISO(0), twitchTestNow)
	state = ReduceTwitchGoalsHelix(state, []TwitchGoalObservation{row(float64(505), "g1")}, twitchISO(60_000), twitchTestNow+60_000)
	if state.Goals[0].ReachedAt != nil || state.Goals[0].AboveSeenAt == nil || *state.Goals[0].AboveSeenAt != twitchISO(60_000) {
		t.Fatalf("helix above = %#v", state.Goals[0])
	}
	delayed := twitchApply(t, state, "progress", float64(500), 50_000, "late", nil)
	if delayed == nil || delayed.Goals[0].ReachedBy != "event" {
		t.Fatalf("delayed crossing = %#v", delayed)
	}
	muchLater := twitchApply(t, state, "progress", float64(530), 60_000+11*60_000, "later", nil)
	if muchLater == nil || muchLater.Goals[0].ReachedBy != "baseline" {
		t.Fatalf("late crossing must be baseline: %#v", muchLater)
	}
	fresh := twitchApply(t, nil, "progress", float64(470), 100_000, "e1", nil)
	fresh = ReduceTwitchGoalsHelix(fresh, []TwitchGoalObservation{row(float64(460), "g1")}, twitchISO(110_000), twitchTestNow+110_000)
	if fresh.Goals[0].Current != 470 {
		t.Fatalf("helix grace overwrote current = %d", fresh.Goals[0].Current)
	}
	gone := ReduceTwitchGoalsHelix(fresh, []TwitchGoalObservation{}, twitchISO(300_000), twitchTestNow+300_000)
	if gone.Goals[0].Phase != TwitchGoalPhaseMissing || len(VisibleTwitchGoals(gone, twitchTestNow+300_000)) != 0 {
		t.Fatalf("missing = %#v", gone)
	}
	active := ReduceTwitchGoalsHelix(gone, []TwitchGoalObservation{row(float64(475), "g1")}, twitchISO(400_000), twitchTestNow+400_000)
	if active.Goals[0].Phase != TwitchGoalPhaseActive {
		t.Fatalf("revived phase = %q", active.Goals[0].Phase)
	}
	oldEvent := twitchApply(t, gone, "progress", float64(480), 200_000, "old", nil)
	if oldEvent == nil || oldEvent.Goals[0].Phase != TwitchGoalPhaseMissing {
		t.Fatalf("old event must not revive missing: %#v", oldEvent)
	}
	newEvent := twitchApply(t, gone, "progress", float64(480), 350_000, "new", nil)
	if newEvent == nil || newEvent.Goals[0].Phase != TwitchGoalPhaseActive {
		t.Fatalf("new event must revive missing: %#v", newEvent)
	}
	endedGone := twitchApply(t, gone, "end", float64(480), 360_000, "end", map[string]any{
		"is_achieved": false, "ended_at": twitchISO(360_000),
	})
	if endedGone == nil || endedGone.Goals[0].Phase != TwitchGoalPhaseEnded {
		t.Fatalf("ended gone = %#v", endedGone)
	}
	staleList := ReduceTwitchGoalsHelix(endedGone, []TwitchGoalObservation{row(float64(480), "g1")}, twitchISO(370_000), twitchTestNow+370_000)
	if staleList.Goals[0].Phase != TwitchGoalPhaseEnded {
		t.Fatalf("stale Helix must not revive ended: %#v", staleList.Goals[0])
	}
	brandNew := twitchApply(t, nil, "begin", float64(0), 1000, "b", map[string]any{"started_at": twitchISO(500)})
	afterNew := ReduceTwitchGoalsHelix(brandNew, []TwitchGoalObservation{}, twitchISO(2000), twitchTestNow+2000)
	if afterNew.Goals[0].Phase != TwitchGoalPhaseActive {
		t.Fatalf("new goal marked missing too early: %#v", afterNew.Goals[0])
	}
}

func TestTwitchGoalPermissionViewsWidgetsAndStreamElements(t *testing.T) {
	state := twitchApply(t, nil, "progress", float64(420), 0, "r1", nil)
	denied := TwitchGoalsPermission(state, twitchISO(10))
	if denied.Access != "permission" || len(denied.Goals) != 1 {
		t.Fatalf("permission state = %#v", denied)
	}
	for _, typ := range TwitchGoalTypesFor(GoalPlanFree) {
		if typ == "new_bit" {
			t.Fatal("free plan must not offer new_bit actions")
		}
	}
	foundCheerer := false
	for _, typ := range TwitchGoalTypesFor(GoalPlanPremium) {
		if typ == "new_cheerer" {
			foundCheerer = true
		}
	}
	if !foundCheerer {
		t.Fatal("premium plan must offer new_cheerer")
	}
	views := TwitchGoalViews(state, twitchTestNow)
	if len(views) != 1 || views[0].Percent != 84 {
		t.Fatalf("views = %#v", views)
	}
	widget := PublicTwitchGoals(views)[0]
	if widget.Source != "twitch" || widget.Metric != "follows" || widget.Mode != "twitch" || widget.Name != "Road to 500" || widget.Status != TwitchGoalStatusActive {
		t.Fatalf("widget = %#v", widget)
	}
	if strings.Contains(jsStringify(widget), "reachedBy") {
		t.Fatal("internal fields must stay out of widgets")
	}
	ended := twitchApply(t, state, "end", float64(500), 1000, "r2", map[string]any{
		"is_achieved": true, "ended_at": twitchISO(1000),
	})
	if status := VisibleTwitchGoals(ended, twitchTestNow+3_600_000)[0].Status; status != TwitchGoalStatusEnded {
		t.Fatalf("ended status = %q", status)
	}
	if len(VisibleTwitchGoals(ended, twitchTestNow+2*3_600_000+1000)) != 0 {
		t.Fatal("ended goals show for two hours")
	}

	var combined *StoredTwitchGoals
	rows := []struct {
		id      string
		typ     string
		current float64
	}{
		{"f", "follow", 420},
		{"p", "subscription", 30},
		{"c", "new_subscription_count", 7},
		{"b", "new_bit", 900},
	}
	for i, row := range rows {
		observation, err := ParseTwitchGoalEvent("channel.goal.progress", twitchRaw(row.current, map[string]any{
			"id": row.id, "type": row.typ, "target_amount": float64(1000),
		}))
		if err != nil {
			t.Fatal(err)
		}
		combined = ReduceTwitchGoalEvent(combined, observation, twitchISO(int64(i)), "r"+strconv.Itoa(i), twitchTestNow)
	}
	se := SeTwitchGoals(TwitchGoalViews(combined, twitchTestNow))
	if se.Data["follower-goal"].Amount != 420 || se.Data["subscriber-goal"].Amount != 7 || se.Data["cheer-goal"].Amount != 900 || se.Data["tip-goal"].Amount != 0 {
		t.Fatalf("se data = %#v", se.Data)
	}
	if se.Sources["subscriber-goal"].ID != "c" {
		t.Fatalf("subscriber source = %#v", se.Sources)
	}
	if _, ok := se.Sources["tip-goal"]; ok {
		t.Fatal("tip-goal source must be absent")
	}
	if empty := SeTwitchGoals(nil); empty.Data["follower-goal"].Amount != 0 {
		t.Fatalf("empty se data = %#v", empty.Data)
	}
}

func TestTwitchGoalVisibilityDeadlineComparison(t *testing.T) {
	// Baseline visibleTwitchGoals: now - Date.parse(endedAt) < ENDED_VISIBLE_MS.
	// Missing or unparseable endedAt yields NaN, so the ended goal is hidden.
	endedAt := twitchISO(1000)
	endedMs := twitchTestNow + 1000
	const visibleMs = int64(2 * 3_600_000)

	goal := func(ended *string) TwitchGoal {
		return TwitchGoal{
			ID:        "g1",
			Type:      "follow",
			StartedAt: twitchISO(-3_600_000),
			Phase:     TwitchGoalPhaseEnded,
			EndedAt:   ended,
		}
	}
	state := func(ended *string) *StoredTwitchGoals {
		return &StoredTwitchGoals{Goals: []TwitchGoal{goal(ended)}}
	}

	valid := state(ptrString(endedAt))
	if got := len(VisibleTwitchGoals(valid, endedMs)); got != 1 {
		t.Fatalf("visible at endedAt = %d, want 1", got)
	}
	if got := len(VisibleTwitchGoals(valid, endedMs+visibleMs-1)); got != 1 {
		t.Fatalf("visible 1ms before deadline = %d, want 1", got)
	}
	if got := len(VisibleTwitchGoals(valid, endedMs+visibleMs)); got != 0 {
		t.Fatalf("visible at exact deadline = %d, want 0", got)
	}
	if got := len(VisibleTwitchGoals(valid, endedMs+visibleMs+1)); got != 0 {
		t.Fatalf("visible after deadline = %d, want 0", got)
	}

	// Missing, empty and unparseable endedAt values (including invalid UTF-8).
	for name, endedAtValue := range map[string]*string{
		"nil":     nil,
		"empty":   ptrString(""),
		"invalid": ptrString("not-a-timestamp"),
		"badUTF8": ptrString("2026-11-07T12:00:00.000Z\xff"),
	} {
		if got := len(VisibleTwitchGoals(state(endedAtValue), endedMs)); got != 0 {
			t.Fatalf("%s endedAt must hide goal: %d visible", name, got)
		}
	}

	// Active goals are always visible regardless of deadline.
	active := &StoredTwitchGoals{Goals: []TwitchGoal{{
		ID:        "g2",
		Type:      "follow",
		StartedAt: twitchISO(-3_600_000),
		Phase:     TwitchGoalPhaseActive,
	}}}
	if got := len(VisibleTwitchGoals(active, endedMs+visibleMs+1)); got != 1 {
		t.Fatalf("active visible = %d, want 1", got)
	}
}

func TestTwitchReviewCasesAndStale(t *testing.T) {
	row := func(current float64) TwitchGoalObservation {
		observation, err := ParseHelixGoal(twitchRaw(current, map[string]any{"created_at": twitchISO(-3_600_000)}))
		if err != nil {
			t.Fatal(err)
		}
		return observation
	}
	state := ReduceTwitchGoalsHelix(nil, []TwitchGoalObservation{row(499)}, twitchISO(0), twitchTestNow)
	state = ReduceTwitchGoalsHelix(state, []TwitchGoalObservation{row(500)}, twitchISO(60_000), twitchTestNow+60_000)
	state = twitchApply(t, state, "progress", float64(501), 180_000, "later", nil)
	if state.Goals[0].ReachedAt == nil || *state.Goals[0].ReachedAt != twitchISO(60_000) || state.Goals[0].ReachedBy != "event" {
		t.Fatalf("helix dated crossing = %#v", state.Goals[0])
	}
	dipped := ReduceTwitchGoalsHelix(nil, []TwitchGoalObservation{row(499)}, twitchISO(0), twitchTestNow)
	dipped = ReduceTwitchGoalsHelix(dipped, []TwitchGoalObservation{row(500)}, twitchISO(60_000), twitchTestNow+60_000)
	dipped = ReduceTwitchGoalsHelix(dipped, []TwitchGoalObservation{row(499)}, twitchISO(120_000), twitchTestNow+120_000)
	dipped = twitchApply(t, dipped, "end", float64(499), 180_000, "end", map[string]any{
		"is_achieved": false, "ended_at": twitchISO(180_000),
	})
	goal := dipped.Goals[0]
	if goal.Phase != TwitchGoalPhaseEnded || goal.Achieved == nil || *goal.Achieved || goal.ReachedAt == nil || *goal.ReachedAt != twitchISO(60_000) || goal.ReachedBy != "baseline" {
		t.Fatalf("dipped reached = %#v", goal)
	}
	if ptrString("x") == nil {
		t.Fatal("unreachable")
	}
}
