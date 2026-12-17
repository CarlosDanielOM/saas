package eventsub

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

// GetEventsubs mirrors getEventsubs: it pages through every EventSub
// subscription with the app token, rejects repeated cursors and enforces the
// 1000-page safety limit. An optional userId filters to one user.
func (c *Client) GetEventsubs(ctx context.Context, userID string) (ListResult, error) {
	if c.vars().Get("CLIENT_ID") == "" {
		return ListResult{Error: listCredentialsError, Message: listCredentialsMessage, Status: 500}, nil
	}
	if c.Twitch == nil {
		return ListResult{}, errors.New("eventsub: Twitch integration is not configured")
	}
	subscriptions := make([]RemoteSubscription, 0)
	seenCursors := make(map[string]bool)
	cursor := ""
	pageCount := 0
	for {
		pageCount++
		if pageCount > 1000 {
			return ListResult{Error: "EventSub pagination exceeded safety limit", Status: http.StatusBadGateway}, nil
		}
		query := url.Values{}
		query.Set("first", "100")
		if userID != "" {
			query.Set("user_id", userID)
		}
		if cursor != "" {
			query.Set("after", cursor)
		}
		response, err := c.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp},
			http.MethodGet, "eventsub/subscriptions", query, nil)
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return ListResult{}, ctx.Err()
			}
			if isAuthError(err) {
				return ListResult{Error: listCredentialsError, Message: listCredentialsMessage, Status: 500}, nil
			}
			return ListResult{}, err
		}
		payload, err := decodeJSONObject(response.Body)
		if err != nil {
			return ListResult{}, err
		}
		if response.Status < 200 || response.Status >= 300 || jsTruthy(doc.Get(payload, "error")) {
			return ListResult{
				Error:   jsStringValue(doc.Get(payload, "error")),
				Message: jsStringValue(doc.Get(payload, "message")),
				Status:  response.Status,
			}, nil
		}
		if pageData := arrayValues(doc.Get(payload, "data")); pageData != nil {
			for _, item := range pageData {
				raw := doc.Map(item)
				if raw == nil {
					continue
				}
				subscriptions = append(subscriptions, parseRemoteSubscription(raw))
			}
		}
		nextCursor := jsStringValue(doc.Get(payload, "pagination", "cursor"))
		if seenCursors[nextCursor] {
			return ListResult{Error: "EventSub pagination returned a repeated cursor", Status: http.StatusBadGateway}, nil
		}
		if nextCursor == "" {
			cursor = ""
		} else {
			seenCursors[nextCursor] = true
			cursor = nextCursor
		}
		if cursor == "" {
			break
		}
	}
	return ListResult{
		Subscriptions: subscriptions,
		Complete:      true,
		DataValid:     true,
		Total:         len(subscriptions),
		Status:        http.StatusOK,
	}, nil
}

func parseRemoteSubscription(raw map[string]any) RemoteSubscription {
	copied := make(map[string]any, len(raw))
	for key, value := range raw {
		copied[key] = value
	}
	condition := doc.Map(raw, "condition")
	transport := doc.Map(raw, "transport")
	return RemoteSubscription{
		ID:        doc.String(raw, "id"),
		Status:    doc.String(raw, "status"),
		Type:      doc.String(raw, "type"),
		Version:   doc.String(raw, "version"),
		Condition: condition,
		CreatedAt: doc.String(raw, "created_at"),
		Transport: transport,
		Cost:      doc.Float(raw, "cost"),
		Raw:       copied,
	}
}
