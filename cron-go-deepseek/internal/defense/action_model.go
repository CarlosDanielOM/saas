package defense

import (
	"time"

	"dimacron/internal/collections"
)

// Follow-defense action constants ported from
// dimabot/src/utils/follow_defense_actions.ts and the Mongoose schemas.
const (
	ActionHorizonMs     int64   = 60 * 60_000
	ActionLeaseMs       int64   = 60_000
	ActionDefaultRate   float64 = 5
	ActionMaxRate       float64 = 10
	ActionBudgetReserve float64 = 20
	ActionExecutorID            = "@executor"
	ActionBotAccountID          = "698614112"

	ActionCollection             = collections.FollowDefenseActions
	ActionControlCollection      = collections.FollowDefenseControls
	ActionSettingsCollection     = "follow_defense_settings"
	ActionAttackLogCollection    = "follow_attack_logs"
	ActionRaidSessionCollection  = collections.RaidSessions
	ActionRaidFollowerCollection = collections.RaidFollowers
	ActionRaidRequestCollection  = collections.RaidModerationRequests

	ActionStatusPending    = "pending"
	ActionStatusProcessing = "processing"
	ActionStatusSucceeded  = "succeeded"
	ActionStatusFailed     = "failed"
	ActionStatusCancelled  = "cancelled"
	ActionStatusExpired    = "expired"

	ActionKindBan          = "ban"
	ActionKindAnnouncement = "announcement"

	ActionAuthorizationAutomatic = "automatic"
	ActionAuthorizationManual    = "manual"
)

// ActionEpoch is the fixed schema default Date(0). It is returned as a fresh
// UTC value so callers cannot mutate a shared time.Location/instant.
func ActionEpoch() time.Time { return time.UnixMilli(0).UTC() }

// ActionFollowPayload mirrors FollowDefenseFollowPayload from
// dimabot/src/utils/follow_defense_queue.ts. FollowedAt stays the ISO string
// carried by the cache/queue payload and is parsed at the same boundaries as
// new Date(followedAt).getTime() in the baseline.
type ActionFollowPayload struct {
	EventID             string `json:"eventID"`
	ChannelID           string `json:"channelID"`
	ChannelLogin        string `json:"channelLogin"`
	ChannelName         string `json:"channelName"`
	FollowerID          string `json:"followerID"`
	FollowerLogin       string `json:"followerLogin"`
	FollowerName        string `json:"followerName"`
	FollowedAt          string `json:"followedAt"`
	ReceivedAt          int64  `json:"receivedAt"`
	ModerationExpiresAt *int64 `json:"moderationExpiresAt,omitempty"`
}

// ActionRaidFollower is the raid_followers document shape used by admission.
type ActionRaidFollower struct {
	ID         string
	ChannelID  string
	SessionID  string
	EventID    string
	UserID     string
	FollowedAt time.Time
}

// ActionRaidRequest is the raid_moderation_requests document shape used by
// admission.
type ActionRaidRequest struct {
	ID          string
	ChannelID   string
	SessionID   string
	RequestedAt time.Time
	ExpiresAt   time.Time
}

// ActionBanResponse mirrors BanResponse from ban.moderation.ts. Optional
// pointer values distinguish absent headers/paces from zero.
type ActionBanResponse struct {
	Error              bool
	Message            string
	Status             int
	Type               string
	RateLimitRemaining *float64
	RateLimitResetAt   *float64
	RetryAfterMs       *float64
}

// ActionOutcome is the computed durable action outcome.
type ActionOutcome struct {
	Status       string
	Failures     int
	GlobalPause  float64
	RetryAt      float64
	ChannelPause float64
}

// ActionPacingState is the persisted pacing state on a control document.
type ActionPacingState struct {
	RatePerSecond float64
	SuccessStreak int
}

// ActionPacingResult is the next pacing state and interval.
type ActionPacingResult struct {
	RatePerSecond float64
	SuccessStreak int
	IntervalMs    float64
}

// ActionDocument is the follow_defense_actions document used by the executor.
type ActionDocument struct {
	ID             string
	ChannelID      string
	EventID        string
	Kind           string
	FollowerID     string
	Authorization  string
	RaidSessionID  string
	RaidFollowerID string
	RaidRequestID  string
	Reason         string
	Message        string
	Mode           string
	AuthorizedAt   time.Time
	FollowedAt     *time.Time
	Status         string
	NextAttemptAt  time.Time
	LockedUntil    time.Time
	LeaseToken     string
	Attempts       int
	Failures       int
	LastStatus     int
	LastMessage    string
	CompletedAt    *time.Time
	ExpiresAt      time.Time
	PurgeAt        time.Time
	AuditPending   bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ActionSettings holds only the moderation policy fields read by the action
// executor. Pointer values preserve an absent field distinct from false.
type ActionSettings struct {
	Enabled               *bool
	ProtectionModeEnabled *bool
	AttackModeEnabled     *bool
}

// ActionBanResult mirrors getDurableFollowDefenseBanResult's non-null object.
type ActionBanResult struct {
	Banned  bool
	Status  int
	Message string
}

// ActionModerationOutcome is the result of one claimed action execution.
type ActionModerationOutcome struct {
	Status      string
	Failures    int
	NextAttempt time.Time
	CompletedAt *time.Time
	LastStatus  int
	LastMessage string
	Audit       bool
}
