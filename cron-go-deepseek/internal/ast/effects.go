package ast

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/doc"
)

// WidgetSignalsPerRun is how many widget signals one command run (including
// command references) may send.
const WidgetSignalsPerRun = 5

// EffectOrigin identifies the verified ingress event behind an effect.
type EffectOrigin struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	OccurredAt string `json:"occurredAt"`
	SessionID  string `json:"sessionId,omitempty"`
}

// EffectBadge is a sanitized Twitch chat badge.
type EffectBadge struct {
	SetID string `json:"set_id"`
	ID    string `json:"id"`
	Info  string `json:"info"`
}

// EffectChat is the verified triggering chat message.
type EffectChat struct {
	Login   string        `json:"login"`
	Message string        `json:"message"`
	Badges  []EffectBadge `json:"badges"`
}

// EffectActor is the verified actor of an effect.
type EffectActor struct {
	UserID      string      `json:"userId"`
	DisplayName string      `json:"displayName"`
	Chat        *EffectChat `json:"chat,omitempty"`
}

// TwitchEffectInput is the verified ingress data used to mint an effect
// context. Only verified Twitch ingress or the gated durable consumer may
// construct one.
type TwitchEffectInput struct {
	ChannelID string
	Origin    EffectOrigin
	Actor     EffectActor
}

// PetAction is a reserved, de-duplicable pet action identity.
type PetAction struct {
	Origin    EffectOrigin
	Actor     EffectActor
	ActionKey string
}

// GoalContribution is a reserved goal contribution invocation.
type GoalContribution struct {
	Origin         EffectOrigin
	Actor          EffectActor
	ActionKey      string
	EventsubConfig bool
}

// WidgetSignal is a reserved widget signal identity.
type WidgetSignal struct {
	Origin    EffectOrigin
	Actor     EffectActor
	ActionKey string
}

type effectSignalBudget struct {
	signals int
}

type effectState struct {
	channelID  string
	origin     EffectOrigin
	actor      EffectActor
	path       []string
	next       int
	goalNext   int
	signalNext int
	budget     *effectSignalBudget
}

// EffectContext is opaque live authority. Its state is held in an unexported
// pointer and is never serialized; a JSON round-trip or zero value has no
// authority.
type EffectContext struct {
	state *effectState
}

// MarshalJSON refuses serialization: effect authority must never cross a
// cache boundary.
func (e EffectContext) MarshalJSON() ([]byte, error) {
	return nil, fmt.Errorf("ast: effect context is not serializable")
}

// UnmarshalJSON produces an inert context with no authority.
func (e *EffectContext) UnmarshalJSON([]byte) error {
	e.state = nil
	return nil
}

func cloneEffectActor(actor EffectActor) EffectActor {
	clone := EffectActor{UserID: actor.UserID, DisplayName: actor.DisplayName}
	if actor.Chat != nil {
		chat := &EffectChat{Login: actor.Chat.Login, Message: actor.Chat.Message, Badges: append([]EffectBadge(nil), actor.Chat.Badges...)}
		clone.Chat = chat
	}
	return clone
}

func cloneEffectOrigin(origin EffectOrigin) EffectOrigin {
	return origin
}

func mintEffect(state effectState) *EffectContext {
	return &EffectContext{state: &state}
}

func effectStateOf(effect *EffectContext) *effectState {
	if effect == nil || effect.state == nil {
		return nil
	}
	return effect.state
}

var (
	twitchChannelIDRegexp = regexp.MustCompile(`^\d{1,30}$`)
	effectChatLoginRegexp = regexp.MustCompile(`(?i)^[a-z0-9_]{1,25}$`)
)

func parseEffectDate(value string) bool {
	if value == "" {
		return false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05Z0700",
		"2006-01-02",
		time.RFC1123,
		time.RFC1123Z,
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, value); err == nil && !parsed.IsZero() {
			return true
		}
	}
	return false
}

// NewTwitchEffectContext mints live effect authority from verified Twitch
// ingress data. Invalid input returns nil.
func NewTwitchEffectContext(input TwitchEffectInput) *EffectContext {
	if !twitchChannelIDRegexp.MatchString(input.ChannelID) {
		return nil
	}
	if strings.TrimSpace(input.Origin.ID) == "" || doc.RuneLen(input.Origin.ID) > 200 {
		return nil
	}
	if !parseEffectDate(input.Origin.OccurredAt) {
		return nil
	}
	if input.Origin.Kind != "chat-command" && input.Origin.Kind != "twitch-event" {
		return nil
	}
	if strings.TrimSpace(input.Actor.UserID) == "" || doc.RuneLen(input.Actor.UserID) > 100 {
		return nil
	}
	if doc.RuneLen(input.Actor.DisplayName) > 100 {
		return nil
	}
	actor := EffectActor{UserID: input.Actor.UserID, DisplayName: input.Actor.DisplayName}
	if input.Origin.Kind == "chat-command" && input.Actor.Chat != nil {
		rawChat := input.Actor.Chat
		validChat := effectChatLoginRegexp.MatchString(rawChat.Login) &&
			rawChat.Message != "" && doc.RuneLen(rawChat.Message) <= 2000 &&
			len(rawChat.Badges) <= 50
		if validChat {
			badges := make([]EffectBadge, 0, len(rawChat.Badges))
			for _, badge := range rawChat.Badges {
				badges = append(badges, EffectBadge{
					SetID: doc.LimitRunes(jsStringOrEmpty(badge.SetID), 80),
					ID:    doc.LimitRunes(jsStringOrEmpty(badge.ID), 80),
					Info:  doc.LimitRunes(jsStringOrEmpty(badge.Info), 80),
				})
			}
			actor.Chat = &EffectChat{
				Login:   rawChat.Login,
				Message: rawChat.Message,
				Badges:  badges,
			}
		}
	}
	origin := cloneEffectOrigin(input.Origin)
	return mintEffect(effectState{
		channelID: input.ChannelID,
		origin:    origin,
		actor:     actor,
		path:      []string{},
		budget:    &effectSignalBudget{signals: 0},
	})
}

func jsStringOrEmpty(value string) string {
	return value
}

// ScopeEffect appends a stored config ID to the effect path. It requires the
// effect to belong to the same channel and a non-empty config ID.
func ScopeEffect(effect *EffectContext, channelID, configID string) *EffectContext {
	state := effectStateOf(effect)
	if state == nil || state.channelID != channelID || configID == "" {
		return nil
	}
	path := make([]string, 0, len(state.path)+1)
	path = append(path, state.path...)
	path = append(path, configID)
	return mintEffect(effectState{
		channelID: state.channelID,
		origin:    cloneEffectOrigin(state.origin),
		actor:     cloneEffectActor(state.actor),
		path:      path,
		budget:    state.budget,
	})
}

// ForkEffect reserves a reference branch. It only forks a scoped effect.
func ForkEffect(effect *EffectContext) *EffectContext {
	state := effectStateOf(effect)
	if state == nil || len(state.path) == 0 {
		return nil
	}
	branch := state.next
	state.next++
	path := make([]string, 0, len(state.path)+1)
	path = append(path, state.path...)
	path = append(path, "reference:"+strconv.Itoa(branch))
	return mintEffect(effectState{
		channelID: state.channelID,
		origin:    cloneEffectOrigin(state.origin),
		actor:     cloneEffectActor(state.actor),
		path:      path,
		budget:    state.budget,
	})
}

func jsStringify(value any) string {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func sha256Hex(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func safeEffectCounter(value int) bool {
	return value >= 0 && int64(value) <= 9007199254740991
}

// NextPetAction reserves a pet action identity for a scoped effect belonging
// to channelID. The valid flag is false without live authority.
func NextPetAction(effect *EffectContext, channelID string) (*PetAction, bool) {
	state := effectStateOf(effect)
	if state == nil || state.channelID != channelID || len(state.path) == 0 || !safeEffectCounter(state.next) {
		return nil, false
	}
	current := state.next
	state.next++
	key := "pet:v1:" + sha256Hex(jsStringify([]any{state.path, current}))
	return &PetAction{
		Origin:    cloneEffectOrigin(state.origin),
		Actor:     cloneEffectActor(state.actor),
		ActionKey: key,
	}, true
}

// NextGoalContribution reserves a goal invocation identity; the pet action
// counter is untouched.
func NextGoalContribution(effect *EffectContext, channelID string) (*GoalContribution, bool) {
	state := effectStateOf(effect)
	if state == nil || state.channelID != channelID || len(state.path) == 0 || !safeEffectCounter(state.goalNext) {
		return nil, false
	}
	current := state.goalNext
	state.goalNext++
	key := "goal:v1:" + sha256Hex(jsStringify([]any{state.path, current}))
	return &GoalContribution{
		Origin:         cloneEffectOrigin(state.origin),
		Actor:          cloneEffectActor(state.actor),
		ActionKey:      key,
		EventsubConfig: strings.HasPrefix(state.path[0], "eventsub:"),
	}, true
}

// NextWidgetSignal reserves a widget signal identity. Status is "" on
// success, "limit" when the per-run budget of 5 is spent, or "unavailable"
// without live authority.
func NextWidgetSignal(effect *EffectContext, channelID string) (*WidgetSignal, string) {
	state := effectStateOf(effect)
	if state == nil || state.channelID != channelID || len(state.path) == 0 || !safeEffectCounter(state.signalNext) {
		return nil, "unavailable"
	}
	if state.budget == nil {
		state.budget = &effectSignalBudget{}
	}
	if state.budget.signals >= WidgetSignalsPerRun {
		return nil, "limit"
	}
	state.budget.signals++
	current := state.signalNext
	state.signalNext++
	key := "signal:v1:" + sha256Hex(jsStringify([]any{state.origin.ID, state.path, current}))
	return &WidgetSignal{
		Origin:    cloneEffectOrigin(state.origin),
		Actor:     cloneEffectActor(state.actor),
		ActionKey: key,
	}, ""
}
