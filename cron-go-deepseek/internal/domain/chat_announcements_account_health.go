package domain

import (
	"context"
	"errors"
	"fmt"
)

type accountHealthNotificationsHandler struct {
	deps ChatAnnouncementsDeps
}

// NewAccountHealthNotificationsHandler ports the
// account-health-notifications-v1 consumer handler from
// chat_announcement_events.ts:applyAccountHealthNotificationDomainEvent.
func NewAccountHealthNotificationsHandler(deps ChatAnnouncementsDeps) Handler {
	return &accountHealthNotificationsHandler{deps: deps}
}

// Handle ports applyAccountHealthNotificationDomainEvent.
func (h *accountHealthNotificationsHandler) Handle(ctx context.Context, event Envelope) error {
	if h == nil {
		return nil
	}
	if event.Source == "twitch-eventsub-test" || !chatMetadataDurableHandled(event) ||
		event.Type != "stream.started" {
		return nil
	}
	if event.ChannelID == "" {
		return errors.New("Account-health notifications require a channel identity")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.deps == nil {
		return errors.New("account-health notifications: dependencies are not configured")
	}

	newer, err := h.deps.HasNewerLifecycleEvent(ctx, event)
	if err != nil {
		return err
	}
	if newer {
		return nil
	}

	streamer, err := h.deps.GetStreamer(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	if streamer == nil || streamer.ChatEnabled == "false" {
		return nil
	}
	config, err := h.deps.GetEventsubConfig(ctx, event.ChannelID, "stream.online")
	if err != nil {
		return err
	}
	cfg := defaultChatEventsubConfig("stream.online")
	if config != nil {
		cfg = *config
	}
	if !cfg.Enabled {
		return nil
	}
	hasCommands, err := h.deps.HasCommands(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	if !hasCommands {
		return nil
	}
	language, err := h.deps.GetLanguage(ctx, event.ChannelID)
	if err != nil {
		return err
	}
	spanish := language == "es"

	message := ""
	switch {
	case streamer.Actived == "false":
		if spanish {
			message = "Tu cuenta fue desactivada. Por favor reactiva tu cuenta en https://domdimabot.com para seguir usando el bot."
		} else {
			message = "Your account got deactivated, please go ahead and reactivate your account on https://domdimabot.com to continue using the bot."
		}
	case streamer.HasPermissions != "true" || streamer.RefreshToken == "":
		if spanish {
			message = "Tu token ha expirado y el bot no tiene permisos para gestionar tu canal. Por favor vuelve a autenticarte en el dashboard en https://domdimabot.com."
		} else {
			message = "Your token has expired and the bot does not have permissions to manage your channel, please reauthenticate on the dashboard at https://domdimabot.com."
		}
	case streamer.UpToDatePermissions == "false":
		if spanish {
			message = "Hay nuevas funciones que requieren nuevos permisos de acceso. Por favor vuelve a autenticarte para darles acceso en https://domdimabot.com."
		} else {
			message = "There are new features that require new permission access, please reauthenticate to give access to them at https://domdimabot.com."
		}
	}
	if message == "" {
		return nil
	}
	result, err := h.deps.SendMessage(ctx, event.ChannelID, message, nil)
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
