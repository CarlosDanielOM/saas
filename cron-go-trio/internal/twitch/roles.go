package twitch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"time"

	"dimacron/internal/core"
)

// RoleResult mirrors removeChannelVIP/removeChannelModerator results.
type RoleResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

const moderatorCacheTTL = 7200 * time.Second

// RemoveChannelVIP is removeChannelVIP: DELETE channels/vips as the streamer.
func (c *Client) RemoveChannelVIP(ctx context.Context, channelID, userID string) RoleResult {
	query := url.Values{"user_id": {userID}, "broadcaster_id": {channelID}}
	result, _ := c.removeRole(ctx, "removeChannelVIP", "channels/vips", channelID, userID, query)
	if !result.Error {
		result.Message, result.Status = "Success", http.StatusOK
	}
	return result
}

// RemoveChannelModerator is removeChannelModerator: DELETE
// moderation/moderators as the streamer, then removes the user from the
// cached moderator lists.
func (c *Client) RemoveChannelModerator(ctx context.Context, channelID, userID string) RoleResult {
	query := url.Values{"broadcaster_id": {channelID}, "user_id": {userID}}
	result, done := c.removeRole(ctx, "removeChannelModerator", "moderation/moderators", channelID, userID, query)
	if !done {
		return result
	}
	if err := c.forgetCachedModerator(ctx, channelID, userID); err != nil {
		return c.roleException(ctx, "removeChannelModerator", channelID, userID, err)
	}
	return RoleResult{Message: "Moderator removed", Status: http.StatusOK, Type: "success"}
}

// removeRole returns done=true only after Twitch answered 204.
func (c *Client) removeRole(ctx context.Context, function, path, channelID, userID string, query url.Values) (RoleResult, bool) {
	cred, err := c.WithCaller(c.operationCaller(function)).StreamerCredential(ctx, channelID, "")
	if err != nil {
		message := err.Error()
		return RoleResult{Error: true, Message: message, Status: http.StatusForbidden, Type: "permission_error"}, false
	}
	response, err := c.Helix(ctx, cred, Request{Method: http.MethodDelete, Path: path, Query: query})
	if err != nil {
		return c.roleException(ctx, function, channelID, userID, err), false
	}
	if response.Status != http.StatusNoContent {
		problem, err := response.Problem()
		if err != nil {
			return c.roleException(ctx, function, channelID, userID, err), false
		}
		return RoleResult{Error: true, Message: problem.Message, Status: problem.Status, Type: problem.Error}, false
	}
	return RoleResult{}, true
}

func (c *Client) roleException(ctx context.Context, function, channelID, userID string, err error) RoleResult {
	c.record(ctx, levelError, toBoth, channelID, core.Fields{
		"function": function, "channelID": channelID, "userID": userID, "error": errText(err),
	})
	return RoleResult{Error: true, Message: "Internal server error", Type: "error"}
}

// forgetCachedModerator updates twitch:<channel>:moderators{,:ids,:logins,:mapping}.
func (c *Client) forgetCachedModerator(ctx context.Context, channelID, userID string) error {
	store, err := c.kvFor(ctx, "removeChannelModerator")
	if err != nil {
		return err
	}
	jsonKey := "twitch:" + channelID + ":moderators"
	idsKey := jsonKey + ":ids"
	loginsKey := jsonKey + ":logins"
	mappingKey := jsonKey + ":mapping"

	cached, _, err := store.Get(ctx, jsonKey)
	if err != nil {
		return err
	}
	if cached == "" {
		if err := store.SRem(ctx, idsKey, userID); err != nil {
			return err
		}
		if _, err := store.SMembers(ctx, loginsKey); err != nil {
			return err
		}
		mapping, err := store.HGetAll(ctx, mappingKey)
		if err != nil {
			return err
		}
		logins := make([]string, 0, len(mapping))
		for login := range mapping {
			logins = append(logins, login)
		}
		sort.Strings(logins)
		for _, login := range logins {
			if mapping[login] == userID {
				if err := store.SRem(ctx, loginsKey, login); err != nil {
					return err
				}
				return store.HDel(ctx, mappingKey, login)
			}
		}
		return nil
	}

	updated, removedLogin, found, err := removeCachedModerator(cached, userID)
	if err != nil || !found {
		return err
	}
	if err := store.Set(ctx, jsonKey, updated, moderatorCacheTTL); err != nil {
		return err
	}
	if err := store.SRem(ctx, idsKey, userID); err != nil {
		return err
	}
	if removedLogin != "" {
		if err := store.SRem(ctx, loginsKey, removedLogin); err != nil {
			return err
		}
		return store.HDel(ctx, mappingKey, removedLogin)
	}
	return nil
}

// removeCachedModerator edits the cached moderator JSON, keeping unknown fields.
func removeCachedModerator(cached, userID string) (string, string, bool, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(cached), &doc); err != nil {
		return "", "", false, err
	}
	var data, ids, logins, displayNames []json.RawMessage
	if err := json.Unmarshal(doc["data"], &data); err != nil {
		return "", "", false, errors.New("cached moderators have no data list")
	}
	dataIndex := -1
	removedLogin := ""
	for i, raw := range data {
		var m struct {
			UserID    string `json:"user_id"`
			UserLogin string `json:"user_login"`
		}
		if json.Unmarshal(raw, &m) == nil && m.UserID == userID {
			dataIndex, removedLogin = i, m.UserLogin
			break
		}
	}
	if dataIndex == -1 {
		return "", "", false, nil
	}
	if err := json.Unmarshal(doc["ids"], &ids); err != nil {
		return "", "", false, errors.New("cached moderators have no ids list")
	}
	_ = json.Unmarshal(doc["logins"], &logins)
	_ = json.Unmarshal(doc["displayNames"], &displayNames)

	data = append(data[:dataIndex:dataIndex], data[dataIndex+1:]...)
	if i := indexOfString(ids, userID); i != -1 {
		ids = append(ids[:i:i], ids[i+1:]...)
	}
	if i := indexOfString(logins, removedLogin); removedLogin != "" && i != -1 {
		logins = append(logins[:i:i], logins[i+1:]...)
		if i < len(displayNames) {
			displayNames = append(displayNames[:i:i], displayNames[i+1:]...)
		}
	}
	set := func(key string, list []json.RawMessage) error {
		if list == nil {
			list = []json.RawMessage{}
		}
		raw, err := marshalJSON(list)
		if err == nil {
			doc[key] = raw
		}
		return err
	}
	if err := errors.Join(set("data", data), set("ids", ids)); err != nil {
		return "", "", false, err
	}
	if _, ok := doc["logins"]; ok {
		if err := set("logins", logins); err != nil {
			return "", "", false, err
		}
	}
	if _, ok := doc["displayNames"]; ok {
		if err := set("displayNames", displayNames); err != nil {
			return "", "", false, err
		}
	}
	out, err := marshalJSON(doc)
	if err != nil {
		return "", "", false, err
	}
	return string(out), removedLogin, true, nil
}

func indexOfString(list []json.RawMessage, value string) int {
	for i, raw := range list {
		var s string
		if json.Unmarshal(raw, &s) == nil && s == value {
			return i
		}
	}
	return -1
}
