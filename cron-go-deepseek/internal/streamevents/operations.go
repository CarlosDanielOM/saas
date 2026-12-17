package streamevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	twitchclient "dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
	"dimacron/internal/streams"
)

const (
	editorsRoleCacheTTL = 24 * time.Hour
	editorsTimeout      = 10 * time.Second
	editorsMaxBodyBytes = 4 << 20
)

var editorRetryDelays = []time.Duration{time.Second, 3 * time.Second, 5 * time.Second}

// operationsBackend adapts *streams.Backend to the concrete
// streams.OperationsDependencies contract, adding the authoritative account
// auth-skip lookup and the baseline streamer-401 refresh-unavailable handling.
type operationsBackend struct {
	*streams.Backend
	env *platform.Env
}

func (o *operationsBackend) Now() time.Time {
	if o != nil && o.env != nil && o.env.Clock != nil {
		return o.env.Clock.Now()
	}
	return time.Now()
}

// GetAuthSkipReason reads authoritative account flags directly from Mongo
// (bypassing the account cache) exactly as getDependencies does in
// stream_operations_events.ts.
func (o *operationsBackend) GetAuthSkipReason(ctx context.Context, channelID string) (string, bool, error) {
	if o == nil || o.env == nil || o.env.Mongo == nil {
		return "", false, errors.New("Twitch account lookup unavailable")
	}
	ctx = handlerContext(ctx)
	db, err := o.env.Mongo.Database(ctx, callerName)
	if err != nil {
		return "", false, err
	}
	if db == nil {
		return "", false, errors.New("Twitch account lookup unavailable")
	}
	var document bson.M
	err = db.Collection("users").FindOne(ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}},
		options.FindOne().SetProjection(bson.M{
			"accounts.type":            1,
			"accounts.id":              1,
			"accounts.actived":         1,
			"accounts.has_permissions": 1,
		})).Decode(&document)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return authSkipReasonFromDocument(nil, channelID)
	}
	if err != nil {
		return "", false, err
	}
	return authSkipReasonFromDocument(document, channelID)
}

func authSkipReasonFromDocument(document bson.M, channelID string) (string, bool, error) {
	if document != nil {
		for _, item := range doc.Array(document, "accounts") {
			account := doc.Map(item)
			if account == nil {
				continue
			}
			if doc.String(account, "type") != "twitch" || doc.String(account, "id") != channelID {
				continue
			}
			if value, ok := doc.Get(account, "actived").(bool); ok && !value {
				return "account_deactivated", true, nil
			}
			if value, ok := doc.Get(account, "has_permissions").(bool); ok && !value {
				return "permissions_disabled", true, nil
			}
			return "", false, nil
		}
	}
	return "", false, fmt.Errorf("Twitch account %s not found", channelID)
}

type editorHTTPResponse struct {
	status int
	body   []byte
}

type editorHeaderFunc func(ctx context.Context, rejectedAccessToken string) (map[string]string, error)
type editorRequestFunc func(ctx context.Context, header map[string]string) (editorHTTPResponse, error)

func stripBearerToken(value string) string {
	trimmed := strings.TrimSpace(value)
	if len(trimmed) >= 6 && strings.EqualFold(trimmed[:6], "bearer") {
		rest := strings.TrimLeft(trimmed[6:], " \t\r\n")
		return rest
	}
	return value
}

// fetchEditorsWith401Retry mirrors executeHelixStreamerRequestWith401Retry:
// a 401 refreshes the streamer header with the rejected token; when no
// distinct refreshed credential is available it reports refreshUnavailable
// instead of treating the unrefreshed 401 as proof authorization was revoked.
func fetchEditorsWith401Retry(
	ctx context.Context,
	header map[string]string,
	getHeader editorHeaderFunc,
	request editorRequestFunc,
	sleep func(context.Context, time.Duration) error,
	log func(level, message string, fields map[string]any),
) (editorHTTPResponse, bool, error) {
	ctx = handlerContext(ctx)
	response, err := request(ctx, header)
	if err != nil {
		return response, false, err
	}
	for retryIndex := 0; response.status == http.StatusUnauthorized && retryIndex < len(editorRetryDelays); retryIndex++ {
		if err := ctx.Err(); err != nil {
			return response, false, err
		}
		delay := editorRetryDelays[retryIndex]
		attempt := retryIndex + 1
		if log != nil {
			log(platform.LogLevelWarn, "Received Twitch 401. Refreshing token and retrying request.", map[string]any{
				"operation":  "get_channel_editors",
				"attempt":    attempt,
				"maxRetries": len(editorRetryDelays),
				"retryInMs":  delay.Milliseconds(),
			})
		}
		rejected := stripBearerToken(header["Authorization"])
		refreshed, refreshErr := getHeader(ctx, rejected)
		if refreshErr != nil || refreshed == nil || refreshed["Authorization"] == "" ||
			refreshed["Authorization"] == header["Authorization"] {
			if log != nil {
				message := "Success"
				if refreshErr != nil {
					message = refreshErr.Error()
				}
				log(platform.LogLevelWarn, "Unable to refresh streamer header during 401 retry.", map[string]any{
					"operation":      "get_channel_editors",
					"refreshMessage": message,
				})
			}
			return response, true, nil
		}
		header = refreshed
		if sleep != nil {
			if err := sleep(ctx, delay); err != nil {
				return response, false, err
			}
		}
		response, err = request(ctx, header)
		if err != nil {
			return response, false, err
		}
	}
	return response, false, nil
}

func (o *operationsBackend) GetChannelEditors(ctx context.Context, channelID string, cache bool) (streams.OperationResult, error) {
	ctx = handlerContext(ctx)
	if o == nil || o.env == nil {
		return streams.OperationResult{Error: true, Message: "Twitch editor lookup unavailable", Type: "transient"}, nil
	}
	if client, ok := o.env.Twitch.(*twitchclient.Client); ok && client != nil && o.env.HTTP != nil {
		header, err := client.StreamerHeader(ctx, channelID, "")
		if err != nil {
			message := err.Error()
			if message == "" {
				message = "Twitch editor lookup unavailable"
			}
			return streams.OperationResult{Error: true, Message: message, Type: "transient"}, nil
		}
		getHeader := func(ctx context.Context, rejected string) (map[string]string, error) {
			return client.StreamerHeader(ctx, channelID, rejected)
		}
		request := func(ctx context.Context, header map[string]string) (editorHTTPResponse, error) {
			return o.doEditorsHTTP(ctx, header, channelID)
		}
		sleep := func(ctx context.Context, d time.Duration) error {
			return envClock(o.env).Sleep(ctx, d)
		}
		logFn := func(level, message string, fields map[string]any) {
			merged := map[string]any{"channelID": channelID, "worker": "stream_operations"}
			for key, value := range fields {
				merged[key] = value
			}
			o.logRetry(level, message, merged)
		}
		response, refreshUnavailable, err := fetchEditorsWith401Retry(ctx, header, getHeader, request, sleep, logFn)
		if err != nil {
			o.logOpError(ctx, "getChannelEditors", channelID, err)
			return streams.OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
		if refreshUnavailable {
			return streams.OperationResult{Error: true, Message: "Unable to refresh Twitch streamer token", Type: "transient"}, nil
		}
		return o.parseEditorsResponse(ctx, channelID, cache, response.status, response.body)
	}
	if o.env.Twitch == nil {
		return streams.OperationResult{Error: true, Message: "Twitch editor lookup unavailable", Type: "transient"}, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, editorsTimeout)
	defer cancel()
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	response, err := o.env.Twitch.Helix(reqCtx, platform.TwitchAuth{Kind: platform.TwitchAuthStreamer, ChannelID: channelID},
		http.MethodGet, "channels/editors", query, nil)
	if err != nil {
		message := err.Error()
		if message == "" {
			message = "Twitch editor lookup unavailable"
		}
		return streams.OperationResult{Error: true, Message: message, Type: "transient"}, nil
	}
	return o.parseEditorsResponse(ctx, channelID, cache, response.Status, response.Body)
}

func (o *operationsBackend) doEditorsHTTP(ctx context.Context, header map[string]string, channelID string) (editorHTTPResponse, error) {
	if o == nil || o.env == nil || o.env.HTTP == nil {
		return editorHTTPResponse{}, errors.New("http client unavailable")
	}
	reqCtx, cancel := context.WithTimeout(ctx, editorsTimeout)
	defer cancel()
	query := url.Values{}
	query.Set("broadcaster_id", channelID)
	request, err := http.NewRequestWithContext(reqCtx, http.MethodGet,
		"https://api.twitch.tv/helix/channels/editors?"+query.Encode(), nil)
	if err != nil {
		return editorHTTPResponse{}, err
	}
	for key, value := range header {
		if value != "" {
			request.Header.Set(key, value)
		}
	}
	response, err := o.env.HTTP.Do(request)
	if err != nil {
		return editorHTTPResponse{}, err
	}
	if response == nil {
		return editorHTTPResponse{}, errors.New("http response is nil")
	}
	if response.Body != nil {
		defer response.Body.Close()
	}
	var body []byte
	if response.Body != nil {
		body, err = io.ReadAll(io.LimitReader(response.Body, editorsMaxBodyBytes+1))
		if err != nil {
			return editorHTTPResponse{}, err
		}
		if len(body) > editorsMaxBodyBytes {
			return editorHTTPResponse{}, errors.New("response body exceeds limit")
		}
	}
	return editorHTTPResponse{status: response.StatusCode, body: body}, nil
}

type editorRow struct {
	userID    string
	userLogin string
}

func (o *operationsBackend) parseEditorsResponse(ctx context.Context, channelID string, cache bool, status int, body []byte) (streams.OperationResult, error) {
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		o.logOpError(ctx, "getChannelEditors", channelID, err)
		return streams.OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
	}
	if status < 200 || status >= 300 || truthyValue(data["error"]) {
		message := doc.String(data, "message")
		if message == "" {
			message = fmt.Sprintf("Twitch editor lookup failed (%d)", status)
		}
		resultType := "transient"
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			resultType = "auth_required"
		}
		return streams.OperationResult{Error: true, Message: message, Type: resultType}, nil
	}
	rawEditors := doc.Array(data, "data")
	if rawEditors == nil {
		o.logOpError(ctx, "getChannelEditors", channelID, errors.New("invalid editors response"))
		return streams.OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
	}
	editors := make([]editorRow, 0, len(rawEditors))
	for _, item := range rawEditors {
		entry := doc.Map(item)
		if entry == nil {
			o.logOpError(ctx, "getChannelEditors", channelID, errors.New("invalid editor entry"))
			return streams.OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
		userNameRaw, ok := entry["user_name"]
		userName, isString := userNameRaw.(string)
		if !ok || !isString {
			o.logOpError(ctx, "getChannelEditors", channelID, errors.New("invalid editor user_name"))
			return streams.OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
		editors = append(editors, editorRow{
			userID:    doc.String(entry, "user_id"),
			userLogin: strings.ToLower(userName),
		})
	}
	if cache {
		if err := o.refreshEditorsCache(ctx, channelID, editors); err != nil {
			o.logOpError(ctx, "getChannelEditors", channelID, err)
			return streams.OperationResult{Error: true, Message: "Internal server error", Type: "transient"}, nil
		}
	}
	return streams.OperationResult{Error: false}, nil
}

func (o *operationsBackend) refreshEditorsCache(ctx context.Context, channelID string, editors []editorRow) error {
	if o == nil || o.env == nil || o.env.Cache == nil {
		return errors.New("cache client unavailable")
	}
	client, err := o.env.Cache.Client(ctx, "getChannelEditors")
	if err != nil {
		return err
	}
	if client == nil {
		return errors.New("cache client unavailable")
	}
	editorsKey := fmt.Sprintf("twitch:%s:editors", channelID)
	idsKey := fmt.Sprintf("twitch:%s:editors:ids", channelID)
	legacyKey := fmt.Sprintf("%s:channel:editors", channelID)
	if err := client.Del(ctx, editorsKey, idsKey, legacyKey).Err(); err != nil {
		return err
	}
	for _, editor := range editors {
		if editor.userLogin != "" {
			if err := client.SAdd(ctx, editorsKey, editor.userLogin).Err(); err != nil {
				return err
			}
		}
		if editor.userID != "" {
			if err := client.SAdd(ctx, idsKey, editor.userID).Err(); err != nil {
				return err
			}
		}
	}
	if err := client.Expire(ctx, editorsKey, editorsRoleCacheTTL).Err(); err != nil && !errors.Is(err, redis.Nil) {
		return err
	}
	if err := client.Expire(ctx, idsKey, editorsRoleCacheTTL).Err(); err != nil && !errors.Is(err, redis.Nil) {
		return err
	}
	return nil
}

func (o *operationsBackend) logOpError(ctx context.Context, function, channelID string, err error) {
	if o == nil || o.env == nil || o.env.Log == nil || err == nil {
		return
	}
	_ = o.env.Log.Log(handlerContext(ctx), platform.LogLevelError, "", function, map[string]any{
		"function":  function,
		"channelID": channelID,
		"error":     err.Error(),
	}, platform.LogOptions{Destination: platform.LogDestinationBoth, ChannelID: channelID})
}

func (o *operationsBackend) logRetry(level, message string, fields map[string]any) {
	if o == nil || o.env == nil || o.env.Log == nil {
		return
	}
	_ = o.env.Log.Log(context.Background(), level, "", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationBoth,
		ChannelID:   doc.String(fields, "channelID"),
	})
}

func truthyValue(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case float32:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return true
	}
}

var _ streams.OperationsDependencies = (*operationsBackend)(nil)
