package roles

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

const moderatorCacheTTL = 7200 * time.Second

func moderatorCacheKeys(channelID string) (jsonKey, idsKey, loginsKey, mappingKey string) {
	prefix := "twitch:" + channelID + ":moderators"
	return prefix, prefix + ":ids", prefix + ":logins", prefix + ":mapping"
}

// invalidateModeratorCache ports the cache-maintenance block in
// remove_moderator.channel.ts. Every cache failure surfaces as an error so the
// caller returns the baseline internal error and keeps the Mongo record for a
// later retry.
func (r *Remover) invalidateModeratorCache(ctx context.Context, channelID, userID string) error {
	if r == nil || r.cache == nil {
		return errors.New("roles: cache is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	jsonKey, idsKey, loginsKey, mappingKey := moderatorCacheKeys(channelID)
	cachedJSON, found, err := r.cache.Get(ctx, jsonKey)
	if err != nil {
		return err
	}
	if found && cachedJSON != "" {
		if err := r.removeFromCachedModeratorJSON(ctx, jsonKey, idsKey, loginsKey, mappingKey, cachedJSON, userID); err != nil {
			return err
		}
		return nil
	}

	if err := r.cache.SRem(ctx, idsKey, userID); err != nil {
		return err
	}
	// The baseline reads the logins set before the mapping hash; keep that
	// call and its error behavior even though its value is not used.
	if _, err := r.cache.SMembers(ctx, loginsKey); err != nil {
		return err
	}
	mapping, err := r.cache.HGetAll(ctx, mappingKey)
	if err != nil {
		return err
	}
	logins := make([]string, 0, len(mapping))
	for login := range mapping {
		logins = append(logins, login)
	}
	sort.Strings(logins)
	for _, login := range logins {
		if mapping[login] != userID {
			continue
		}
		if err := r.cache.SRem(ctx, loginsKey, login); err != nil {
			return err
		}
		if err := r.cache.HDel(ctx, mappingKey, login); err != nil {
			return err
		}
		break
	}
	return nil
}

func (r *Remover) removeFromCachedModeratorJSON(
	ctx context.Context,
	jsonKey, idsKey, loginsKey, mappingKey, cachedJSON, userID string,
) error {
	var parsed any
	if err := json.Unmarshal([]byte(cachedJSON), &parsed); err != nil {
		return err
	}
	parsedData, ok := parsed.(map[string]any)
	if !ok || parsedData == nil {
		return errors.New("moderator cache is not an object")
	}
	dataRaw, ok := parsedData["data"].([]any)
	if !ok {
		return errors.New("moderator cache data is not an array")
	}
	idsRaw, ok := parsedData["ids"].([]any)
	if !ok {
		return errors.New("moderator cache ids is not an array")
	}

	dataIndex := -1
	for index, entry := range dataRaw {
		entryMap, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if value, ok := entryMap["user_id"].(string); ok && value == userID {
			dataIndex = index
			break
		}
	}
	idsIndex := indexOfJSONString(idsRaw, userID)
	if dataIndex == -1 {
		return nil
	}

	entryMap := dataRaw[dataIndex].(map[string]any)
	removedLogin, _ := entryMap["user_login"].(string)
	loginsRaw, loginsOK := parsedData["logins"].([]any)
	if !loginsOK {
		return errors.New("moderator cache logins is not an array")
	}
	loginsIndex := indexOfJSONString(loginsRaw, removedLogin)

	parsedData["data"] = spliceOne(dataRaw, dataIndex)
	parsedData["ids"] = spliceOne(idsRaw, idsIndex)
	if loginsIndex != -1 {
		displayNamesRaw, ok := parsedData["displayNames"].([]any)
		if !ok {
			return errors.New("moderator cache displayNames is not an array")
		}
		parsedData["logins"] = spliceOne(loginsRaw, loginsIndex)
		parsedData["displayNames"] = spliceOne(displayNamesRaw, loginsIndex)
	}

	encoded, err := marshalJSONNoEscape(parsedData)
	if err != nil {
		return err
	}
	if err := r.cache.Set(ctx, jsonKey, string(encoded), moderatorCacheTTL); err != nil {
		return err
	}
	if err := r.cache.SRem(ctx, idsKey, userID); err != nil {
		return err
	}
	if removedLogin != "" {
		if err := r.cache.SRem(ctx, loginsKey, removedLogin); err != nil {
			return err
		}
		if err := r.cache.HDel(ctx, mappingKey, removedLogin); err != nil {
			return err
		}
	}
	return nil
}

func indexOfJSONString(list []any, target string) int {
	for index, value := range list {
		if text, ok := value.(string); ok && text == target {
			return index
		}
	}
	return -1
}

// spliceOne mirrors Array#splice(index, 1) including negative indices.
func spliceOne(list []any, index int) []any {
	if len(list) == 0 {
		return list
	}
	start := index
	if start < 0 {
		start = len(list) + start
		if start < 0 {
			start = 0
		}
	}
	if start >= len(list) {
		return list
	}
	out := make([]any, 0, len(list)-1)
	out = append(out, list[:start]...)
	out = append(out, list[start+1:]...)
	return out
}
