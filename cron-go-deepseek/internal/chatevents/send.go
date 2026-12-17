package chatevents

import (
	"context"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/domain"
)

func mintChatEffect(provenance *domain.ChatEffectProvenance) *ast.EffectContext {
	if provenance == nil {
		return nil
	}
	base := ast.NewTwitchEffectContext(ast.TwitchEffectInput{
		ChannelID: provenance.ChannelID,
		Origin: ast.EffectOrigin{
			Kind:       provenance.OriginKind,
			ID:         provenance.OriginID,
			OccurredAt: provenance.OccurredAt,
		},
		Actor: ast.EffectActor{
			UserID:      provenance.ActorUserID,
			DisplayName: provenance.ActorDisplayName,
		},
	})
	if base == nil {
		return nil
	}
	return ast.ScopeEffect(base, provenance.ChannelID, provenance.ScopeID)
}

func buildSendRequest(channelID, message string, sendContext *domain.ChatSendMessageContext) ast.Request {
	if sendContext == nil {
		return ast.Request{
			Mode:   ast.ModeDeliverLiteral,
			Source: message,
			Context: ast.ContextSpec{
				Platform:  "twitch",
				ChannelID: channelID,
			},
			Delivery: ast.DeliveryOptions{
				ChatEnabled: true,
				Origin:      "alert",
			},
		}
	}
	requestChannelID := sendContext.ChannelID
	if requestChannelID == "" {
		requestChannelID = channelID
	}
	requestContext := ast.ContextSpec{
		Platform:      "twitch",
		ChannelID:     requestChannelID,
		ScopeType:     sendContext.ScopeType,
		ScopeName:     sendContext.ScopeName,
		ScopeAliases:  append([]string(nil), sendContext.ScopeAliases...),
		EventData:     sendContext.EventData,
		EventsubData:  sendContext.EventsubData,
		Count:         sendContext.Count,
		Variables:     sendContext.Variables,
		ExtraContext:  sendContext.ExtraContext,
		UserLevel:     sendContext.UserLevel,
		EffectContext: mintChatEffect(sendContext.Effect),
	}
	if sendContext.UserPlan != "" {
		requestContext.UserPlan = ast.Plan(sendContext.UserPlan)
	}
	if sendContext.Argument != nil {
		requestContext.Argument = *sendContext.Argument
	}
	return ast.Request{
		Mode:             ast.ModeExecute,
		Source:           message,
		Context:          requestContext,
		LiteralArguments: sendContext.LiteralArguments,
		Delivery: ast.DeliveryOptions{
			ChatEnabled: true,
			Origin:      "alert",
		},
	}
}

// SendMessage mirrors the sendTwitchChatMessage path used by chat
// announcements: plain account-health text uses ModeDeliverLiteral (no parser,
// no refs), while chat announcements parse and deliver in ModeExecute through
// the shared AST engine with origin alert.
func (c *Client) SendMessage(ctx context.Context, channelID, message string, sendContext *domain.ChatSendMessageContext) (domain.ChatSendResult, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return domain.ChatSendResult{}, err
	}
	executor, err := c.executorFor(ctx)
	if err != nil {
		return domain.ChatSendResult{}, err
	}
	request := buildSendRequest(channelID, message, sendContext)
	result, err := executor.Execute(ctx, request)
	if err != nil {
		if ctx.Err() != nil {
			return domain.ChatSendResult{}, ctx.Err()
		}
		// sendTwitchChatMessage catches unexpected errors and returns an error
		// result; only required-goal errors are rethrown (not reachable here).
		return domain.ChatSendResult{
			Error:   true,
			Message: "Error sending Twitch chat message",
			Status:  500,
			Type:    "error",
			Reason:  err.Error(),
		}, nil
	}
	delivery := result.Delivery
	if delivery.Error {
		return domain.ChatSendResult{
			Error:   true,
			Message: delivery.Message,
			Status:  delivery.Status,
			Type:    delivery.Type,
			Reason:  delivery.Message,
			Sent:    delivery.Sent,
		}, nil
	}
	messageText := delivery.Message
	if strings.TrimSpace(result.ParsedText) != "" && delivery.Sent > 0 {
		messageText = "Message sent"
	}
	if messageText == "" {
		messageText = "AST message delivered"
	}
	status := delivery.Status
	if status == 0 {
		status = 200
	}
	return domain.ChatSendResult{
		Error:   false,
		Message: messageText,
		Status:  status,
		Type:    "success",
		Sent:    delivery.Sent,
	}, nil
}
