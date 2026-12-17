package functions

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
)

var communityPetValidErrorCodePattern = regexp.MustCompile(`^[a-z_]{1,80}$`)

func communityPetEmoteNamesFromEventData(eventData map[string]any) []string {
	if eventData == nil {
		return nil
	}
	fragments := doc.Array(doc.Get(eventData, "message", "fragments"))
	if fragments == nil {
		return nil
	}
	names := make([]string, 0)
	for _, raw := range fragments {
		fragment := doc.Map(raw)
		if fragment == nil || doc.String(fragment, "type") != "emote" {
			continue
		}
		if value, ok := fragment["text"].(string); ok {
			names = append(names, value)
		}
	}
	return names
}

func communityPetErrorCode(err error) string {
	var petErr *communityPetError
	if errors.As(err, &petErr) && petErr != nil && communityPetValidErrorCodePattern.MatchString(petErr.Code) {
		return petErr.Code
	}
	return "pet_admission_failed"
}

func communityPetActionHandler(operation string) ast.Handler {
	return func(ctx context.Context, call *ast.Call, args []ast.Value) (ast.Value, error) {
		if call == nil || call.Context == nil {
			return "Error: pet_context_required", nil
		}
		c := call.Context
		if c.EnforceFunctionPermissions != false || c.Authorization == nil || c.Authorization.Origin != "authored" ||
			c.TimerDepth > 0 || c.Platform != "twitch" {
			return "Error: pet_context_required", nil
		}
		identity, ok := ast.NextPetAction(c.EffectContext, c.BroadcasterID)
		if !ok || identity == nil {
			return "Error: pet_context_required", nil
		}
		var text string
		if len(args) > 0 {
			text = JoinArgs(args, 0)
		} else {
			text = c.Argument
		}
		text = strings.TrimSpace(text)
		if text == "" || communityRuneLen(text) > 2000 {
			return "Error: invalid_pet_text", nil
		}
		input := communityPetInput{
			ChannelID: c.BroadcasterID,
			Operation: operation,
			Text:      text,
			ActionKey: identity.ActionKey,
			Origin: communityPetOrigin{
				Kind:       identity.Origin.Kind,
				ID:         identity.Origin.ID,
				OccurredAt: identity.Origin.OccurredAt,
				SessionID:  identity.Origin.SessionID,
			},
			Actor: communityPetActor{
				UserID:      identity.Actor.UserID,
				DisplayName: identity.Actor.DisplayName,
			},
		}
		if identity.Actor.Chat != nil {
			chat := identity.Actor.Chat
			badges := make([]communityPetBadge, 0, len(chat.Badges))
			for _, badge := range chat.Badges {
				badges = append(badges, communityPetBadge{SetID: badge.SetID, ID: badge.ID, Info: badge.Info})
			}
			input.Actor.Chat = &communityPetActorChat{Login: chat.Login, Message: chat.Message, Badges: badges}
		}
		if operation == "talk" {
			input.EmoteNames = communityPetEmoteNamesFromEventData(c.EventData)
		}
		if _, err := communityPetAdmit(ctx, call.Env, input); err != nil {
			return "Error: " + communityPetErrorCode(err), nil
		}
		return "", nil
	}
}

func communityRegisterPet(r *ast.Registry, _ Adapters) error {
	if err := r.Register("pet.talk", communityPetActionHandler("talk"), ast.FunctionMeta{
		Description:  "Speaks supplied text with the pet voice, without an LLM. Waits its turn in the TTS queue, in order with normal TTS messages. Requires a configured command or Twitch event action.",
		Syntax:       "pet.talk text",
		Category:     "pet",
		PlanTier:     ast.PlanPremium,
		MinUserLevel: 1,
		Surfaces:     []string{"authoring"},
		Examples:     []string{"pet.talk Hello chat!"},
		Keywords:     []string{"pet", "mascota", "speech", "talk"},
	}); err != nil {
		return err
	}
	return r.Register("pet.ask", communityPetActionHandler("ask"), ast.FunctionMeta{
		Description:  "Asks the pet personality for a reply, then speaks it. Waits in the TTS queue or the pet queue, as set on the Pet page. Requires a configured command or Twitch event action.",
		Syntax:       "pet.ask prompt",
		Category:     "pet",
		PlanTier:     ast.PlanPremium,
		MinUserLevel: 1,
		Surfaces:     []string{"authoring"},
		Examples:     []string{"pet.ask Welcome our new follower!"},
		Keywords:     []string{"pet", "mascota", "speech", "ask"},
	})
}
