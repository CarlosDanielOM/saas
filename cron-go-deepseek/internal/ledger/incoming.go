package ledger

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func (e *Engine) syncIncoming(
	ctx context.Context,
	channelID string,
	streamerLogin string,
	batchSize int64,
	beforeRequest func(context.Context) error,
) (ScanResult, error) {
	stats := emptyStats()
	seenFollowerIDs := make(map[string]struct{})
	cursor := ""

	for {
		stats.Requests++
		page := e.fetchFollowers(ctx, channelID, cursor, beforeRequest)
		if page.Error {
			return ScanResult{Error: true, Message: page.Message, Stats: stats}, nil
		}
		stats.Pages++
		if page.Total > stats.TotalFromApi {
			stats.TotalFromApi = page.Total
		}

		followerIDs := make([]string, 0)
		for _, follower := range page.Followers {
			followerID := itemString(follower, "user_id")
			if followerID == "" {
				continue
			}
			followerIDs = append(followerIDs, followerID)
			seenFollowerIDs[followerID] = struct{}{}
		}

		reverseFollowedIDs := make([]string, 0)
		reverseSet := make(map[string]struct{})
		if len(followerIDs) > 0 {
			reverseActives, err := e.store.FindReverseActivesIncoming(ctx, channelID, followerIDs)
			if err != nil {
				return ScanResult{}, err
			}
			for _, raw := range reverseActives {
				followedID := NormalizeValue(raw)
				if _, exists := reverseSet[followedID]; !exists {
					reverseSet[followedID] = struct{}{}
					reverseFollowedIDs = append(reverseFollowedIDs, followedID)
				}
			}
		}

		upsertOperations := make([]UpdateOp, 0, len(page.Followers))
		for _, follower := range page.Followers {
			followerID := itemString(follower, "user_id")
			if followerID == "" {
				continue
			}
			followDate := ToDate(doc.Get(follower, "followed_at"), e.now())
			_, mutual := reverseSet[followerID]
			upsertOperations = append(upsertOperations, UpdateOp{
				Filter: bson.M{
					"platform":    "twitch",
					"follower_id": followerID,
					"followed_id": channelID,
					"status":      "active",
				},
				Update: bson.M{
					"$set": bson.M{
						"follower_login": itemString(follower, "user_login"),
						"follower_name":  itemString(follower, "user_name"),
						"followed_login": streamerLogin,
						"followed_name":  streamerLogin,
						"followed_at":    followDate,
						"mutual":         mutual,
						"ended_at":       nil,
						"ended_reason":   nil,
						"last_event_at":  followDate,
						"status":         "active",
					},
					"$setOnInsert": bson.M{"platform": "twitch"},
				},
				Upsert: true,
			})
		}

		if err := e.bulkChunks(ctx, upsertOperations, batchSize); err != nil {
			return ScanResult{}, err
		}
		stats.ActiveUpserts += int64(len(upsertOperations))

		reverseMutualIDs := nonEmptyValues(reverseFollowedIDs)
		if len(reverseMutualIDs) > 0 {
			if err := e.store.UpdateMany(ctx,
				bson.M{
					"platform":    "twitch",
					"status":      "active",
					"follower_id": channelID,
					"followed_id": bson.M{"$in": reverseMutualIDs},
				},
				bson.M{"$set": bson.M{"mutual": true}}); err != nil {
				return ScanResult{}, err
			}
		}

		if page.NextCursor == "" {
			cursor = ""
			break
		}
		cursor = page.NextCursor
	}

	activeIncomingRows, err := e.store.FindActiveIncomingRows(ctx, channelID)
	if err != nil {
		return ScanResult{}, err
	}
	endedAt := e.now()
	endOperations := make([]UpdateOp, 0)
	endedFollowerIDsWithMutual := make([]string, 0)
	endedMutualSet := make(map[string]struct{})

	for _, row := range activeIncomingRows {
		followerID := NormalizeValue(row.FollowerID)
		if followerID == "" {
			continue
		}
		if _, seen := seenFollowerIDs[followerID]; seen {
			continue
		}
		endOperations = append(endOperations, UpdateOp{
			Filter: bson.M{"_id": rowID(row), "status": "active"},
			Update: bson.M{"$set": bson.M{
				"status":        "ended",
				"ended_at":      endedAt,
				"ended_reason":  incomingEndedReason,
				"mutual":        false,
				"last_event_at": endedAt,
			}},
		})
		if row.Mutual {
			if _, exists := endedMutualSet[followerID]; !exists {
				endedMutualSet[followerID] = struct{}{}
				endedFollowerIDsWithMutual = append(endedFollowerIDsWithMutual, followerID)
			}
		}
	}

	if err := e.bulkChunks(ctx, endOperations, batchSize); err != nil {
		return ScanResult{}, err
	}
	stats.EndedCount += int64(len(endOperations))

	reverseMutualResetIDs := nonEmptyValues(endedFollowerIDsWithMutual)
	if len(reverseMutualResetIDs) > 0 {
		if err := e.store.UpdateMany(ctx,
			bson.M{
				"platform":    "twitch",
				"status":      "active",
				"follower_id": channelID,
				"followed_id": bson.M{"$in": reverseMutualResetIDs},
				"mutual":      true,
			},
			bson.M{"$set": bson.M{"mutual": false}}); err != nil {
			return ScanResult{}, err
		}
	}

	return ScanResult{
		Error:   false,
		Message: msgIncomingScanDone,
		Stats:   stats,
	}, nil
}
