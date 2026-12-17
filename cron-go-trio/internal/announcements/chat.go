package announcements

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"dimacron/internal/ast"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/domain"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Chat is the domain.Handler for chat-announcements-v1.
func Chat(ctx context.Context, env *core.Env, event domain.Event) error {
	if !isEligibleChatEvent(event) {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Chat announcements require a channel identity")
	}
	rawEvent := payloadEvent(event)
	if IsForeignSharedChatEvent(event.Type, rawEvent, event.ChannelID) {
		return nil
	}
	if event.Type == "channel.chat.notification" && !IsSupportedChatNotice(rawEvent["notice_type"]) {
		return nil
	}
	deps, err := newStoreDeps(env)
	if err != nil {
		return err
	}
	return ApplyChat(ctx, event, deps)
}

func isEligibleChatEvent(event domain.Event) bool {
	if event.Source == sourceTwitchEventsubTest {
		return false
	}
	if event.Metadata["durableChatHandled"] != true {
		return false
	}
	return isSupportedEventType(event.Type)
}

// ApplyChat executes chat-announcements-v1 with injectable dependencies.
func ApplyChat(ctx context.Context, event domain.Event, deps Dependencies) error {
	if !isEligibleChatEvent(event) {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Chat announcements require a channel identity")
	}
	rawEvent := payloadEvent(event)
	origType := originalEventType(event)

	var alertData map[string]any
	if event.Type == "channel.chat.notification" {
		alertData = map[string]any{"notice": jsOrEmptyString(rawEvent["notice_type"])}
	}
	alertSrc := AlertSource{
		Type:      origType,
		ChannelID: event.ChannelID,
		Payload:   rawEvent,
		Ref:       event.EventKey,
		Data:      alertData,
	}
	note := func(decision AlertDecision) {
		if deps != nil {
			deps.RecordAlert(alertSrc, decision)
		}
	}
	skip := func(reason string) error {
		note(AlertDecision{Outcome: "skipped", Reason: reason})
		return nil
	}

	// Retained deliveries and admin replay can predate the ingress origin filter.
	// Foreign shared-chat events and unsupported notices never write alert rows.
	if IsForeignSharedChatEvent(event.Type, rawEvent, event.ChannelID) {
		return nil
	}
	if event.Type == "channel.chat.notification" && !IsSupportedChatNotice(rawEvent["notice_type"]) {
		return nil
	}

	if event.Type == "stream.started" || event.Type == "stream.ended" {
		stale, err := deps.HasNewerLifecycleEvent(ctx, event)
		if err != nil {
			return err
		}
		if stale {
			return skip("stale")
		}
	}

	streamer, err := deps.GetStreamer(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	// Deleted or missing account: emit no alert row so late retries never recreate data.
	if streamer == nil {
		return nil
	}
	if !streamer.ChatEnabled {
		return skip("chat_disabled")
	}

	if event.Type == "channel.bits.received" {
		skipLegacy, err := deps.ShouldSkipLegacyBits(ctx, event, origType)
		if err != nil {
			return err
		}
		if skipLegacy {
			return nil
		}
	}

	cfg, err := deps.GetEventsubConfig(ctx, event.ChannelID, origType)
	if err != nil {
		return err
	}
	if cfg == nil {
		cfg = defaultConfig(origType)
	}
	if !cfg.Enabled {
		return skip("alert_disabled")
	}

	message := cfg.Message
	var variables map[string]string
	var argument string
	hasArgument := false

	switch event.Type {
	case "channel.chat.notification":
		lang, err := deps.GetLanguage(ctx, event.ChannelID)
		if err != nil {
			return err
		}
		message = ResolveChatNotificationMessage(rawEvent["notice_type"], cfg, lang)
	case "channel.bits.received":
		rules, err := deps.GetBitsRules(ctx, event.ChannelID, cfg)
		if err != nil {
			return err
		}
		message = cheerMessage(cfg, rawEvent, rules)
		argument = GetBitsMessageText(rawEvent["message"])
		hasArgument = true
		variables = map[string]string{
			"bits":      jsNullishString(rawEvent, "bits"),
			"user":      jsOrEmptyString(rawEvent["user_name"]),
			"userLogin": jsOrEmptyString(rawEvent["user_login"]),
		}
	case "channel.follow.received":
		count, err := deps.IncrementFollowCount(ctx, event.ChannelID, event.EventKey)
		if err != nil {
			return err
		}
		if cfg.TodayFollows {
			message = fmt.Sprintf("%s (Follow #%d)", cfg.Message, count)
		}
		if doc.TrimSpace(message) != "" {
			suppressed, err := deps.ShouldSuppressFollowAlerts(ctx, event.ChannelID, event.EventKey)
			if err != nil {
				return err
			}
			if suppressed {
				return skip("follow_defense")
			}
		}
		variables = map[string]string{
			"user":      jsOrEmptyString(rawEvent["user_name"]),
			"userLogin": jsOrEmptyString(rawEvent["user_login"]),
			"count":     strconv.FormatInt(count, 10),
		}
	}

	if doc.TrimSpace(message) == "" {
		return skip("empty_message")
	}

	// Only the production durable consumer mints event authority, after all owner/config gates.
	// Anonymous/system events are attributed to the channel, never synthetic badge authority.
	effect := buildAnnouncementEffect(event, rawEvent, cfg, origType)

	eventsubData := cfg.Raw
	if eventsubData == nil {
		eventsubData = bson.M{
			"enabled":      cfg.Enabled,
			"message":      cfg.Message,
			"type":         cfg.Type,
			"cheerTiers":   cfg.CheerTiers,
			"todayFollows": cfg.TodayFollows,
		}
		if cfg.ID != "" {
			eventsubData["_id"] = cfg.ID
		}
	}

	sendCtx := &SendContext{
		ChannelID:        event.ChannelID,
		Effect:           effect,
		EventData:        rawEvent,
		EventsubData:     eventsubData,
		Argument:         argument,
		HasArgument:      hasArgument,
		LiteralArguments: hasArgument,
		Variables:        variables,
		Origin:           "alert",
	}

	result, err := deps.SendMessage(ctx, event.ChannelID, message, sendCtx)
	if err != nil {
		note(AlertDecision{
			Outcome:  "failed",
			Reason:   "send_failed",
			Error:    err.Error(),
			HasError: true,
		})
		return err
	}

	note(ChatSendDecision(result))
	if result.Error {
		detail := result.Message
		if detail == "" {
			detail = result.Type
		}
		if detail == "" {
			detail = "unknown error"
		}
		return fmt.Errorf("Sending %s chat announcement failed: %s", origType, detail)
	}
	return nil
}

func buildAnnouncementEffect(event domain.Event, rawEvent bson.M, cfg *EventsubConfig, origType string) *ast.Effect {
	if event.Source != sourceTwitchEventsub {
		return nil
	}
	actorID := firstTruthyString(
		rawEvent["chatter_user_id"],
		rawEvent["user_id"],
		rawEvent["from_broadcaster_user_id"],
		event.ChannelID,
	)
	actorName := firstTruthyString(
		rawEvent["chatter_user_name"],
		rawEvent["user_name"],
		rawEvent["from_broadcaster_user_name"],
	)
	configID := cfg.ID
	if configID == "" {
		configID = cfg.Type
	}
	return ast.NewTwitchEffect(ast.EffectInput{
		ChannelID: event.ChannelID,
		Origin: ast.EffectOrigin{
			Kind:       ast.OriginTwitchEvent,
			ID:         event.EventKey,
			OccurredAt: doc.ISOTime(event.OccurredAt),
		},
		Actor: ast.EffectActor{
			UserID:      actorID,
			DisplayName: actorName,
		},
	}).Scope(event.ChannelID, fmt.Sprintf("eventsub:%s:%s", configID, origType))
}
