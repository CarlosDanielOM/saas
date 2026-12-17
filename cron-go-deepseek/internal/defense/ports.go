package defense

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"dimacron/internal/platform"
	"dimacron/internal/raids"
)

// Backend is the narrow persistence/cache/provider boundary used by the
// follow-defense rules. Platform wiring implements it with Redis, Mongo and
// Twitch; offline tests supply an in-memory fake.
type Backend interface {
	Settings(ctx context.Context, channelID, fallbackChannel string) (RuntimeSettings, error)
	ProjectState(ctx context.Context, channelID string, mutation raids.StateMutation) (raids.ProjectStateResult, error)
	CachedSettingsDisabled(ctx context.Context, channelID string) (bool, error)
	CachedState(ctx context.Context, channelID string) (*FollowDefenseState, error)

	SaveFollowPayload(ctx context.Context, follow FollowPayload) error
	GetFollowPayload(ctx context.Context, channelID, eventID string) (*FollowPayload, error)
	GetFollowPayloads(ctx context.Context, channelID string, eventIDs []string) ([]*FollowPayload, error)
	GetRaidMarker(ctx context.Context, channelID string) (*RaidMarker, error)
	GetBanCacheResult(ctx context.Context, channelID, eventID string) (*BanCacheResult, error)

	AddRecentFollow(ctx context.Context, channelID, eventID string, score int64) error
	TrimRecent(ctx context.Context, channelID string, cutoff int64) error
	AddTrackedFollow(ctx context.Context, channelID, eventID string, score int64) error
	AddRecentWindowToTracked(ctx context.Context, channelID string, windowStart, now int64) error
	TrackedEventIDs(ctx context.Context, channelID string, now int64) ([]string, error)
	CountRecent(ctx context.Context, channelID string, min, max int64) (int64, error)
	CountTracked(ctx context.Context, channelID string, min, max int64) (int64, error)
	ActiveChannels(ctx context.Context, now int64) ([]string, error)

	QueueDue(ctx context.Context, now int64, limit int) ([]string, error)
	QueueData(ctx context.Context, eventID string) (string, bool, error)
	QueueAck(ctx context.Context, eventID string) error
	QueueRemove(ctx context.Context, eventID string) error
	QueueRetry(ctx context.Context, eventID string, at int64) error

	Completed(ctx context.Context, channelID, eventID string) (bool, error)
	MarkCompleted(ctx context.Context, channelID, eventID string) error

	SuppressAnnouncement(ctx context.Context, channelID, eventID string) (bool, error)
	DueSummaries(ctx context.Context, now int64, limit int) ([]string, error)
	ClaimSummary(ctx context.Context, channelID, token string) (*StoredSummary, bool, error)
	FinalizeSummary(ctx context.Context, channelID, token, summaryID string, count int64, acked bool) error
	Preferences(ctx context.Context, channelID string) (SummaryPreferences, error)
	Outcomes(ctx context.Context, channelID string, startedAt, endedAt int64) (SummaryOutcome, error)
	SendChat(ctx context.Context, channelID, message string) (ChatResult, error)

	RecordRaidFollow(ctx context.Context, follow FollowPayload) (*RaidSession, error)
	FindRaidSession(ctx context.Context, channelID string, at int64) (*RaidSession, error)
	ApplyRaidSessionMarker(ctx context.Context, marker RaidMarker) error

	FindAttackLog(ctx context.Context, id bson.ObjectID) (*AttackLog, error)
	CreateAttackLog(ctx context.Context, id bson.ObjectID, log *AttackLog) (*AttackLog, error)
	UpdateHateRaidSource(ctx context.Context, logID bson.ObjectID, log *AttackLog) error

	UserExists(ctx context.Context, channelID string) (bool, error)
}

// ActionQueue is the follow-defense action queue consumed by detection. The
// action worker owns its Mongo documents and executor; detection only hands it
// idempotent commands and reads cancellation/outcome receipts.
type ActionQueue interface {
	EnqueueFollowDefenseBan(ctx context.Context, follow FollowPayload, reason string) error
	EnqueueFollowDefenseBans(ctx context.Context, follows []FollowPayload, reason string, authorizedAt *int64) error
	EnqueueFollowDefenseAnnouncement(ctx context.Context, channelID, eventID, mode, message string, authorizedAt int64) error
	FollowDefenseCancelledThrough(ctx context.Context, channelID string) (int64, error)
	GetDurableFollowDefenseBanResult(ctx context.Context, channelID, eventID string) (*ActionBanResult, error)
	RefreshFollowDefenseLogActions(ctx context.Context, channelID string, eventIDs []string) error
}

// BaselineProvider reads (and lazily schedules) the dynamic defense baseline.
// A nil threshold is valid and means a manual attack is required.
type BaselineProvider interface {
	DefenseAttackThreshold(ctx context.Context, channelID string) (*float64, error)
}

// StoreDependencies bundles the shared platform clients a production backend
// needs. The action queue and baseline provider are supplied by their owners.
type StoreDependencies struct {
	Env      *platform.Env
	Database *mongo.Database
	Actions  ActionQueue
	Baseline BaselineProvider
	// FollowDataTTLSeconds is FOLLOW_DEFENSE_FOLLOW_DATA_TTL_SECONDS (default 24h, min 1h).
	FollowDataTTLSeconds int64
}
