package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const (
	helixPageLimit = "100"
	workerLogName  = "follow_ledger"
)

type helixWithOptions interface {
	HelixWithOptions(ctx context.Context, auth platform.TwitchAuth, method, path string, query url.Values, body any, options twitch.HelixOptions) (platform.HelixResponse, error)
}

func (f *TwitchFetcher) request(ctx context.Context, channelID, cursor, path, operation string, query url.Values) (platform.HelixResponse, error) {
	auth := platform.TwitchAuth{
		Kind:      platform.TwitchAuthStreamer,
		ChannelID: channelID,
	}
	if client, ok := f.Twitch.(helixWithOptions); ok {
		var cursorValue any
		if cursor != "" {
			cursorValue = cursor
		}
		return client.HelixWithOptions(ctx, auth, http.MethodGet, path, query, nil, twitch.HelixOptions{
			Worker:        workerLogName,
			Operation:     operation,
			Context:       map[string]any{"cursor": cursorValue},
			RequestMethod: http.MethodGet,
		})
	}
	return f.Twitch.Helix(ctx, auth, http.MethodGet, path, query, nil)
}

// TwitchFetcher ports fetchFollowersPage and fetchFollowedPage through the
// shared platform.Twitch Helix boundary, which owns token lookup, refresh and
// request timeouts. Non-2xx responses are interpreted here for caller policy.
type TwitchFetcher struct {
	Twitch platform.Twitch
}

// FetchFollowersPage fetches one channels/followers page.
func (f *TwitchFetcher) FetchFollowersPage(ctx context.Context, channelID, cursor string) FollowersPage {
	if f == nil || f.Twitch == nil {
		return FollowersPage{Error: true, Message: "Twitch client is not configured"}
	}
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	query.Set("first", helixPageLimit)
	if cursor != "" {
		query.Set("after", cursor)
	}
	response, err := f.request(ctx, channelID, cursor, "channels/followers", "fetch_followers_page", query)
	if err != nil {
		return FollowersPage{Error: true, Message: SafeMessage(err.Error(), "Unknown error")}
	}
	payload, isNull, err := decodeHelixPayload(response.Body)
	if err != nil {
		return FollowersPage{Error: true, Message: SafeMessage(err.Error(), "Unknown error")}
	}
	if isNull {
		return FollowersPage{Error: true, Message: "Invalid Twitch response"}
	}
	ok := response.Status >= 200 && response.Status < 300
	if !ok || doc.Bool(payload, "error") {
		fallback := fmt.Sprintf("Failed to fetch followers for %s", channelID)
		status := int(doc.Int(payload, "status"))
		if status == 0 {
			status = response.Status
		}
		return FollowersPage{
			Error:   true,
			Message: SafeMessage(doc.String(payload, "message"), fallback),
			Status:  status,
		}
	}
	return FollowersPage{
		Error:      false,
		Message:    msgFollowersPageDone,
		Followers:  pageItems(payload, "data"),
		Total:      pageTotal(payload),
		NextCursor: doc.String(payload, "pagination", "cursor"),
	}
}

// FetchFollowedPage fetches one channels/followed page.
func (f *TwitchFetcher) FetchFollowedPage(ctx context.Context, channelID, cursor string) FollowedPage {
	if f == nil || f.Twitch == nil {
		return FollowedPage{Error: true, Message: "Twitch client is not configured"}
	}
	query := url.Values{}
	query.Set("user_id", channelID)
	query.Set("first", helixPageLimit)
	if cursor != "" {
		query.Set("after", cursor)
	}
	response, err := f.request(ctx, channelID, cursor, "channels/followed", "fetch_followed_page", query)
	if err != nil {
		return FollowedPage{Error: true, Message: SafeMessage(err.Error(), "Unknown error")}
	}
	payload, isNull, err := decodeHelixPayload(response.Body)
	if err != nil {
		return FollowedPage{Error: true, Message: SafeMessage(err.Error(), "Unknown error")}
	}
	if isNull {
		return FollowedPage{Error: true, Message: "Invalid Twitch response"}
	}
	ok := response.Status >= 200 && response.Status < 300
	if !ok || doc.Bool(payload, "error") {
		fallback := fmt.Sprintf("Failed to fetch channels followed by %s", channelID)
		status := int(doc.Int(payload, "status"))
		if status == 0 {
			status = response.Status
		}
		return FollowedPage{
			Error:   true,
			Message: SafeMessage(doc.String(payload, "message"), fallback),
			Status:  status,
		}
	}
	return FollowedPage{
		Error:      false,
		Message:    msgFollowedPageDone,
		Followed:   pageItems(payload, "data"),
		Total:      pageTotal(payload),
		NextCursor: doc.String(payload, "pagination", "cursor"),
	}
}

func decodeHelixPayload(body []byte) (map[string]any, bool, error) {
	var decoded any
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, false, err
	}
	if decoded == nil {
		return nil, true, nil
	}
	payload := doc.Map(decoded)
	if payload == nil {
		return map[string]any{}, false, nil
	}
	return map[string]any(payload), false, nil
}

func pageItems(payload map[string]any, key string) []bson.M {
	rawItems := doc.Array(payload, key)
	items := make([]bson.M, 0, len(rawItems))
	for _, raw := range rawItems {
		if item := doc.Map(raw); item != nil {
			items = append(items, item)
		}
	}
	return items
}

func pageTotal(payload map[string]any) int64 {
	if _, ok := doc.Get(payload, "total").(float64); !ok {
		return 0
	}
	total := doc.Float(payload, "total")
	if math.IsNaN(total) || math.IsInf(total, 0) {
		return 0
	}
	return int64(total)
}
