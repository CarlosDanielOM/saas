package announcements

import (
	"context"
	"errors"
	"fmt"

	"dimacron/internal/core"
	"dimacron/internal/domain"
)

// Health is the domain.Handler for account-health-notifications-v1.
func Health(ctx context.Context, env *core.Env, event domain.Event) error {
	if !isEligibleHealthEvent(event) {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Account-health notifications require a channel identity")
	}
	deps, err := newStoreDeps(env)
	if err != nil {
		return err
	}
	return ApplyHealth(ctx, event, deps)
}

func isEligibleHealthEvent(event domain.Event) bool {
	return event.Source != sourceTwitchEventsubTest &&
		event.Metadata["durableChatHandled"] == true &&
		event.Type == "stream.started"
}

// ApplyHealth executes account-health-notifications-v1 with injectable dependencies.
func ApplyHealth(ctx context.Context, event domain.Event, deps Dependencies) error {
	if !isEligibleHealthEvent(event) {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Account-health notifications require a channel identity")
	}

	stale, err := deps.HasNewerLifecycleEvent(ctx, event)
	if err != nil {
		return err
	}
	if stale {
		return nil
	}

	streamer, err := deps.GetStreamer(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	if streamer == nil || !streamer.ChatEnabled {
		return nil
	}

	cfg, err := deps.GetEventsubConfig(ctx, event.ChannelID, "stream.online")
	if err != nil {
		return err
	}
	if cfg == nil {
		cfg = defaultConfig("stream.online")
	}
	if !cfg.Enabled {
		return nil
	}

	hasCommands, err := deps.HasCommands(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	if !hasCommands {
		return nil
	}

	lang, err := deps.GetLanguage(ctx, event.ChannelID)
	if err != nil {
		return err
	}

	message := accountHealthMessage(streamer, lang)
	if message == "" {
		return nil
	}

	// Health warnings are plain text with no AST context.
	result, err := deps.SendMessage(ctx, event.ChannelID, message, nil)
	if err != nil {
		return err
	}
	if result.Error {
		detail := result.Message
		if detail == "" {
			detail = result.Type
		}
		if detail == "" {
			detail = "unknown error"
		}
		return fmt.Errorf("Sending account health notification failed: %s", detail)
	}
	return nil
}
