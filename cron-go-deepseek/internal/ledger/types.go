// Package ledger holds the reusable follow ledger sync state machine, Helix
// page client, Mongo store, and cron queue helpers ported from
// dimabot/src/utils/follow_ledger.ts, follow_ledger_queue.ts and
// schemas/follow_relationship_ledger.schema.ts.
package ledger

import (
	"context"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	// UsersCollection is the Mongoose users collection.
	UsersCollection = "users"
	// FollowersCollection is the Mongoose pluralized follow_relationship_ledgers
	// collection.
	FollowersCollection = "follow_relationship_ledgers"

	// DefaultBatchSize mirrors DEFAULT_BATCH_SIZE.
	DefaultBatchSize int64 = 250

	// JobName mirrors FOLLOW_LEDGER_JOB_NAME.
	JobName = "follow-ledger-sync"
	// QueueDedupePrefix mirrors FOLLOW_LEDGER_QUEUE_DEDUPE_PREFIX.
	QueueDedupePrefix = "follow-ledger-sync"

	// DefaultQueueDedupeSeconds mirrors FOLLOW_LEDGER_QUEUE_DEDUPE_SECONDS default.
	DefaultQueueDedupeSeconds int64 = 900
	// MinQueueDedupeSeconds is the Math.max(60, ...) floor for queue dedupe.
	MinQueueDedupeSeconds int64 = 60

	incomingEndedReason = "missing_in_followers_scan"
	outgoingEndedReason = "missing_in_following_scan"
)

const (
	msgStreamerNotFound   = "[⚠️] Streamer not found for ID: %s [/⚠️]"
	msgStreamerPermission = "[⚠️] Streamer does not have valid permissions to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]"
	msgStreamerToken      = "[⚠️] Streamer does not have valid permissions token to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]"
	msgFollowersPageDone  = "Followers page fetched"
	msgFollowedPageDone   = "Followed page fetched"
	msgIncomingScanDone   = "Incoming followers scan completed"
	msgOutgoingScanDone   = "Outgoing followed scan completed"
	msgSyncCompleted      = "Follow ledger sync completed"
	msgInvalidChannelID   = "Invalid channel ID"
)

// SyncStats mirrors the counters accumulated by follow_ledger.ts.
type SyncStats struct {
	TotalFromApi  int64 `json:"totalFromApi"`
	Requests      int64 `json:"requests"`
	Pages         int64 `json:"pages"`
	ActiveUpserts int64 `json:"activeUpserts"`
	EndedCount    int64 `json:"endedCount"`
}

func emptyStats() SyncStats {
	return SyncStats{}
}

func mergeStats(items ...SyncStats) SyncStats {
	var out SyncStats
	for _, item := range items {
		out.TotalFromApi += item.TotalFromApi
		out.Requests += item.Requests
		out.Pages += item.Pages
		out.ActiveUpserts += item.ActiveUpserts
		out.EndedCount += item.EndedCount
	}
	return out
}

// SyncOptions mirrors FollowLedgerSyncOptions.
type SyncOptions struct {
	WriteBatchSize         int64
	BeforeRequest          func(context.Context) error
	BeforeFollowersRequest func(context.Context) error
	BeforeFollowingRequest func(context.Context) error
}

// SyncResult mirrors FollowLedgerSyncResult.
type SyncResult struct {
	Error         bool   `json:"error"`
	Message       string `json:"message"`
	ChannelID     string `json:"channelID"`
	TotalFromApi  int64  `json:"totalFromApi"`
	Requests      int64  `json:"requests"`
	Pages         int64  `json:"pages"`
	ActiveUpserts int64  `json:"activeUpserts"`
	EndedCount    int64  `json:"endedCount"`
}

func resultFromStats(err bool, message, channelID string, stats SyncStats) SyncResult {
	return SyncResult{
		Error:         err,
		Message:       message,
		ChannelID:     channelID,
		TotalFromApi:  stats.TotalFromApi,
		Requests:      stats.Requests,
		Pages:         stats.Pages,
		ActiveUpserts: stats.ActiveUpserts,
		EndedCount:    stats.EndedCount,
	}
}

// Fields returns the camelCase object logged by the worker as syncResult.
func (r SyncResult) Fields() map[string]any {
	return map[string]any{
		"error":         r.Error,
		"message":       r.Message,
		"channelID":     r.ChannelID,
		"totalFromApi":  r.TotalFromApi,
		"requests":      r.Requests,
		"pages":         r.Pages,
		"activeUpserts": r.ActiveUpserts,
		"endedCount":    r.EndedCount,
	}
}

// FollowerItem mirrors HelixFollowerItem (raw JSON values kept for safe reads).
type FollowerItem = bson.M

// FollowedItem mirrors HelixFollowedItem.
type FollowedItem = bson.M

// FollowersPage mirrors HelixFollowersPageResponse.
type FollowersPage struct {
	Error      bool
	Message    string
	Status     int
	Followers  []FollowerItem
	Total      int64
	NextCursor string
}

// FollowedPage mirrors HelixFollowedPageResponse.
type FollowedPage struct {
	Error      bool
	Message    string
	Status     int
	Followed   []FollowedItem
	Total      int64
	NextCursor string
}

// Streamer is the account data the sync state machine reads before scanning.
type Streamer struct {
	Exists           bool
	Login            string
	HasPermissions   bool
	TokenUnavailable bool
}

// UpdateOp is one Mongo updateOne bulk operation.
type UpdateOp struct {
	Filter bson.M
	Update bson.M
	Upsert bool
}

// LedgerRow is one projected active ledger row for ending or reconciliation.
type LedgerRow struct {
	ID         any
	FollowerID string
	FollowedID string
	Mutual     bool
}

// SyncStore is the persistence boundary used by the sync state machine. The
// production implementation is MongoStore; unit tests supply an in-memory fake.
type SyncStore interface {
	ResolveStreamer(ctx context.Context, channelID string) (Streamer, error)
	ListSyncChannelIDs(ctx context.Context) ([]string, error)
	FindReverseActivesIncoming(ctx context.Context, channelID string, followerIDs []string) ([]string, error)
	FindReverseActivesOutgoing(ctx context.Context, channelID string, followedIDs []string) ([]string, error)
	BulkWrite(ctx context.Context, ops []UpdateOp) error
	UpdateMany(ctx context.Context, filter, update bson.M) error
	FindActiveIncomingRows(ctx context.Context, channelID string) ([]LedgerRow, error)
	FindActiveOutgoingRows(ctx context.Context, channelID string) ([]LedgerRow, error)
	FindActiveOutgoingFollowedIDs(ctx context.Context, channelID string) ([]string, error)
	FindActiveIncomingFollowerIDs(ctx context.Context, channelID string) ([]string, error)
}

// Fetcher fetches one Helix page. Implementations catch provider and decode
// failures into page errors, matching fetchFollowersPage/fetchFollowedPage.
type Fetcher interface {
	FetchFollowersPage(ctx context.Context, channelID, cursor string) FollowersPage
	FetchFollowedPage(ctx context.Context, channelID, cursor string) FollowedPage
}

// Clock is the clock subset the sync state machine reads.
type Clock interface {
	Now() time.Time
}

// Logger is the optional error logger used for swallowed store lookup errors.
type Logger interface {
	Log(ctx context.Context, level, message string, fields map[string]any)
}
