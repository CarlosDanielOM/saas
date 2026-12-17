// Package defense holds the shared follow-defense detection, state projection
// and acknowledgement logic ported from dimabot/src/utils/follow_defense*.ts.
// The follow-defense job, domain-event handlers and API-facing workers share
// these types and rules; persistence stays behind narrow injected interfaces.
package defense

import (
	"encoding/json"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/raids"
)

// FollowPayload mirrors FollowDefenseFollowPayload from follow_defense_queue.ts.
type FollowPayload = ActionFollowPayload

func followPayloadToRaidFollow(p FollowPayload) raids.RaidFollow {
	return raids.RaidFollow{
		EventID:             p.EventID,
		ChannelID:           p.ChannelID,
		ChannelLogin:        p.ChannelLogin,
		ChannelName:         p.ChannelName,
		FollowerID:          p.FollowerID,
		FollowerLogin:       p.FollowerLogin,
		FollowerName:        p.FollowerName,
		FollowedAt:          p.FollowedAt,
		ReceivedAt:          p.ReceivedAt,
		ModerationExpiresAt: p.ModerationExpiresAt,
	}
}

// ManualAttackPayload mirrors FollowDefenseManualAttackPayload.
type ManualAttackPayload struct {
	EventID      string `json:"eventID"`
	ChannelID    string `json:"channelID"`
	ChannelLogin string `json:"channelLogin"`
	ChannelName  string `json:"channelName"`
	TriggeredBy  string `json:"triggeredBy"`
	TriggeredAt  int64  `json:"triggeredAt"`
}

// QueueEvent is the JSON envelope written to twitch:follow-defense:queue:data:<eventID>.
type QueueEvent struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// FollowDefenseState is the cached mode document projected by the Lua state machine.
type FollowDefenseState = raids.FollowDefenseState

// RaidMarker is the shared follow-defense raid marker frame.
type RaidMarker = raids.RaidMarker

// RaidSession is the raid_session row used by detection and the attack log.
type RaidSession = raids.RaidSession

// StateMutation and ProjectStateResult mirror the shared projection call.
type StateMutation = raids.StateMutation
type ProjectStateResult = raids.ProjectStateResult

// BanCacheResult is the cached or durable per-follow moderation result used by
// attack logs. Optional fields preserve absence versus a zero status/message.
type BanCacheResult struct {
	Banned  bool    `json:"banned"`
	Status  *int    `json:"status,omitempty"`
	Message *string `json:"message,omitempty"`
}

// AttackTrackedFollow mirrors IFollowAttackTrackedFollow.
type AttackTrackedFollow struct {
	EventID       string    `bson:"eventID"`
	FollowerID    string    `bson:"followerID"`
	FollowerLogin string    `bson:"followerLogin"`
	FollowerName  string    `bson:"followerName"`
	FollowedAt    time.Time `bson:"followedAt"`
	Banned        bool      `bson:"banned"`
	BanStatus     *int      `bson:"banStatus,omitempty"`
	BanMessage    *string   `bson:"banMessage,omitempty"`
}

// AttackRaidInfo mirrors IFollowAttackRaidInfo.
type AttackRaidInfo struct {
	RaiderChannelID    string `bson:"raiderChannelID"`
	RaiderChannelLogin string `bson:"raiderChannelLogin"`
	RaiderChannelName  string `bson:"raiderChannelName"`
	RaidViewers        int64  `bson:"raidViewers"`
}

// AttackLog mirrors IFollowAttackLog.
type AttackLog struct {
	ID                 bson.ObjectID
	TargetChannelID    string
	TargetChannelLogin string
	TargetChannelName  string
	ModeTriggered      string
	TriggeredBy        string
	TotalFollows       int64
	Velocity           float64
	DurationSeconds    int64
	IsRaid             bool
	RaidInfo           *AttackRaidInfo
	TrackedFollows     []AttackTrackedFollow
	IsHateRaid         bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// SummaryPreferences is the channel chat preference snapshot read before a
// summary claim.
type SummaryPreferences struct {
	Enabled  bool
	Language string
}

// SummaryOutcome counts confirmed bans and still-queued ban actions.
type SummaryOutcome struct {
	Banned  int64
	Pending int64
}

// ChatResult is the error flag returned by the summary's chat delivery path.
type ChatResult struct {
	Error bool
}

// StoredSummary is the per-channel aggregate stored at follow-defense:summary.
type StoredSummary struct {
	ID        string `json:"id"`
	Count     int64  `json:"count"`
	NotBefore int64  `json:"notBefore"`
	StartedAt *int64 `json:"startedAt,omitempty"`
	LastAt    *int64 `json:"lastAt,omitempty"`
	Attack    bool   `json:"attack,omitempty"`
}

// FollowDefenseLanguage is en or es.
type FollowDefenseLanguage string

const (
	LanguageEnglish FollowDefenseLanguage = "en"
	LanguageSpanish FollowDefenseLanguage = "es"
)

func languageOf(value string) FollowDefenseLanguage {
	if value == string(LanguageSpanish) {
		return LanguageSpanish
	}
	return LanguageEnglish
}
