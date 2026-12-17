package interactions

import (
	"errors"
	"strings"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// InteractionEventTypes maps original EventSub interaction notification types
// to the canonical journaled types. The values match
// dimabot/src/overlays/interaction-model.ts INTERACTION_EVENT_TYPES.
var InteractionEventTypes = map[string]string{
	"channel.poll.begin":          "channel.poll.began",
	"channel.poll.progress":       "channel.poll.updated",
	"channel.poll.end":            "channel.poll.ended",
	"channel.prediction.begin":    "channel.prediction.began",
	"channel.prediction.progress": "channel.prediction.updated",
	"channel.prediction.lock":     "channel.prediction.locked",
	"channel.prediction.end":      "channel.prediction.ended",
}

type InteractionKind string

const (
	InteractionKindPoll       InteractionKind = "poll"
	InteractionKindPrediction InteractionKind = "prediction"
)

type InteractionPhase string

const (
	InteractionPhaseActive     InteractionPhase = "active"
	InteractionPhaseLocked     InteractionPhase = "locked"
	InteractionPhaseCompleted  InteractionPhase = "completed"
	InteractionPhaseTerminated InteractionPhase = "terminated"
	InteractionPhaseArchived   InteractionPhase = "archived"
	InteractionPhaseResolved   InteractionPhase = "resolved"
	InteractionPhaseCanceled   InteractionPhase = "canceled"
)

// InteractionChoice is the public aggregate choice data (never predictor
// identities). ChannelPointsVotes is present only for polls; Color only for
// predictions whose provider payload supplied a string color.
type InteractionChoice struct {
	ID                 string  `json:"id"`
	Title              string  `json:"title"`
	Votes              int64   `json:"votes"`
	ChannelPointsVotes *int64  `json:"channelPointsVotes,omitempty"`
	Users              int64   `json:"users"`
	Points             int64   `json:"points"`
	Color              *string `json:"color,omitempty"`
}

// InteractionState is the stored poll/prediction snapshot in
// overlay_interactions state.
type InteractionState struct {
	Kind       InteractionKind     `json:"kind"`
	ID         string              `json:"id"`
	Title      string              `json:"title"`
	Phase      InteractionPhase    `json:"phase"`
	Choices    []InteractionChoice `json:"choices"`
	StartedAt  string              `json:"startedAt"`
	Deadline   *string             `json:"deadline"`
	EndedAt    *string             `json:"endedAt"`
	WinnerID   *string             `json:"winnerId"`
	OccurredAt string              `json:"occurredAt"`
	Receipt    string              `json:"receipt"`
	Revision   int                 `json:"revision"`
}

// InteractionSnapshot is the public poll/prediction view returned by
// interactionSnapshot.
type InteractionSnapshot struct {
	Poll       *InteractionState `json:"poll"`
	Prediction *InteractionState `json:"prediction"`
	ServerTime int64             `json:"serverTime"`
}

func interactionTerminal(phase InteractionPhase) bool {
	return phase != InteractionPhaseActive && phase != InteractionPhaseLocked
}

// ParseInteraction ports parseInteraction from interaction-model.ts.
// Provider totals replace earlier snapshots; terminal/locked phases are
// enforced by ReduceInteraction.
func ParseInteraction(eventType string, raw map[string]any, occurredAt, receipt string) (*InteractionState, error) {
	if _, ok := InteractionEventTypes[eventType]; !ok {
		return nil, errors.New("Invalid interaction event")
	}
	kind := InteractionKindPrediction
	if strings.HasPrefix(eventType, "channel.poll.") {
		kind = InteractionKindPoll
	}
	ending := strings.HasSuffix(eventType, ".end")
	beginning := strings.HasSuffix(eventType, ".begin")
	if ending {
		status, _ := raw["status"].(string)
		if kind == InteractionKindPoll {
			if status != string(InteractionPhaseCompleted) && status != string(InteractionPhaseTerminated) &&
				status != string(InteractionPhaseArchived) {
				return nil, errors.New("Invalid interaction status")
			}
		} else if status != string(InteractionPhaseResolved) && status != string(InteractionPhaseCanceled) {
			return nil, errors.New("Invalid interaction status")
		}
	}
	phase := InteractionPhaseActive
	if ending {
		phase = InteractionPhase(raw["status"].(string))
	} else if strings.HasSuffix(eventType, ".lock") {
		phase = InteractionPhaseLocked
	}

	rawField := "outcomes"
	maxChoices := 10
	if kind == InteractionKindPoll {
		rawField = "choices"
		maxChoices = 5
	}
	rawChoices, ok := arrayValue(raw[rawField])
	if !ok || len(rawChoices) < 2 || len(rawChoices) > maxChoices {
		return nil, errors.New("Invalid interaction choices")
	}
	choices := make([]InteractionChoice, 0, len(rawChoices))
	choiceIDs := make([]string, 0, len(rawChoices))
	for _, rawChoice := range rawChoices {
		choice, ok := recordValue(rawChoice)
		if !ok {
			return nil, errors.New("Invalid interaction choice")
		}
		if kind == InteractionKindPoll {
			votes, err := interactionRequiredVotes(choice["votes"], beginning)
			if err != nil {
				return nil, err
			}
			channelPoints, err := interactionOptionalCount(choice["channel_points_votes"])
			if err != nil {
				return nil, err
			}
			if channelPoints > votes {
				return nil, errors.New("Channel Points votes exceed total votes")
			}
			id, err := validateText(choice["id"], 100, "Invalid interaction text")
			if err != nil {
				return nil, err
			}
			title, err := validateText(choice["title"], 200, "Invalid interaction text")
			if err != nil {
				return nil, err
			}
			channelPointsCopy := channelPoints
			choices = append(choices, InteractionChoice{
				ID:                 id,
				Title:              title,
				Votes:              votes,
				ChannelPointsVotes: &channelPointsCopy,
			})
			choiceIDs = append(choiceIDs, id)
			continue
		}
		id, err := validateText(choice["id"], 100, "Invalid interaction text")
		if err != nil {
			return nil, err
		}
		title, err := validateText(choice["title"], 200, "Invalid interaction text")
		if err != nil {
			return nil, err
		}
		users, err := interactionRequiredVotes(choice["users"], beginning)
		if err != nil {
			return nil, err
		}
		points, err := interactionRequiredVotes(choice["channel_points"], beginning)
		if err != nil {
			return nil, err
		}
		var color *string
		if rawColor, ok := choice["color"].(string); ok {
			normalized := "blue"
			if rawColor == "pink" {
				normalized = "pink"
			}
			color = &normalized
		}
		choices = append(choices, InteractionChoice{
			ID:     id,
			Title:  title,
			Votes:  0,
			Users:  users,
			Points: points,
			Color:  color,
		})
		choiceIDs = append(choiceIDs, id)
	}
	seen := make(map[string]bool, len(choiceIDs))
	for _, id := range choiceIDs {
		if seen[id] {
			return nil, errors.New("Duplicate interaction choices")
		}
		seen[id] = true
	}

	var winnerID *string
	if kind == InteractionKindPrediction && phase == InteractionPhaseResolved {
		winner, err := validateText(raw["winning_outcome_id"], 100, "Invalid interaction text")
		if err != nil {
			return nil, err
		}
		if !seen[winner] {
			return nil, errors.New("Invalid winning outcome")
		}
		winnerID = &winner
	}
	if phase == InteractionPhaseLocked {
		if _, err := validateTimestamp(raw["locked_at"], 40, "Invalid interaction text", "Invalid interaction timestamp"); err != nil {
			return nil, err
		}
	}
	id, err := validateText(raw["id"], 100, "Invalid interaction text")
	if err != nil {
		return nil, err
	}
	title, err := validateText(raw["title"], 200, "Invalid interaction text")
	if err != nil {
		return nil, err
	}
	startedAt, err := validateTimestamp(raw["started_at"], 40, "Invalid interaction text", "Invalid interaction timestamp")
	if err != nil {
		return nil, err
	}
	var deadline *string
	if !interactionTerminal(phase) && phase != InteractionPhaseLocked {
		deadlineField := "locks_at"
		if kind == InteractionKindPoll {
			deadlineField = "ends_at"
		}
		parsed, err := validateTimestamp(raw[deadlineField], 40, "Invalid interaction text", "Invalid interaction timestamp")
		if err != nil {
			return nil, err
		}
		deadline = &parsed
	}
	var endedAt *string
	if ending {
		parsed, err := validateTimestamp(raw["ended_at"], 40, "Invalid interaction text", "Invalid interaction timestamp")
		if err != nil {
			return nil, err
		}
		endedAt = &parsed
	}
	occurred, err := validateTimestamp(occurredAt, 40, "Invalid interaction text", "Invalid interaction timestamp")
	if err != nil {
		return nil, err
	}
	receiptText, err := validateText(receipt, 200, "Invalid interaction text")
	if err != nil {
		return nil, err
	}
	return &InteractionState{
		Kind:       kind,
		ID:         id,
		Title:      title,
		Phase:      phase,
		Choices:    choices,
		StartedAt:  startedAt,
		Deadline:   deadline,
		EndedAt:    endedAt,
		WinnerID:   winnerID,
		OccurredAt: occurred,
		Receipt:    receiptText,
		Revision:   0,
	}, nil
}

func interactionRequiredVotes(value any, beginning bool) (int64, error) {
	if value == nil {
		if beginning {
			return 0, nil
		}
		return 0, errors.New("Invalid interaction count")
	}
	return countValue(value)
}

func interactionOptionalCount(value any) (int64, error) {
	if value == nil {
		return 0, nil
	}
	return countValue(value)
}

func interactionPhaseRank(phase InteractionPhase) int {
	if interactionTerminal(phase) {
		return 2
	}
	if phase == InteractionPhaseLocked {
		return 1
	}
	return 0
}

func interactionTimeBefore(left, right string) bool {
	leftMs, leftOK := wire.ParseJSTimeMs(left)
	rightMs, rightOK := wire.ParseJSTimeMs(right)
	if !leftOK || !rightOK {
		return false
	}
	return leftMs < rightMs
}

func interactionTimeLE(left, right string) bool {
	leftMs, leftOK := wire.ParseJSTimeMs(left)
	rightMs, rightOK := wire.ParseJSTimeMs(right)
	if !leftOK || !rightOK {
		return false
	}
	return leftMs <= rightMs
}

// ReduceInteraction ports reduceInteraction: provider snapshots replace
// totals, a duplicate receipt is ignored, an older resource never replaces a
// newer one, terminal and locked phases never regress and terminal endedAt
// stays pinned.
func ReduceInteraction(current *InteractionState, next InteractionState) *InteractionState {
	if current != nil {
		if current.Receipt == next.Receipt {
			return nil
		}
		if current.ID != next.ID && interactionTimeLE(next.StartedAt, current.StartedAt) {
			return nil
		}
		if current.ID == next.ID {
			nextRank := interactionPhaseRank(next.Phase)
			currentRank := interactionPhaseRank(current.Phase)
			if nextRank < currentRank {
				return nil
			}
			if nextRank == currentRank && interactionTimeBefore(next.OccurredAt, current.OccurredAt) {
				return nil
			}
			if interactionTerminal(current.Phase) && interactionTerminal(next.Phase) {
				next.EndedAt = cloneStringPointer(current.EndedAt)
			}
		}
	}
	revision := 1
	if current != nil {
		revision = current.Revision + 1
	}
	next.Revision = revision
	if next.Choices == nil {
		next.Choices = []InteractionChoice{}
	}
	return &next
}

func cloneStringPointer(value *string) *string {
	return platform.CopyPointer(value)
}
