package ledger

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// ScanResult is one incoming or outgoing scan outcome before merge.
type ScanResult struct {
	Error   bool
	Message string
	Stats   SyncStats
}

type scanOutcome struct {
	result ScanResult
	err    error
}

// Engine runs the follow ledger sync state machine over a SyncStore and Fetcher.
type Engine struct {
	store   SyncStore
	fetcher Fetcher
	clock   Clock
	logger  Logger
}

// NewEngine creates a sync engine.
func NewEngine(store SyncStore, fetcher Fetcher, clock Clock, logger Logger) *Engine {
	return &Engine{store: store, fetcher: fetcher, clock: clock, logger: logger}
}

func (e *Engine) now() time.Time {
	if e != nil && e.clock != nil {
		return e.clock.Now()
	}
	return time.Now()
}

func (e *Engine) logError(ctx context.Context, message string, fields map[string]any) {
	if e == nil || e.logger == nil {
		return
	}
	e.logger.Log(ctx, "error", message, fields)
}

// SyncChannel mirrors syncFollowLedgerForChannel. Provider page errors become
// error results; storage errors are caught into the same error result shape.
func (e *Engine) SyncChannel(ctx context.Context, channelID string, options SyncOptions) SyncResult {
	channelIDValue := NormalizeValue(channelID)
	batchSize := options.WriteBatchSize
	if batchSize == 0 {
		batchSize = DefaultBatchSize
	}
	if batchSize < 1 {
		batchSize = 1
	}
	baseStats := emptyStats()
	if channelIDValue == "" {
		return resultFromStats(true, msgInvalidChannelID, channelID, baseStats)
	}

	streamer, err := e.store.ResolveStreamer(ctx, channelIDValue)
	if err != nil {
		e.logError(ctx, "TwitchStreamers.getTwitchAccountById", map[string]any{
			"function": "TwitchStreamers.getTwitchAccountById",
			"id":       channelIDValue,
			"error":    SafeMessage(err.Error(), "Unknown error"),
		})
		streamer = Streamer{}
	}
	streamerLogin := NormalizeValue(streamer.Login)

	if !streamer.Exists {
		return resultFromStats(true, fmt.Sprintf(msgStreamerNotFound, channelIDValue), channelIDValue, baseStats)
	}
	if !streamer.HasPermissions {
		return resultFromStats(true, msgStreamerPermission, channelIDValue, baseStats)
	}
	if streamer.TokenUnavailable {
		return resultFromStats(true, msgStreamerToken, channelIDValue, baseStats)
	}

	beforeFollowers := options.BeforeFollowersRequest
	if beforeFollowers == nil {
		beforeFollowers = options.BeforeRequest
	}
	beforeFollowing := options.BeforeFollowingRequest
	if beforeFollowing == nil {
		beforeFollowing = options.BeforeRequest
	}

	incomingCh := make(chan scanOutcome, 1)
	outgoingCh := make(chan scanOutcome, 1)
	go func() {
		result, scanErr := e.syncIncoming(ctx, channelIDValue, streamerLogin, batchSize, beforeFollowers)
		incomingCh <- scanOutcome{result: result, err: scanErr}
	}()
	go func() {
		result, scanErr := e.syncOutgoing(ctx, channelIDValue, streamerLogin, batchSize, beforeFollowing)
		outgoingCh <- scanOutcome{result: result, err: scanErr}
	}()
	incoming := <-incomingCh
	outgoing := <-outgoingCh

	if incoming.err != nil || outgoing.err != nil {
		scanErr := incoming.err
		if scanErr == nil {
			scanErr = outgoing.err
		}
		return resultFromStats(true, scanErr.Error(), channelIDValue, baseStats)
	}
	if incoming.result.Error {
		return resultFromStats(true, incoming.result.Message, channelIDValue, mergeStats(incoming.result.Stats, outgoing.result.Stats))
	}
	if outgoing.result.Error {
		return resultFromStats(true, outgoing.result.Message, channelIDValue, mergeStats(incoming.result.Stats, outgoing.result.Stats))
	}

	if err := e.reconcileMutual(ctx, channelIDValue); err != nil {
		return resultFromStats(true, err.Error(), channelIDValue, baseStats)
	}
	return resultFromStats(false, msgSyncCompleted, channelIDValue, mergeStats(incoming.result.Stats, outgoing.result.Stats))
}

// SyncChannelIDs mirrors getFollowLedgerSyncChannelIDs: storage errors are
// logged and yield an empty list.
func (e *Engine) SyncChannelIDs(ctx context.Context) []string {
	if e == nil || e.store == nil {
		return nil
	}
	ids, err := e.store.ListSyncChannelIDs(ctx)
	if err != nil {
		e.logError(ctx, "Error in getFollowLedgerSyncChannelIDs:", map[string]any{
			"error":     SafeMessage(err.Error(), "Unknown error"),
			"timestamp": FormatISO(e.now()),
		})
		return nil
	}
	return ids
}

func (e *Engine) bulkChunks(ctx context.Context, ops []UpdateOp, batchSize int64) error {
	for _, batch := range chunkValues(ops, batchSize) {
		if err := e.store.BulkWrite(ctx, batch); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) fetchFollowers(ctx context.Context, channelID, cursor string, before func(context.Context) error) FollowersPage {
	if before != nil {
		if err := before(ctx); err != nil {
			return FollowersPage{Error: true, Message: SafeMessage(err.Error(), "Unknown error")}
		}
	}
	if e.fetcher == nil {
		return FollowersPage{Error: true, Message: "Twitch client is not configured"}
	}
	return e.fetcher.FetchFollowersPage(ctx, channelID, cursor)
}

func (e *Engine) fetchFollowed(ctx context.Context, channelID, cursor string, before func(context.Context) error) FollowedPage {
	if before != nil {
		if err := before(ctx); err != nil {
			return FollowedPage{Error: true, Message: SafeMessage(err.Error(), "Unknown error")}
		}
	}
	if e.fetcher == nil {
		return FollowedPage{Error: true, Message: "Twitch client is not configured"}
	}
	return e.fetcher.FetchFollowedPage(ctx, channelID, cursor)
}

func appendUnique(values []string, seen map[string]struct{}, value string) []string {
	if _, exists := seen[value]; exists {
		return values
	}
	seen[value] = struct{}{}
	return append(values, value)
}

func uniqueNormalized(rawValues []string) []string {
	values := make([]string, 0, len(rawValues))
	seen := make(map[string]struct{}, len(rawValues))
	for _, raw := range rawValues {
		value := NormalizeValue(raw)
		values = appendUnique(values, seen, value)
	}
	return values
}

func nonEmptyValues(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}

func (e *Engine) reconcileMutual(ctx context.Context, channelID string) error {
	outgoingRows, err := e.store.FindActiveOutgoingFollowedIDs(ctx, channelID)
	if err != nil {
		return err
	}
	incomingRows, err := e.store.FindActiveIncomingFollowerIDs(ctx, channelID)
	if err != nil {
		return err
	}

	outgoingIDs := nonEmptyValues(uniqueNormalized(outgoingRows))
	incomingIDs := nonEmptyValues(uniqueNormalized(incomingRows))
	outgoingSet := toSet(outgoingIDs)
	incomingSet := toSet(incomingIDs)

	outgoingMutual := make([]string, 0)
	outgoingNonMutual := make([]string, 0)
	for _, id := range outgoingIDs {
		if _, ok := incomingSet[id]; ok {
			outgoingMutual = append(outgoingMutual, id)
		} else {
			outgoingNonMutual = append(outgoingNonMutual, id)
		}
	}
	incomingMutual := make([]string, 0)
	incomingNonMutual := make([]string, 0)
	for _, id := range incomingIDs {
		if _, ok := outgoingSet[id]; ok {
			incomingMutual = append(incomingMutual, id)
		} else {
			incomingNonMutual = append(incomingNonMutual, id)
		}
	}

	if len(outgoingMutual) > 0 {
		if err := e.store.UpdateMany(ctx,
			bson.M{"platform": "twitch", "status": "active", "follower_id": channelID, "followed_id": bson.M{"$in": outgoingMutual}},
			bson.M{"$set": bson.M{"mutual": true}}); err != nil {
			return err
		}
	}
	if len(outgoingNonMutual) > 0 {
		if err := e.store.UpdateMany(ctx,
			bson.M{"platform": "twitch", "status": "active", "follower_id": channelID, "followed_id": bson.M{"$in": outgoingNonMutual}},
			bson.M{"$set": bson.M{"mutual": false}}); err != nil {
			return err
		}
	}
	if len(incomingMutual) > 0 {
		if err := e.store.UpdateMany(ctx,
			bson.M{"platform": "twitch", "status": "active", "followed_id": channelID, "follower_id": bson.M{"$in": incomingMutual}},
			bson.M{"$set": bson.M{"mutual": true}}); err != nil {
			return err
		}
	}
	if len(incomingNonMutual) > 0 {
		if err := e.store.UpdateMany(ctx,
			bson.M{"platform": "twitch", "status": "active", "followed_id": channelID, "follower_id": bson.M{"$in": incomingNonMutual}},
			bson.M{"$set": bson.M{"mutual": false}}); err != nil {
			return err
		}
	}
	return nil
}

func toSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		out[value] = struct{}{}
	}
	return out
}

func itemString(item bson.M, key string) string {
	return NormalizeValue(doc.Get(item, key))
}

func rowID(row LedgerRow) any {
	return row.ID
}
