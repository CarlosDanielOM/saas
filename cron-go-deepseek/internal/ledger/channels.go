package ledger

import (
	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
)

// ChannelIDsFromUsers mirrors the in-memory filtering of
// getFollowLedgerSyncChannelIDs over user documents selected by the
// $elemMatch accounts query.
func ChannelIDsFromUsers(users []bson.M) []string {
	ids := make([]string, 0)
	seen := make(map[string]struct{})
	for _, user := range users {
		for _, rawAccount := range doc.Array(user, "accounts") {
			account := doc.Map(rawAccount)
			if account == nil {
				continue
			}
			if doc.String(account, "type") != "twitch" {
				continue
			}
			if !jsTruthy(doc.Get(account, "actived")) || !jsTruthy(doc.Get(account, "has_permissions")) {
				continue
			}
			accountID := NormalizeValue(doc.Get(account, "id"))
			if accountID == "" {
				continue
			}
			if !jsTruthy(doc.Get(account, "refresh_token", "content")) {
				continue
			}
			if _, exists := seen[accountID]; exists {
				continue
			}
			seen[accountID] = struct{}{}
			ids = append(ids, accountID)
		}
	}
	return ids
}

// StreamerFromUser mirrors the hydrateTwitchAccountById selection of one
// twitch account and the public cache fields the worker reads.
func StreamerFromUser(user bson.M, channelID string) Streamer {
	if user == nil {
		return Streamer{}
	}
	for _, rawAccount := range doc.Array(user, "accounts") {
		account := doc.Map(rawAccount)
		if account == nil {
			continue
		}
		if doc.String(account, "type") != "twitch" {
			continue
		}
		if doc.String(account, "id") != channelID {
			continue
		}
		return Streamer{
			Exists:         true,
			Login:          NormalizeValue(doc.Get(account, "name")),
			HasPermissions: jsTruthy(doc.Get(account, "has_permissions")),
		}
	}
	return Streamer{}
}
