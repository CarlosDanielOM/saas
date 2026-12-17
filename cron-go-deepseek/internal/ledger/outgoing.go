package ledger

import (
	"context"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

func (e *Engine) syncOutgoing(
	ctx context.Context,
	channelID string,
	streamerLogin string,
	batchSize int64,
	beforeRequest func(context.Context) error,
) (ScanResult, error) {
	stats := emptyStats()
	seenFollowedIDs := make(map[string]struct{})
	cursor := ""

	for {
		stats.Requests++
		page := e.fetchFollowed(ctx, channelID, cursor, beforeRequest)
		if page.Error {
			return ScanResult{Error: true, Message: page.Message, Stats: stats}, nil
		}
		stats.Pages++
		if page.Total > stats.TotalFromApi {
			stats.TotalFromApi = page.Total
		}

		followedIDs := make([]string, 0)
		for _, followed := range page.Followed {
			followedID := itemString(followed, "broadcaster_id")
			if followedID == "" {
				continue
			}
			followedIDs = append(followedIDs, followedID)
			seenFollowedIDs[followedID] = struct{}{}
		}

		reverseFollowerIDs := make([]string, 0)
		reverseSet := make(map[string]struct{})
		if len(followedIDs) > 0 {
			reverseActives, err := e.store.FindReverseActivesOutgoing(ctx, channelID, followedIDs)
			if err != nil {
				return ScanResult{}, err
			}
			for _, raw := range reverseActives {
				followerID := NormalizeValue(raw)
				if _, exists := reverseSet[followerID]; !exists {
					reverseSet[followerID] = struct{}{}
					reverseFollowerIDs = append(reverseFollowerIDs, followerID)
				}
			}
		}

		upsertOperations := make([]UpdateOp, 0, len(page.Followed))
		for _, followed := range page.Followed {
			followedID := itemString(followed, "broadcaster_id")
			if followedID == "" {
				continue
			}
			followDate := ToDate(doc.Get(followed, "followed_at"), e.now())
			_, mutual := reverseSet[followedID]
			upsertOperations = append(upsertOperations, UpdateOp{
				Filter: bson.M{
					"platform":    "twitch",
					"follower_id": channelID,
					"followed_id": followedID,
					"status":      "active",
				},
				Update: bson.M{
					"$set": bson.M{
						"follower_login": streamerLogin,
						"follower_name":  streamerLogin,
						"followed_login": itemString(followed, "broadcaster_login"),
						"followed_name":  itemString(followed, "broadcaster_name"),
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

		reverseMutualIDs := nonEmptyValues(reverseFollowerIDs)
		if len(reverseMutualIDs) > 0 {
			if err := e.store.UpdateMany(ctx,
				bson.M{
					"platform":    "twitch",
					"status":      "active",
					"follower_id": bson.M{"$in": reverseMutualIDs},
					"followed_id": channelID,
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

	activeOutgoingRows, err := e.store.FindActiveOutgoingRows(ctx, channelID)
	if err != nil {
		return ScanResult{}, err
	}
	endedAt := e.now()
	endOperations := make([]UpdateOp, 0)
	reverseMutualResetIDs := make([]string, 0)
	resetSet := make(map[string]struct{})

	for _, row := range activeOutgoingRows {
		followedID := NormalizeValue(row.FollowedID)
		if followedID == "" {
			continue
		}
		if _, seen := seenFollowedIDs[followedID]; seen {
			continue
		}
		endOperations = append(endOperations, UpdateOp{
			Filter: bson.M{"_id": rowID(row), "status": "active"},
			Update: bson.M{"$set": bson.M{
				"status":        "ended",
				"ended_at":      endedAt,
				"ended_reason":  outgoingEndedReason,
				"mutual":        false,
				"last_event_at": endedAt,
			}},
		})
		if row.Mutual {
			if _, exists := resetSet[followedID]; !exists {
				resetSet[followedID] = struct{}{}
				reverseMutualResetIDs = append(reverseMutualResetIDs, followedID)
			}
		}
	}

	if err := e.bulkChunks(ctx, endOperations, batchSize); err != nil {
		return ScanResult{}, err
	}
	stats.EndedCount += int64(len(endOperations))

	resetIDs := nonEmptyValues(reverseMutualResetIDs)
	if len(resetIDs) > 0 {
		if err := e.store.UpdateMany(ctx,
			bson.M{
				"platform":    "twitch",
				"status":      "active",
				"follower_id": bson.M{"$in": resetIDs},
				"followed_id": channelID,
				"mutual":      true,
			},
			bson.M{"$set": bson.M{"mutual": false}}); err != nil {
			return ScanResult{}, err
		}
	}

	return ScanResult{
		Error:   false,
		Message: msgOutgoingScanDone,
		Stats:   stats,
	}, nil
}
