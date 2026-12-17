package functions

import (
	"context"
	"net/http"
	"net/url"

	"dimacron/internal/platform"
)

func twitchMapsFromAny(values []any) ([]map[string]any, bool) {
	out := make([]map[string]any, 0, len(values))
	for _, value := range values {
		item, ok := value.(map[string]any)
		if !ok || item == nil {
			return nil, false
		}
		out = append(out, item)
	}
	return out, true
}

func twitchNullishString(source map[string]any, key, fallback string) string {
	if source == nil {
		return fallback
	}
	value, exists := source[key]
	if !exists || value == nil {
		return fallback
	}
	return ValueString(value)
}

func twitchSendChatMessage(ctx context.Context, env *platform.Env, channelID, message string) (bool, string) {
	body := map[string]any{
		"broadcaster_id":  channelID,
		"sender_id":       twitchBotAccountID,
		"message":         message,
		"for_source_only": true,
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthApp}, http.MethodPost, "chat/messages", nil, body)
	if err != nil {
		twitchLog(ctx, env, platform.LogLevelError, "sendTwitchChatMessage", "sendTwitchChatMessage failed", map[string]any{
			"channelID": channelID,
			"sender_id": twitchBotAccountID,
			"error":     err.Error(),
		})
		return false, "Error sending Twitch chat message"
	}
	if response.Status != 0 && (response.Status < 200 || response.Status > 299) {
		payload, _ := twitchDecodeJSONObject(response.Body)
		messageText := twitchMessageField(payload)
		if messageText == "" {
			messageText = "Error sending Twitch chat message"
		}
		twitchLog(ctx, env, platform.LogLevelError, "sendTwitchChatMessage", "sendTwitchChatMessage rejected", map[string]any{
			"channelID":  channelID,
			"sender_id":  twitchBotAccountID,
			"httpStatus": response.Status,
			"error":      messageText,
		})
		return false, messageText
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return true, ""
	}
	list := twitchArrayField(payload, "data")
	if len(list) > 0 {
		if item, ok := list[0].(map[string]any); ok {
			if sent, exists := item["is_sent"]; exists {
				if flag, isBool := sent.(bool); isBool && !flag {
					return false, "Message held for moderation review by Twitch"
				}
			}
		}
	}
	return true, ""
}

func twitchRaid(ctx context.Context, env *platform.Env, channelID, targetID string) twitchAPIResult {
	query := url.Values{}
	query.Set("from_broadcaster_id", channelID)
	query.Set("to_broadcaster_id", targetID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodPost, "raids", query, nil)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "raid", "raid failed", map[string]any{
			"channelID":  channelID,
			"streamerID": targetID,
			"error":      err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		twitchLog(ctx, env, platform.LogLevelError, "raid", "raid failed", map[string]any{
			"channelID":  channelID,
			"streamerID": targetID,
			"error":      decodeErr.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	return twitchAPIResult{Data: payload}
}

func twitchUnraid(ctx context.Context, env *platform.Env, channelID string) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodDelete, "raids", query, nil)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "unraid", "unraid failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if response.Status == http.StatusNoContent {
		return twitchAPIResult{Message: "Successfully unraided channel!"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	return twitchAPIResult{Err: true, Message: twitchMessageField(payload)}
}

func twitchSetChannelInformation(ctx context.Context, env *platform.Env, channelID string, information map[string]any) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodPatch, "channels", query, information)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "setChannelInformation", "setChannelInformation failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if response.Status != http.StatusNoContent {
		payload, decodeErr := twitchDecodeJSONObject(response.Body)
		if decodeErr != nil {
			twitchLog(ctx, env, platform.LogLevelError, "setChannelInformation", "setChannelInformation failed", map[string]any{
				"channelID": channelID,
				"error":     decodeErr.Error(),
			})
			return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
		}
		status, _ := twitchStatusField(payload)
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: status, Type: twitchStringField(payload, "error")}
	}
	return twitchAPIResult{Message: "Channel information modified", Status: 200}
}

func twitchCreatePoll(ctx context.Context, env *platform.Env, channelID, title string, choices []map[string]any, duration float64, channelPoints int64) twitchAPIResult {
	if channelPoints < 0 || channelPoints > 1000000 {
		return twitchAPIResult{Err: true, Message: "Channel Points per vote must be a whole number from 0 to 1000000", Status: 400, Type: "validation_error"}
	}
	body := map[string]any{
		"broadcaster_id": channelID,
		"title":          title,
		"choices":        choices,
		"duration":       duration,
	}
	if channelPoints > 0 {
		body["channel_points_voting_enabled"] = true
		body["channel_points_per_vote"] = channelPoints
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodPost, "polls", nil, body)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "createPoll", "createPoll failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		twitchLog(ctx, env, platform.LogLevelError, "createPoll", "createPoll failed", map[string]any{
			"channelID": channelID,
			"error":     decodeErr.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if Truthy(twitchErrorField(payload)) {
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: response.Status, Type: twitchStringField(payload, "error")}
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	poll, ok := list[0].(map[string]any)
	if !ok || poll == nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	choiceMaps, ok := twitchMapsFromAny(twitchArrayField(poll, "choices"))
	if !ok {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	choicesData := make([]any, 0, len(choiceMaps))
	for _, choice := range choiceMaps {
		choicesData = append(choicesData, map[string]any{
			"id":    choice["id"],
			"title": choice["title"],
			"votes": choice["votes"],
		})
	}
	pollData := map[string]any{
		"id":        poll["id"],
		"title":     poll["title"],
		"choices":   choicesData,
		"channelID": poll["broadcaster_id"],
		"channel":   poll["broadcaster_login"],
	}
	twitchForgetInteraction(ctx, env, channelID, "poll")
	return twitchAPIResult{Message: "Success", Data: pollData}
}

func twitchGetPoll(ctx context.Context, env *platform.Env, channelID, pollID string) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	if pollID != "" {
		query.Set("id", pollID)
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodGet, "polls", query, nil)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "getPoll", "getPoll failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if Truthy(twitchErrorField(payload)) {
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: response.Status, Type: twitchStringField(payload, "error")}
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 || response.Status == http.StatusNotFound {
		return twitchAPIResult{Err: true, Message: "Poll not found", Status: response.Status, Type: twitchNullishString(payload, "error", "not_found")}
	}
	var selected map[string]any
	if pollID != "" {
		selected, _ = list[0].(map[string]any)
	} else {
		for _, item := range list {
			candidate, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if twitchStringField(candidate, "status") == "ACTIVE" {
				selected = candidate
				break
			}
		}
		if selected == nil {
			selected, _ = list[0].(map[string]any)
		}
	}
	if selected == nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	choiceMaps, ok := twitchMapsFromAny(twitchArrayField(selected, "choices"))
	if !ok {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	choices := make([]any, 0, len(choiceMaps))
	for _, choice := range choiceMaps {
		channelPoints := any(0)
		if value, exists := choice["channel_points_votes"]; exists && value != nil {
			channelPoints = value
		}
		choices = append(choices, map[string]any{
			"id":                 choice["id"],
			"title":              choice["title"],
			"votes":              choice["votes"],
			"channelPointsVotes": channelPoints,
		})
	}
	startedAt := ""
	if value, ok := selected["started_at"].(string); ok {
		startedAt = value
	}
	duration := 0.0
	if number, ok := twitchNumber(selected["duration"]); ok && number != 0 {
		duration = number
	}
	pollData := map[string]any{
		"id":        selected["id"],
		"title":     selected["title"],
		"choices":   choices,
		"channelID": selected["broadcaster_id"],
		"channel":   selected["broadcaster_login"],
		"status":    selected["status"],
		"startedAt": startedAt,
		"duration":  duration,
	}
	return twitchAPIResult{Message: "Success", Data: pollData}
}

func twitchEndPoll(ctx context.Context, env *platform.Env, channelID, pollID, status string) twitchAPIResult {
	if status != "TERMINATED" && status != "ARCHIVED" {
		return twitchAPIResult{Err: true, Message: "Invalid status", Status: 400, Type: "invalid_status"}
	}
	body := map[string]any{
		"broadcaster_id": channelID,
		"id":             pollID,
		"status":         status,
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodPatch, "polls", nil, body)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "endPoll", "endPoll failed", map[string]any{
			"channelID": channelID,
			"pollID":    pollID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if Truthy(twitchErrorField(payload)) {
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: response.Status, Type: twitchStringField(payload, "error")}
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	poll, ok := list[0].(map[string]any)
	if !ok || poll == nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	choiceMaps, ok := twitchMapsFromAny(twitchArrayField(poll, "choices"))
	if !ok {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	choices := make([]any, 0, len(choiceMaps))
	for _, choice := range choiceMaps {
		choices = append(choices, map[string]any{
			"id":    choice["id"],
			"title": choice["title"],
			"votes": choice["votes"],
		})
	}
	pollData := map[string]any{
		"id":        poll["id"],
		"title":     poll["title"],
		"choices":   choices,
		"channelID": poll["broadcaster_id"],
		"channel":   poll["broadcaster_login"],
	}
	twitchForgetInteraction(ctx, env, channelID, "poll")
	return twitchAPIResult{Message: "Poll ended successfully", Data: pollData}
}

func twitchPredictionOutcomes(prediction map[string]any) ([]any, bool) {
	outcomeMaps, ok := twitchMapsFromAny(twitchArrayField(prediction, "outcomes"))
	if !ok {
		return nil, false
	}
	outcomes := make([]any, 0, len(outcomeMaps))
	for _, outcome := range outcomeMaps {
		outcomes = append(outcomes, map[string]any{
			"id":             outcome["id"],
			"title":          outcome["title"],
			"users":          outcome["users"],
			"channel_points": outcome["channel_points"],
			"top_predictors": outcome["top_predictors"],
			"color":          outcome["color"],
		})
	}
	return outcomes, true
}

func twitchFindPredictionOutcome(outcomes []any, winningID any) any {
	winner, _ := winningID.(string)
	if winner == "" {
		return nil
	}
	for _, item := range outcomes {
		outcome, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := outcome["id"].(string); id == winner {
			return outcome
		}
	}
	return nil
}

func twitchCreatePrediction(ctx context.Context, env *platform.Env, channelID, title string, outcomes []map[string]any, duration float64) twitchAPIResult {
	body := map[string]any{
		"broadcaster_id":    channelID,
		"title":             title,
		"outcomes":          outcomes,
		"prediction_window": duration,
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodPost, "predictions", nil, body)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "createPrediction", "createPrediction failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if Truthy(twitchErrorField(payload)) {
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: response.Status, Type: twitchStringField(payload, "error")}
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	prediction, ok := list[0].(map[string]any)
	if !ok || prediction == nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	predictionOutcomes, ok := twitchPredictionOutcomes(prediction)
	if !ok {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	data := map[string]any{
		"id":               prediction["id"],
		"title":            prediction["title"],
		"outcomes":         predictionOutcomes,
		"channelID":        prediction["broadcaster_id"],
		"channel":          prediction["broadcaster_login"],
		"predictionStatus": prediction["status"],
	}
	if winnerID := prediction["winning_outcome_id"]; Truthy(winnerID) {
		data["winning_outcome_id"] = winnerID
		data["winning_outcome"] = twitchFindPredictionOutcome(predictionOutcomes, winnerID)
	}
	twitchForgetInteraction(ctx, env, channelID, "prediction")
	return twitchAPIResult{Message: "Prediction created successfully", Data: data}
}

func twitchGetPrediction(ctx context.Context, env *platform.Env, channelID, predictionID string) twitchAPIResult {
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	if predictionID != "" {
		query.Set("id", predictionID)
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodGet, "predictions", query, nil)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "getPrediction", "getPrediction failed", map[string]any{
			"channelID": channelID,
			"error":     err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	if Truthy(twitchErrorField(payload)) {
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: response.Status, Type: twitchStringField(payload, "error")}
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 || response.Status == http.StatusNotFound {
		return twitchAPIResult{Err: true, Message: "Prediction not found", Status: response.Status, Type: twitchNullishString(payload, "error", "not_found")}
	}
	var selected map[string]any
	if predictionID != "" {
		selected, _ = list[0].(map[string]any)
	} else {
		for _, item := range list {
			candidate, ok := item.(map[string]any)
			if !ok {
				continue
			}
			status := twitchStringField(candidate, "status")
			if status == "ACTIVE" || status == "LOCKED" {
				selected = candidate
				break
			}
		}
		if selected == nil {
			selected, _ = list[0].(map[string]any)
		}
	}
	if selected == nil {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	outcomes, ok := twitchPredictionOutcomes(selected)
	if !ok {
		return twitchAPIResult{Err: true, Message: "Internal server error"}
	}
	createdAt := ""
	if value, ok := selected["created_at"].(string); ok {
		createdAt = value
	}
	window := 0.0
	if number, ok := twitchNumber(selected["prediction_window"]); ok && number != 0 {
		window = number
	}
	status := selected["status"]
	predictionData := map[string]any{
		"id":               selected["id"],
		"title":            selected["title"],
		"outcomes":         outcomes,
		"channelID":        selected["broadcaster_id"],
		"channel":          selected["broadcaster_login"],
		"predictionStatus": status,
		"status":           status,
		"createdAt":        createdAt,
		"predictionWindow": window,
	}
	if winnerID := selected["winning_outcome_id"]; Truthy(winnerID) {
		predictionData["winning_outcome_id"] = winnerID
		predictionData["winning_outcome"] = twitchFindPredictionOutcome(outcomes, winnerID)
	}
	return twitchAPIResult{Message: "Success", Data: predictionData}
}

func twitchEndPrediction(ctx context.Context, env *platform.Env, channelID, predictionID, status, winnerID string) twitchAPIResult {
	if status != "RESOLVED" && status != "CANCELED" && status != "LOCKED" {
		return twitchAPIResult{Err: true, Message: "Invalid status", Status: 400, Type: "invalid_status"}
	}
	body := map[string]any{
		"broadcaster_id": channelID,
		"id":             predictionID,
		"status":         status,
	}
	if status == "RESOLVED" && winnerID != "" {
		body["winning_outcome_id"] = winnerID
	}
	response, err := twitchHelixCall(ctx, env, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID}, http.MethodPatch, "predictions", nil, body)
	if err != nil {
		if message, _, ok := twitchAuthFailure(err); ok {
			return twitchAPIResult{Err: true, Message: message, Status: 403, Type: "permission_error"}
		}
		twitchLog(ctx, env, platform.LogLevelError, "endPrediction", "endPrediction failed", map[string]any{
			"channelID":    channelID,
			"predictionID": predictionID,
			"error":        err.Error(),
		})
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	payload, decodeErr := twitchDecodeJSONObject(response.Body)
	if decodeErr != nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	if Truthy(twitchErrorField(payload)) {
		return twitchAPIResult{Err: true, Message: twitchMessageField(payload), Status: response.Status, Type: twitchStringField(payload, "error")}
	}
	list := twitchArrayField(payload, "data")
	if len(list) == 0 {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	prediction, ok := list[0].(map[string]any)
	if !ok || prediction == nil {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	outcomes, ok := twitchPredictionOutcomes(prediction)
	if !ok {
		return twitchAPIResult{Err: true, Message: "Internal server error", Type: "error"}
	}
	predictionData := map[string]any{
		"id":               prediction["id"],
		"title":            prediction["title"],
		"outcomes":         outcomes,
		"channelID":        prediction["broadcaster_id"],
		"channel":          prediction["broadcaster_login"],
		"predictionStatus": prediction["status"],
	}
	if winnerID := prediction["winning_outcome_id"]; Truthy(winnerID) {
		predictionData["winning_outcome_id"] = winnerID
		predictionData["winning_outcome"] = twitchFindPredictionOutcome(outcomes, winnerID)
	}
	twitchForgetInteraction(ctx, env, channelID, "prediction")
	return twitchAPIResult{Message: "Prediction ended successfully", Data: predictionData}
}
