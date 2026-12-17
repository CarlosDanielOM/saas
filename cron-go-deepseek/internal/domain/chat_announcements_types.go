package domain

import "context"

// ChatStreamerState is the channel account snapshot read before chat
// announcements and account-health notifications. The string flags preserve
// the cached Twitch account representation ('true'/'false' strings).
type ChatStreamerState struct {
	ChatEnabled         string
	Actived             string
	HasPermissions      string
	RefreshToken        string
	UpToDatePermissions string
}

// ChatEventsubConfig is the resolved EventSub configuration for one original
// Twitch event type. HasCheerTiers distinguishes an absent cheerTiers field
// (which falls back to the canonical bits EventSub document) from an explicit
// empty array.
type ChatEventsubConfig struct {
	ID                 string
	Enabled            bool
	Message            string
	Type               string
	CheerTiers         any
	HasCheerTiers      bool
	TodayFollows       bool
	WatchStreakEnabled *bool
	ModiversaryMessage string
	ModiversaryEnabled *bool
	Document           map[string]any
}

// ChatBitsChat is one shared Bits rule's chat action.
type ChatBitsChat struct {
	Mode    string
	Message string
}

// ChatBitsRule is one shared Bits rule as stored in bits_rules. Max is nil for
// an open-ended "or more" range.
type ChatBitsRule struct {
	ID      string
	Name    string
	Enabled bool
	Min     int64
	Max     *int64
	Chat    ChatBitsChat
	Alert   bool
}

// ChatEffectProvenance carries the verified Twitch ingress identity that the
// concrete dependency mints into opaque AST effect authority. The domain
// handler only fills it for durable twitch-eventsub events.
type ChatEffectProvenance struct {
	ChannelID        string
	OriginKind       string
	OriginID         string
	OccurredAt       string
	ActorUserID      string
	ActorDisplayName string
	ScopeID          string
}

// ChatSendMessageContext mirrors send_message.chat.ts SendMessageContext for
// the fields chat announcements use.
type ChatSendMessageContext struct {
	ChannelID        string
	Effect           *ChatEffectProvenance
	EventData        map[string]any
	EventsubData     map[string]any
	Argument         *string
	LiteralArguments bool
	Variables        map[string]string
	UserPlan         string
	UserLevel        *int
	ExtraContext     map[string]any
	ScopeType        string
	ScopeName        string
	ScopeAliases     []string
	Count            int
}

// ChatSendResult mirrors the sendTwitchChatMessage result fields consumed by
// announcements and account-health checks. Sent is the count of outer and
// reference messages Twitch actually accepted.
type ChatSendResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Reason  string
	Sent    int
}

// ChatAlertDecision is the outcome recorded for one announcement decision.
// HasError distinguishes an absent error property from one whose JS errorText
// produced null (nil ErrorText).
type ChatAlertDecision struct {
	Outcome   string
	Reason    string
	HasError  bool
	ErrorText *string
}

// ChatAlert is one alert activity row input for an announcement outcome.
type ChatAlert struct {
	Type      string
	ChannelID string
	Payload   map[string]any
	Ref       string
	Data      map[string]any
	Decision  ChatAlertDecision
}

// ChatAnnouncementsDeps is the bounded dependency surface for the
// chat-announcements-v1 and account-health-notifications-v1 consumers.
// Implementations own persistence, cache and provider effects; the domain
// package never imports feature packages or platform clients.
type ChatAnnouncementsDeps interface {
	GetStreamer(ctx context.Context, channelID string) (*ChatStreamerState, error)
	GetEventsubConfig(ctx context.Context, channelID, originalEventType string) (*ChatEventsubConfig, error)
	GetBitsRules(ctx context.Context, channelID string, config ChatEventsubConfig) ([]ChatBitsRule, error)
	ShouldSkipLegacyBits(ctx context.Context, event Envelope, originalEventType string) (bool, error)
	IncrementFollowCount(ctx context.Context, channelID, eventKey string) (int64, error)
	ShouldSuppressFollowAlerts(ctx context.Context, channelID, eventID string) (bool, error)
	SendMessage(ctx context.Context, channelID, message string, context *ChatSendMessageContext) (ChatSendResult, error)
	HasCommands(ctx context.Context, channelID string) (bool, error)
	GetLanguage(ctx context.Context, channelID string) (string, error)
	HasNewerLifecycleEvent(ctx context.Context, event Envelope) (bool, error)
	RecordAlert(ctx context.Context, alert ChatAlert) error
}
