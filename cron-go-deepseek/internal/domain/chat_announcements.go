package domain

import (
	"context"
	"errors"
	"fmt"
	"strconv"
)

type chatAnnouncementsHandler struct {
	deps ChatAnnouncementsDeps
}

// NewChatAnnouncementsHandler ports the chat-announcements-v1 consumer handler
// from chat_announcement_events.ts:applyChatAnnouncementDomainEvent.
func NewChatAnnouncementsHandler(deps ChatAnnouncementsDeps) Handler {
	return &chatAnnouncementsHandler{deps: deps}
}

// Handle ports applyChatAnnouncementDomainEvent with every reachable guard,
// cache, Mongo, activity and chat effect preserved.
func (h *chatAnnouncementsHandler) Handle(ctx context.Context, event Envelope) error {
	if h == nil {
		return nil
	}
	if event.Source == "twitch-eventsub-test" || !chatMetadataDurableHandled(event) ||
		!chatAnnouncementEventType(event.Type) {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Chat announcements require a channel identity")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.deps == nil {
		return errors.New("chat announcements: dependencies are not configured")
	}

	rawEvent := chatPayloadEvent(event)
	originalType := chatOriginalEventType(event)
	data := chatAlertData(event.Type, rawEvent)
	note := func(decision ChatAlertDecision) {
		_ = h.deps.RecordAlert(ctx, ChatAlert{
			Type:      originalType,
			ChannelID: event.ChannelID,
			Payload:   rawEvent,
			Ref:       event.EventKey,
			Data:      data,
			Decision:  decision,
		})
	}
	skip := func(reason string) {
		note(chatSkippedDecision(reason))
	}

	// Retained deliveries and admin replay can predate the ingress origin
	// filter. Not alerts that were due: foreign shared-chat copies and
	// notices this consumer never announces.
	if IsForeignSharedChatEvent(event.Type, rawEvent, event.ChannelID) {
		return nil
	}
	if event.Type == "channel.chat.notification" && !IsSupportedChatNotice(rawEvent["notice_type"]) {
		return nil
	}

	// Both stream.started and stream.ended are fenced by the newer lifecycle
	// event check so retained or replayed deliveries cannot announce a stream
	// state that a later lifecycle event already superseded.
	if event.Type == "stream.started" || event.Type == "stream.ended" {
		newer, err := h.deps.HasNewerLifecycleEvent(ctx, event)
		if err != nil {
			return err
		}
		if newer {
			skip("stale")
			return nil
		}
	}
	streamer, err := h.deps.GetStreamer(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	// No account (deleted or never one): no row, so a late retry never
	// recreates data for it.
	if streamer == nil {
		return nil
	}
	if streamer.ChatEnabled == "false" {
		skip("chat_disabled")
		return nil
	}

	if event.Type == "channel.bits.received" {
		skipLegacy, err := h.deps.ShouldSkipLegacyBits(ctx, event, originalType)
		if err != nil {
			return err
		}
		if skipLegacy {
			return nil
		}
	}

	config, err := h.deps.GetEventsubConfig(ctx, event.ChannelID, originalType)
	if err != nil {
		return err
	}
	cfg := defaultChatEventsubConfig(originalType)
	if config != nil {
		cfg = *config
	}
	if !cfg.Enabled {
		skip("alert_disabled")
		return nil
	}

	message := cfg.Message
	var variables map[string]string
	var argument *string
	switch event.Type {
	case "channel.chat.notification":
		language, err := h.deps.GetLanguage(ctx, event.ChannelID)
		if err != nil {
			return err
		}
		message = ResolveChatNotificationMessage(rawEvent["notice_type"], cfg, language)
	case "channel.bits.received":
		rules, err := h.deps.GetBitsRules(ctx, event.ChannelID, cfg)
		if err != nil {
			return err
		}
		message = ChatCheerMessage(cfg, rawEvent, rules)
		argumentText := GetBitsMessageText(rawEvent["message"])
		argument = &argumentText
		bitsText := ""
		if bitsValue, exists := rawEvent["bits"]; exists && bitsValue != nil {
			bitsText = chatJSString(bitsValue)
		}
		variables = map[string]string{
			"bits":      bitsText,
			"user":      chatStringOrEmpty(rawEvent["user_name"]),
			"userLogin": chatStringOrEmpty(rawEvent["user_login"]),
		}
	case "channel.follow.received":
		count, err := h.deps.IncrementFollowCount(ctx, event.ChannelID, event.EventKey)
		if err != nil {
			return err
		}
		if cfg.TodayFollows {
			message = fmt.Sprintf("%s (Follow #%d)", cfg.Message, count)
		}
		if chatTrim(message) != "" {
			suppress, err := h.deps.ShouldSuppressFollowAlerts(ctx, event.ChannelID, event.EventKey)
			if err != nil {
				return err
			}
			if suppress {
				skip("follow_defense")
				return nil
			}
		}
		variables = map[string]string{
			"user":      chatStringOrEmpty(rawEvent["user_name"]),
			"userLogin": chatStringOrEmpty(rawEvent["user_login"]),
			"count":     strconv.FormatInt(count, 10),
		}
	}

	if chatTrim(message) == "" {
		skip("empty_message")
		return nil
	}

	// Only the production durable consumer mints event authority, after all
	// owner/config gates. Anonymous/system events are attributed to the
	// channel, never synthetic badge authority.
	var effect *ChatEffectProvenance
	if event.Source == "twitch-eventsub" {
		actorUserID := firstTruthyChatString(rawEvent, event.ChannelID,
			"chatter_user_id", "user_id", "from_broadcaster_user_id")
		actorDisplayName := firstTruthyChatString(rawEvent, "",
			"chatter_user_name", "user_name", "from_broadcaster_user_name")
		configID := cfg.ID
		if configID == "" {
			configID = cfg.Type
		}
		effect = &ChatEffectProvenance{
			ChannelID:        event.ChannelID,
			OriginKind:       "twitch-event",
			OriginID:         event.EventKey,
			OccurredAt:       chatFormatISO(event.OccurredAt),
			ActorUserID:      actorUserID,
			ActorDisplayName: actorDisplayName,
			ScopeID:          "eventsub:" + configID + ":" + originalType,
		}
	}

	sendContext := &ChatSendMessageContext{
		ChannelID:    event.ChannelID,
		Effect:       effect,
		EventData:    rawEvent,
		EventsubData: chatEventsubDocument(cfg),
		Variables:    variables,
	}
	if argument != nil {
		sendContext.Argument = argument
		sendContext.LiteralArguments = true
	}

	result, err := h.deps.SendMessage(ctx, event.ChannelID, message, sendContext)
	if err != nil {
		note(chatFailedDecisionFromError(err))
		return err
	}
	decision := ChatSendDecision(result)
	note(decision)
	if result.Error {
		detail := result.Message
		if detail == "" {
			detail = result.Type
		}
		if detail == "" {
			detail = "unknown error"
		}
		return fmt.Errorf("Sending %s chat announcement failed: %s", originalType, detail)
	}
	return nil
}
