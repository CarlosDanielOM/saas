// Package raids holds the shared Raid Analytics projection and Raid Session
// business logic ported from dimabot/src/utils/raid_analytics.ts and
// dimabot/src/utils/raid_sessions.ts, plus the narrow follow-defense helpers
// those modules transitively use.
package raids

import (
	"errors"
	"fmt"
	"time"

	"dimacron/internal/collections"
)

const (
	DayMs          int64   = 86400000
	WindowMs       int64   = 300000
	LeaseMs        int64   = 60000
	RepairMs       int64   = 15 * 60000
	MaxMetric      float64 = 1e15
	QuietMs        int64   = 5 * 60 * 1000
	SessionBatch           = 200
	RetentionHours         = 72
)

const (
	HistoryCollection     = collections.RaidAnalyticsHistories
	SummaryCollection     = collections.RaidAnalyticsSummaries
	SessionCollection     = collections.RaidSessions
	FollowerCollection    = collections.RaidFollowers
	RequestCollection     = collections.RaidModerationRequests
	UsersCollection       = "users"
	SettingsCollection    = "follow_defense_settings"
	ActionCollection      = collections.FollowDefenseActions
	ControlCollection     = collections.FollowDefenseControls
	DomainEventCollection = collections.DomainEvents
)

// InvalidProjectionError preserves the baseline error text for malformed
// projection documents.
type InvalidProjectionError struct {
	Message string
}

func (e *InvalidProjectionError) Error() string { return e.Message }

func invalidProjection() error {
	return &InvalidProjectionError{Message: "Invalid raid analytics projection data"}
}

// RaidProjectionError carries the phases that ran and the claim count with the
// underlying failure, matching the baseline RaidProjectionError.
type RaidProjectionError struct {
	Cause     error
	Durations map[string]float64
	Channels  int
}

func (e *RaidProjectionError) Error() string { return "Raid analytics projection failed" }
func (e *RaidProjectionError) Unwrap() error { return e.Cause }
func (e *RaidProjectionError) Phases() map[string]float64 {
	return e.Durations
}
func (e *RaidProjectionError) PhaseDurations() map[string]float64 {
	return e.Durations
}
func (e *RaidProjectionError) ClaimedChannels() int { return e.Channels }

// HTTPError mirrors the status-bearing errors the raid session API actions
// throw for callers to translate into HTTP responses.
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string   { return e.Message }
func (e *HTTPError) StatusCode() int { return e.Status }
func (e *HTTPError) HTTPStatus() int { return e.Status }

// RefreshState is the persisted rustRefresh metadata (version 1).
type RefreshState struct {
	Version          int
	Fingerprint      string
	NextSourceAt     *time.Time
	NextRepairAt     *time.Time
	NextOpenAt       *time.Time
	DirtyAt          *time.Time
	HasFollowWindows bool
}

// ProjectionResult is the result of one claimed projection pass.
type ProjectionResult struct {
	Channels  int
	Published int
	Phases    map[string]float64
}

// SummaryState is the parsed raid_analytics_summary document returned by a
// claim.
type SummaryState struct {
	ID             string
	DirtyAt        *time.Time
	NextRefreshAt  *time.Time
	LeaseUntil     *time.Time
	Owner          string
	Payload        map[string]any
	PayloadPresent bool
	Error          bool
	ErrorPresent   bool
	RustPending    bool
	RustRefresh    *RefreshState
	RustRefreshRaw map[string]any
}

// FollowDueRow is one incoming history row awaiting follow-window repair.
type FollowDueRow struct {
	ID                string
	OccurredAt        time.Time
	FollowsAfter      *float64
	FollowsComputedAt *time.Time
	FollowWindowEnd   *time.Time
}

// FollowUpdate is one history update produced by refreshFollowCounts.
type FollowUpdate struct {
	ID     string
	Values map[string]any
}

// FollowWindowResult mirrors raidFollowWindow's Date pair.
type FollowWindowResult struct {
	End      time.Time
	Computed time.Time
}

// FollowValuesResult mirrors raidFollowValues.
type FollowValuesResult struct {
	Values  map[string]any
	Changed bool
}

// BacklogHealth is the admin health probe result.
type BacklogHealth struct {
	DueChannels    int64
	OldestDueAgeMs *int64
}

// RaidMarker is the follow-defense durable raid marker frame.
type RaidMarker struct {
	ChannelID          string `bson:"channelID" json:"channelID"`
	ChannelLogin       string `bson:"channelLogin" json:"channelLogin"`
	ChannelName        string `bson:"channelName" json:"channelName"`
	RaiderChannelID    string `bson:"raiderChannelID" json:"raiderChannelID"`
	RaiderChannelLogin string `bson:"raiderChannelLogin" json:"raiderChannelLogin"`
	RaiderChannelName  string `bson:"raiderChannelName" json:"raiderChannelName"`
	RaidViewers        int64  `bson:"raidViewers" json:"raidViewers"`
	CreatedAt          int64  `bson:"createdAt" json:"createdAt"`
	ExpiresAt          int64  `bson:"expiresAt" json:"expiresAt"`
	EventID            string `bson:"eventID,omitempty" json:"eventID,omitempty"`
}

// RaidFollow is the follow frame shared with raid session recording.
type RaidFollow struct {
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

// FollowDefenseState is the cached follow-defense state document. Optional
// fields use omitempty so the Lua projection sees absent keys like the TS
// JSON.stringify frames.
type FollowDefenseState struct {
	Mode                 string `json:"mode"`
	ChannelID            string `json:"channelID"`
	ChannelLogin         string `json:"channelLogin"`
	ChannelName          string `json:"channelName"`
	ModeStartedAt        int64  `json:"modeStartedAt"`
	BurstStartedAt       int64  `json:"burstStartedAt"`
	ExpiresAt            int64  `json:"expiresAt"`
	TriggeredBy          string `json:"triggeredBy"`
	LastTransitionReason string `json:"lastTransitionReason"`
	LastUpdatedAt        int64  `json:"lastUpdatedAt"`
	TriggerEventID       string `json:"triggerEventID,omitempty"`
	Version              string `json:"version,omitempty"`
	ManualEventID        string `json:"manualEventID,omitempty"`
	RaidSessionID        string `json:"raidSessionID,omitempty"`
	RaidStartedAt        *int64 `json:"raidStartedAt,omitempty"`
	RaidRequestID        string `json:"raidRequestID,omitempty"`
}

// StateMutation is the input to ProjectFollowDefenseState.
type StateMutation struct {
	Type                string
	State               *FollowDefenseState
	Token               string
	ModerationExpiresAt int64
	PreserveExpiry      bool
}

// RaidSession is the raid_session document shape needed by the shared logic.
type RaidSession struct {
	ID              string
	ChannelID       string
	EventID         string
	RaiderID        string
	RaiderLogin     string
	RaiderName      string
	Viewers         float64
	StartedAt       time.Time
	EndedAt         *time.Time
	CaptureUntil    time.Time
	RetentionHours  float64
	ExpiresAt       time.Time
	PurgeAt         time.Time
	BackfillUntil   time.Time
	BackfillCursor  string
	BackfillDone    bool
	ManualRequestID string
}

// RaidFollower is the raid_follower document shape.
type RaidFollower struct {
	ID                 string
	ChannelID          string
	SessionID          string
	EventID            string
	UserID             string
	Login              string
	Name               string
	FollowedAt         time.Time
	RecordedAt         time.Time
	QueuedRequestIDs   []string
	EligibleRequestIDs []string
	PurgeAt            time.Time
}

// RaidRequest is the raid_moderation_request document shape.
type RaidRequest struct {
	ID                   string
	ChannelID            string
	SessionID            string
	ActorID              string
	UserID               string
	Origin               string
	IncludeFuture        bool
	IncludeFuturePresent bool
	RequestedAt          time.Time
	ExpiresAt            time.Time
	PurgeAt              time.Time
	Status               string
	LockedUntil          *time.Time
	LeaseToken           string
	NextAttemptAt        *time.Time
}

// RaidAccess is the plan-derived permission result for Raid History.
type RaidAccess struct {
	PlanTier         string
	CanBanSession    bool
	CanBanIndividual bool
}

// TickResult is one raid_sessions tick result.
type TickResult struct {
	Events int
	Ready  bool
}

// ReportError converts a failure into a human-readable string for logs.
func ReportError(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%v", err)
}

var ErrProjectionLeaseLost = errors.New("Raid analytics lease lost")
