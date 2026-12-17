package ast

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"
)

// WidgetSignalsPerRun bounds widget signals of one run and its references.
const WidgetSignalsPerRun = 5

// Effect origin kinds accepted from verified ingress.
const (
	OriginChatCommand = "chat-command"
	OriginTwitchEvent = "twitch-event"
)

// EffectOrigin identifies the verified event an effect descends from.
type EffectOrigin struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	OccurredAt string `json:"occurredAt"`
	SessionID  string `json:"sessionId,omitempty"`
}

// EffectBadge is a sanitized chat badge.
type EffectBadge struct {
	SetID string `json:"set_id"`
	ID    string `json:"id"`
	Info  string `json:"info"`
}

// EffectChat is the verified chat line of a chat-command origin.
type EffectChat struct {
	Login   string        `json:"login"`
	Message string        `json:"message"`
	Badges  []EffectBadge `json:"badges"`
}

// EffectActor is who caused the effect.
type EffectActor struct {
	UserID      string      `json:"userId"`
	DisplayName string      `json:"displayName"`
	Chat        *EffectChat `json:"chat,omitempty"`
}

// EffectInput is what verified Twitch ingress (or the gated durable event
// consumer) supplies. Chat badges arrive raw and are sanitized.
type EffectInput struct {
	ChannelID string
	Origin    EffectOrigin
	Actor     EffectActor
}

// EffectAction is a reserved, de-duplicable action from verified provenance.
type EffectAction struct {
	Origin    EffectOrigin
	Actor     EffectActor
	ActionKey string
	// EventsubConfig is set on goal contributions from EventSub config.
	EventsubConfig bool
}

// ErrEffectNotSerializable: an Effect is live authority, never data.
var ErrEffectNotSerializable = errors.New("ast: Effect is not serializable")

type effectBudget struct {
	mu      sync.Mutex
	signals int
}

// Effect is opaque provenance for live side effects (pets, goals, widget
// signals). It is created only from verified ingress, scoped by stored
// configuration IDs and forked per reference. It refuses to serialize.
type Effect struct {
	mu         sync.Mutex
	channelID  string
	origin     EffectOrigin
	actor      EffectActor
	path       []string
	next       int
	goalNext   int
	signalNext int
	budget     *effectBudget
}

// MarshalJSON refuses: never put an Effect in event data or snapshots.
func (e *Effect) MarshalJSON() ([]byte, error) { return nil, ErrEffectNotSerializable }

func validChannelID(id string) bool { return len(id) >= 1 && len(id) <= 30 && allDigits(id) }

func validOccurredAt(s string) bool {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.000Z07:00", "2006-01-02T15:04Z07:00", "2006-01-02"} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

// NewTwitchEffect validates verified ingress data; nil when invalid.
func NewTwitchEffect(in EffectInput) *Effect {
	if !validChannelID(in.ChannelID) ||
		Trim(in.Origin.ID) == "" || runeLen(in.Origin.ID) > 200 ||
		!validOccurredAt(in.Origin.OccurredAt) ||
		(in.Origin.Kind != OriginChatCommand && in.Origin.Kind != OriginTwitchEvent) ||
		Trim(in.Actor.UserID) == "" || runeLen(in.Actor.UserID) > 100 ||
		runeLen(in.Actor.DisplayName) > 100 {
		return nil
	}
	actor := EffectActor{UserID: in.Actor.UserID, DisplayName: in.Actor.DisplayName}
	if chat := in.Actor.Chat; in.Origin.Kind == OriginChatCommand && chat != nil &&
		isLogin(chat.Login, 1, 25) && chat.Message != "" && runeLen(chat.Message) <= 2000 && len(chat.Badges) <= 50 {
		safe := &EffectChat{Login: chat.Login, Message: chat.Message, Badges: make([]EffectBadge, len(chat.Badges))}
		for i, b := range chat.Badges {
			safe.Badges[i] = EffectBadge{SetID: clipRunes(b.SetID, 80), ID: clipRunes(b.ID, 80), Info: clipRunes(b.Info, 80)}
		}
		actor.Chat = safe
	}
	origin := in.Origin
	return &Effect{channelID: in.ChannelID, origin: origin, actor: actor, path: []string{}, budget: &effectBudget{}}
}

func (e *Effect) derive(path []string) *Effect {
	return &Effect{channelID: e.channelID, origin: e.origin, actor: e.actor, path: path, budget: e.budget}
}

// Scope adds a stored configuration ID (command or EventSub config, never
// a tag argument) to the path; nil when the channel differs.
func (e *Effect) Scope(channelID, configID string) *Effect {
	if e == nil || e.channelID != channelID || configID == "" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.derive(append(append([]string(nil), e.path...), configID))
}

// Fork reserves a branch for a deferred reference; nil when unscoped.
func (e *Effect) Fork() *Effect {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.path) == 0 {
		return nil
	}
	branch := "reference:" + FormatNumber(float64(e.next))
	e.next++
	return e.derive(append(append([]string(nil), e.path...), branch))
}

func hashKey(prefix string, parts ...Value) string {
	sum := sha256.Sum256([]byte(StringifyJSON(parts)))
	return prefix + hex.EncodeToString(sum[:])
}

func copyActor(a EffectActor) EffectActor {
	out := EffectActor{UserID: a.UserID, DisplayName: a.DisplayName}
	if a.Chat != nil {
		out.Chat = &EffectChat{Login: a.Chat.Login, Message: a.Chat.Message, Badges: append([]EffectBadge(nil), a.Chat.Badges...)}
	}
	return out
}

func (e *Effect) usable(channelID string) bool {
	return e != nil && e.channelID == channelID && len(e.path) > 0
}

// NextPetAction reserves the next pet action key.
func (e *Effect) NextPetAction(channelID string) (EffectAction, bool) {
	if e == nil {
		return EffectAction{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.usable(channelID) {
		return EffectAction{}, false
	}
	key := hashKey("pet:v1:", e.path, float64(e.next))
	e.next++
	return EffectAction{Origin: e.origin, Actor: copyActor(e.actor), ActionKey: key}, true
}

// NextGoalContribution reserves a goal key without touching the pet counter.
func (e *Effect) NextGoalContribution(channelID string) (EffectAction, bool) {
	if e == nil {
		return EffectAction{}, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.usable(channelID) {
		return EffectAction{}, false
	}
	key := hashKey("goal:v1:", e.path, float64(e.goalNext))
	e.goalNext++
	return EffectAction{Origin: e.origin, Actor: copyActor(e.actor), ActionKey: key,
		EventsubConfig: strings.HasPrefix(e.path[0], "eventsub:")}, true
}

// NextWidgetSignal reserves a widget signal key. limit is true once the run
// (references included) used WidgetSignalsPerRun signals.
func (e *Effect) NextWidgetSignal(channelID string) (action EffectAction, ok bool, limit bool) {
	if e == nil {
		return EffectAction{}, false, false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.usable(channelID) {
		return EffectAction{}, false, false
	}
	e.budget.mu.Lock()
	defer e.budget.mu.Unlock()
	if e.budget.signals >= WidgetSignalsPerRun {
		return EffectAction{}, false, true
	}
	e.budget.signals++
	key := hashKey("signal:v1:", e.origin.ID, e.path, float64(e.signalNext))
	e.signalNext++
	return EffectAction{Origin: e.origin, Actor: copyActor(e.actor), ActionKey: key}, true, false
}

// ChannelID returns the channel the effect belongs to ("" for nil).
func (e *Effect) ChannelID() string {
	if e == nil {
		return ""
	}
	return e.channelID
}
