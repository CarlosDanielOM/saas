package widgets

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"

	"dimacron/internal/doc"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

// PollChoice is one Twitch native poll choice and its vote totals.
type PollChoice struct {
	ID                 string
	Title              string
	Votes              int
	ChannelPointsVotes int
}

// PollData is one native Twitch poll returned by getPoll.
type PollData struct {
	ID        string
	Title     string
	Choices   []PollChoice
	ChannelID string
	Channel   string
	Status    string
	StartedAt string
	Duration  float64
}

// PollResult mirrors GetPollResponse from functions/polls/get.poll.ts.
type PollResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Data    *PollData
}

type pollSource interface {
	GetPoll(ctx context.Context, channelID string, pollID *string) (PollResult, error)
}

type twitchPollSource struct {
	env *platform.Env
}

func newTwitchPollSource(env *platform.Env) pollSource {
	return &twitchPollSource{env: env}
}

func (s *twitchPollSource) logFailure(ctx context.Context, channelID string, pollID *string, err error) {
	if s == nil || s.env == nil || s.env.Log == nil {
		return
	}
	fields := map[string]any{
		"channelID": channelID,
		"error":     err.Error(),
	}
	if pollID != nil {
		fields["pollID"] = *pollID
	}
	_ = s.env.Log.Log(ctx, platform.LogLevelError, "widgets", "Error in getPoll", fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

// GetPoll mirrors getPoll(channelID, pollID, cache) from
// functions/polls/get.poll.ts. It always reads Twitch using the streamer
// token. Authentication errors surface as permission_error/403; transport or
// malformed responses surface as the baseline Internal server error result.
func (s *twitchPollSource) GetPoll(ctx context.Context, channelID string, pollID *string) (PollResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return PollResult{}, err
	}
	if s == nil || s.env == nil || s.env.Twitch == nil {
		return PollResult{Error: true, Message: "Internal server error"}, nil
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	if pollID != nil && *pollID != "" {
		query.Set("id", *pollID)
	}
	response, err := s.env.Twitch.Helix(
		ctx,
		platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID},
		"GET",
		"polls",
		query,
		nil,
	)
	if err != nil {
		if ctx.Err() != nil {
			return PollResult{}, ctx.Err()
		}
		var authErr *twitch.AuthError
		if errors.As(err, &authErr) {
			return PollResult{
				Error:   true,
				Message: authErr.Message,
				Status:  403,
				Type:    "permission_error",
			}, nil
		}
		s.logFailure(ctx, channelID, pollID, err)
		return PollResult{Error: true, Message: "Internal server error"}, nil
	}
	var payload any
	if err := json.Unmarshal(response.Body, &payload); err != nil {
		if ctx.Err() != nil {
			return PollResult{}, ctx.Err()
		}
		s.logFailure(ctx, channelID, pollID, err)
		return PollResult{Error: true, Message: "Internal server error"}, nil
	}
	dataMap := doc.Map(payload)
	if dataMap == nil {
		s.logFailure(ctx, channelID, pollID, errors.New("invalid Twitch poll response"))
		return PollResult{Error: true, Message: "Internal server error"}, nil
	}
	if errValue, hasError := dataMap["error"]; hasError && isTruthy(errValue) {
		message := doc.String(dataMap, "message")
		errorType := ""
		if errValue != nil {
			if text, ok := errValue.(string); ok {
				errorType = text
			} else {
				errorType = doc.String(dataMap, "error")
			}
		}
		return PollResult{
			Error:   true,
			Message: message,
			Status:  response.Status,
			Type:    errorType,
		}, nil
	}
	dataArray := doc.Array(dataMap, "data")
	if len(dataArray) == 0 || response.Status == 404 {
		errorType := "not_found"
		if errValue, hasError := dataMap["error"]; hasError && errValue != nil {
			if text, ok := errValue.(string); ok {
				errorType = text
			} else {
				errorType = "not_found"
			}
		}
		return PollResult{
			Error:   true,
			Message: "Poll not found",
			Status:  response.Status,
			Type:    errorType,
		}, nil
	}
	var selected map[string]any
	if pollID != nil && *pollID != "" {
		selected = doc.Map(dataArray[0])
	} else {
		for _, item := range dataArray {
			candidate := doc.Map(item)
			if candidate == nil {
				continue
			}
			if doc.String(candidate, "status") == "ACTIVE" {
				selected = candidate
				break
			}
		}
		if selected == nil {
			selected = doc.Map(dataArray[0])
		}
	}
	if selected == nil {
		return PollResult{Error: true, Message: "Internal server error"}, nil
	}
	choices := make([]PollChoice, 0)
	if rawChoices := doc.Array(selected, "choices"); rawChoices != nil {
		choices = make([]PollChoice, 0, len(rawChoices))
		for _, rawChoice := range rawChoices {
			choice := doc.Map(rawChoice)
			if choice == nil {
				continue
			}
			channelPointsVotes := 0
			if value, ok := choice["channel_points_votes"]; ok && value != nil {
				if n, ok := numericValueToInt64(value); ok {
					channelPointsVotes = int(n)
				}
			}
			votes := 0
			if n, ok := numericValueToInt64(choice["votes"]); ok {
				votes = int(n)
			}
			choices = append(choices, PollChoice{
				ID:                 doc.String(choice, "id"),
				Title:              doc.String(choice, "title"),
				Votes:              votes,
				ChannelPointsVotes: channelPointsVotes,
			})
		}
	}
	duration := doc.Float(selected, "duration")
	if duration != duration {
		duration = 0
	}
	startedAt := ""
	if rawStarted, ok := selected["started_at"]; ok {
		if text, ok := rawStarted.(string); ok {
			startedAt = text
		}
	}
	return PollResult{
		Data: &PollData{
			ID:        doc.String(selected, "id"),
			Title:     doc.String(selected, "title"),
			Choices:   choices,
			ChannelID: doc.String(selected, "broadcaster_id"),
			Channel:   doc.String(selected, "broadcaster_login"),
			Status:    doc.String(selected, "status"),
			StartedAt: startedAt,
			Duration:  duration,
		},
	}, nil
}
