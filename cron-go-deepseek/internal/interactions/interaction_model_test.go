package interactions

import (
	"encoding/json"
	"strings"
	"testing"
)

func pollRaw(votesA, votesB int64) map[string]any {
	return map[string]any{
		"id":         "poll-ñ😀",
		"title":      "¿Elegir? 日本語",
		"started_at": "2026-10-08T10:00:00Z",
		"ends_at":    "2026-10-08T10:02:00Z",
		"choices": []any{
			map[string]any{"id": "a", "title": "Sí ñ😀", "votes": votesA, "channel_points_votes": int64(0)},
			map[string]any{"id": "b", "title": "No 日本", "votes": votesB},
		},
	}
}

func predictionRaw(usersA, pointsA int64) map[string]any {
	return map[string]any{
		"id":                 "prediction-ñ😀",
		"title":              "¿Ganará? 😀",
		"started_at":         "2026-10-08T10:00:00Z",
		"locks_at":           "2026-10-08T10:02:00Z",
		"winning_outcome_id": "a",
		"outcomes": []any{
			map[string]any{
				"id": "a", "title": "Sí", "users": usersA, "channel_points": pointsA, "color": "pink",
				"top_predictors": []any{map[string]any{"user_id": "private-user", "user_login": "private"}},
			},
			map[string]any{
				"id": "b", "title": "No", "users": int64(2), "channel_points": int64(5), "color": "green",
				"top_predictors": []any{map[string]any{"user_id": "private-user-2"}},
			},
		},
	}
}

func TestParseInteractionPollBeginProgressAndPrivacy(t *testing.T) {
	beginRaw := pollRaw(0, 0)
	beginChoices := beginRaw["choices"].([]any)
	delete(beginChoices[0].(map[string]any), "votes")
	beginChoices[0].(map[string]any)["channel_points_votes"] = int64(0)
	state, err := ParseInteraction("channel.poll.begin", beginRaw, "2026-10-08T10:00:01Z", "receipt-ñ😀")
	if err != nil {
		t.Fatalf("begin error: %v", err)
	}
	if state.Kind != InteractionKindPoll || state.Phase != InteractionPhaseActive || state.Revision != 0 {
		t.Fatalf("state = %#v", state)
	}
	if state.Choices[0].Votes != 0 || state.Choices[0].ChannelPointsVotes == nil || *state.Choices[0].ChannelPointsVotes != 0 {
		t.Fatalf("begin choices = %#v", state.Choices)
	}
	if state.Deadline == nil || *state.Deadline != "2026-10-08T10:02:00Z" {
		t.Fatalf("deadline = %#v", state.Deadline)
	}
	if state.Title != "¿Elegir? 日本語" || state.ID != "poll-ñ😀" {
		t.Fatalf("utf8 text = %#v", state)
	}

	progressRaw := pollRaw(20, 10)
	progressRaw["choices"].([]any)[0].(map[string]any)["channel_points_votes"] = int64(12)
	progress, err := ParseInteraction("channel.poll.progress", progressRaw, "2026-10-08T10:00:30Z", "receipt-progress")
	if err != nil {
		t.Fatalf("progress error: %v", err)
	}
	reduced := ReduceInteraction(state, *progress)
	if reduced == nil || reduced.Revision != 1 || reduced.Choices[0].Votes != 20 || *reduced.Choices[0].ChannelPointsVotes != 12 {
		t.Fatalf("reduced = %#v", reduced)
	}
	encoded := encodeInteractionState(reduced)
	encodedText := encodedJSON(encoded)
	if !strings.Contains(encodedText, `"channelPointsVotes":12`) || !strings.Contains(encodedText, `"votes":20`) {
		t.Fatalf("encoded progress = %s", encodedText)
	}
}

func TestParseInteractionPredictionAndPrivacy(t *testing.T) {
	raw := predictionRaw(3, 400)
	state, err := ParseInteraction("channel.prediction.progress", raw, "2026-10-08T10:00:10Z", "receipt-pred")
	if err != nil {
		t.Fatalf("prediction error: %v", err)
	}
	if state.Kind != InteractionKindPrediction || state.Phase != InteractionPhaseActive || len(state.Choices) != 2 {
		t.Fatalf("state = %#v", state)
	}
	if state.Choices[0].Votes != 0 || state.Choices[0].ChannelPointsVotes != nil || state.Choices[0].Users != 3 || state.Choices[0].Points != 400 {
		t.Fatalf("choice 0 = %#v", state.Choices[0])
	}
	if state.Choices[0].Color == nil || *state.Choices[0].Color != "pink" {
		t.Fatalf("pink color = %#v", state.Choices[0].Color)
	}
	if state.Choices[1].Color == nil || *state.Choices[1].Color != "blue" {
		t.Fatalf("non-pink color should normalize to blue: %#v", state.Choices[1].Color)
	}
	encoded := encodeInteractionState(state)
	if strings.Contains(encodedJSON(encoded), "private") || strings.Contains(encodedJSON(encoded), "top_predictors") {
		t.Fatalf("private predictor identity leaked: %#v", encoded)
	}

	lockedRaw := predictionRaw(3, 400)
	lockedRaw["locked_at"] = "2026-10-08T10:02:00Z"
	locked, err := ParseInteraction("channel.prediction.lock", lockedRaw, "2026-10-08T10:02:00Z", "receipt-lock")
	if err != nil {
		t.Fatalf("lock error: %v", err)
	}
	if locked.Phase != InteractionPhaseLocked || locked.Deadline != nil || locked.EndedAt != nil || locked.WinnerID != nil {
		t.Fatalf("locked state = %#v", locked)
	}

	resolvedRaw := predictionRaw(4, 500)
	resolvedRaw["status"] = "resolved"
	resolvedRaw["ended_at"] = "2026-10-08T10:04:00Z"
	resolved, err := ParseInteraction("channel.prediction.end", resolvedRaw, "2026-10-08T10:04:00Z", "receipt-end")
	if err != nil {
		t.Fatalf("resolved error: %v", err)
	}
	if resolved.Phase != InteractionPhaseResolved || resolved.Deadline != nil || resolved.WinnerID == nil || *resolved.WinnerID != "a" {
		t.Fatalf("resolved state = %#v", resolved)
	}
	if resolved.EndedAt == nil || *resolved.EndedAt != "2026-10-08T10:04:00Z" {
		t.Fatalf("endedAt = %#v", resolved.EndedAt)
	}
}

func encodedJSON(value any) string {
	bytes, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(bytes)
}

func TestParseInteractionValidationAndMultibyteLimits(t *testing.T) {
	start := "2026-10-08T10:00:00Z"
	base := pollRaw(1, 2)
	title200 := strings.Repeat("😀", 200)
	okRaw := pollRaw(1, 2)
	okRaw["title"] = title200
	if _, err := ParseInteraction("channel.poll.progress", okRaw, start, "r"); err != nil {
		t.Fatalf("200 emoji title should be accepted by rune limit: %v", err)
	}
	tooLong := pollRaw(1, 2)
	tooLong["title"] = strings.Repeat("😀", 201)
	if _, err := ParseInteraction("channel.poll.progress", tooLong, start, "r"); err == nil || err.Error() != "Invalid interaction text" {
		t.Fatalf("201 emoji title err = %v", err)
	}
	invalidUTF8 := pollRaw(1, 2)
	invalidUTF8["title"] = string([]byte{0xff, 0xfe})
	if _, err := ParseInteraction("channel.poll.progress", invalidUTF8, start, "r"); err == nil {
		t.Fatalf("invalid UTF-8 title must fail")
	}

	cases := []struct {
		name      string
		eventType string
		raw       map[string]any
		want      string
	}{
		{"unknown type", "channel.poll.other", base, "Invalid interaction event"},
		{"too few choices", "channel.poll.progress", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": start, "choices": []any{map[string]any{"id": "a", "title": "A", "votes": 1}}}, "Invalid interaction choices"},
		{"too many choices", "channel.poll.progress", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": start, "choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": 1},
			map[string]any{"id": "b", "title": "B", "votes": 1},
			map[string]any{"id": "c", "title": "C", "votes": 1},
			map[string]any{"id": "d", "title": "D", "votes": 1},
			map[string]any{"id": "e", "title": "E", "votes": 1},
			map[string]any{"id": "f", "title": "F", "votes": 1},
		}}, "Invalid interaction choices"},
		{"duplicate ids", "channel.poll.progress", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": start, "choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": 1},
			map[string]any{"id": "a", "title": "B", "votes": 1},
		}}, "Duplicate interaction choices"},
		{"quoted count rejected", "channel.poll.progress", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": start, "choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": "3"},
			map[string]any{"id": "b", "title": "B", "votes": 1},
		}}, "Invalid interaction count"},
		{"negative count", "channel.poll.progress", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": start, "choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": -1},
			map[string]any{"id": "b", "title": "B", "votes": 1},
		}}, "Invalid interaction count"},
		{"cp exceeds votes", "channel.poll.progress", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": start, "choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": 4, "channel_points_votes": 5},
			map[string]any{"id": "b", "title": "B", "votes": 1},
		}}, "Channel Points votes exceed total votes"},
		{"invalid status", "channel.poll.end", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": start, "status": "active", "ended_at": start, "choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": 1},
			map[string]any{"id": "b", "title": "B", "votes": 1},
		}}, "Invalid interaction status"},
		{"invalid deadline", "channel.poll.progress", map[string]any{"id": "p", "title": "t", "started_at": start, "ends_at": "invalid", "choices": []any{
			map[string]any{"id": "a", "title": "A", "votes": 1},
			map[string]any{"id": "b", "title": "B", "votes": 1},
		}}, "Invalid interaction timestamp"},
	}
	for _, tc := range cases {
		_, err := ParseInteraction(tc.eventType, tc.raw, start, "r")
		if err == nil || err.Error() != tc.want {
			t.Fatalf("%s err = %v, want %q", tc.name, err, tc.want)
		}
	}

	invalidWinner := predictionRaw(1, 1)
	invalidWinner["status"] = "resolved"
	invalidWinner["ended_at"] = start
	invalidWinner["winning_outcome_id"] = "missing"
	if _, err := ParseInteraction("channel.prediction.end", invalidWinner, start, "r"); err == nil || err.Error() != "Invalid winning outcome" {
		t.Fatalf("invalid winner err = %v", err)
	}
}

func TestReduceInteractionOrderingIdempotencyAndTerminalPin(t *testing.T) {
	poll := pollRaw(3, 2)
	first, err := ParseInteraction("channel.poll.progress", poll, "2026-10-08T10:01:00Z", "r1")
	if err != nil {
		t.Fatalf("first error: %v", err)
	}
	first.Revision = 4
	if ReduceInteraction(first, *first) != nil {
		t.Fatalf("same receipt must be ignored")
	}

	newerRaw := pollRaw(4, 2)
	newerRaw["id"] = "poll-2"
	newerRaw["started_at"] = "2026-10-08T10:05:00Z"
	newer, err := ParseInteraction("channel.poll.begin", newerRaw, "2026-10-08T10:05:01Z", "r2")
	if err != nil {
		t.Fatalf("newer error: %v", err)
	}
	reduced := ReduceInteraction(first, *newer)
	if reduced == nil || reduced.ID != "poll-2" || reduced.Revision != 5 {
		t.Fatalf("newer reduced = %#v", reduced)
	}
	olderRaw := pollRaw(5, 2)
	olderRaw["id"] = "poll-old"
	olderRaw["started_at"] = "2026-10-08T10:04:00Z"
	older, err := ParseInteraction("channel.poll.begin", olderRaw, "2026-10-08T10:04:01Z", "r3")
	if err != nil {
		t.Fatalf("older error: %v", err)
	}
	if ReduceInteraction(reduced, *older) != nil {
		t.Fatalf("older resource must not replace newer")
	}

	olderSame := *first
	olderSame.Receipt = "r-old"
	olderSame.OccurredAt = "2026-10-08T10:00:59Z"
	if ReduceInteraction(first, olderSame) != nil {
		t.Fatalf("older same-phase snapshot must be ignored")
	}
	endedRaw := pollRaw(5, 2)
	endedRaw["status"] = "completed"
	endedRaw["ended_at"] = "2026-10-08T10:03:00Z"
	ended, err := ParseInteraction("channel.poll.end", endedRaw, "2026-10-08T10:03:00Z", "r-end")
	if err != nil {
		t.Fatalf("ended error: %v", err)
	}
	lockedPoll := *first
	lockedPoll.Receipt = "r-late"
	lockedPoll.Phase = InteractionPhaseLocked
	if ReduceInteraction(ended, lockedPoll) != nil {
		t.Fatalf("locked phase cannot replace terminal")
	}
	archivedRaw := pollRaw(5, 2)
	archivedRaw["status"] = "archived"
	archivedRaw["ended_at"] = "2026-10-08T10:04:00Z"
	archived, err := ParseInteraction("channel.poll.end", archivedRaw, "2026-10-08T10:04:00Z", "r-archived")
	if err != nil {
		t.Fatalf("archived error: %v", err)
	}
	pinned := ReduceInteraction(ended, *archived)
	if pinned == nil || pinned.Phase != InteractionPhaseArchived || pinned.EndedAt == nil || *pinned.EndedAt != "2026-10-08T10:03:00Z" {
		t.Fatalf("terminal endedAt pin = %#v", pinned)
	}
}

func TestReduceInteractionLockThenEnd(t *testing.T) {
	pred := predictionRaw(3, 400)
	active, err := ParseInteraction("channel.prediction.progress", pred, "2026-10-08T10:00:10Z", "p1")
	if err != nil {
		t.Fatalf("active error: %v", err)
	}
	lockedRaw := predictionRaw(3, 400)
	lockedRaw["locked_at"] = "2026-10-08T10:02:00Z"
	locked, err := ParseInteraction("channel.prediction.lock", lockedRaw, "2026-10-08T10:02:00Z", "p2")
	if err != nil {
		t.Fatalf("lock error: %v", err)
	}
	lockedState := ReduceInteraction(active, *locked)
	if lockedState == nil || lockedState.Phase != InteractionPhaseLocked || lockedState.Revision != 1 {
		t.Fatalf("locked reduced = %#v", lockedState)
	}
	lateProgress := *active
	lateProgress.Receipt = "p-late"
	lateProgress.OccurredAt = "2026-10-08T10:03:00Z"
	if ReduceInteraction(lockedState, lateProgress) != nil {
		t.Fatalf("progress must not replace locked")
	}
}
