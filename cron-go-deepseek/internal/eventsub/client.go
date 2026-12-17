package eventsub

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/doc"
	"dimacron/internal/integrations/twitch"
	"dimacron/internal/platform"
)

const (
	webhookCallbackURL = "https://subscriptions.domdimabot.com/eventsub"

	streamerPermissionsMessage = "[⚠️] Streamer does not have valid permissions to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]"
	streamerTokenMessage       = "[⚠️] Streamer does not have valid permissions token to access this feature, please reauthorize streamer again in https://domdimabot.com [/⚠️]"

	eventsubSecretMissingError   = "EventSub secret is not configured"
	eventsubSecretMissingMessage = "TWITCH_EVENTSUB_SECRET is not set"
	appCredentialsError          = "Error getting Twitch app credentials"
	appCredentialsMessage        = "An app access token and client ID are required"
	listCredentialsError         = "Twitch app credentials are not configured"
	listCredentialsMessage       = "Unable to list EventSub subscriptions without an app token and client ID"
)

// Client performs Twitch EventSub list/subscribe/unsubscribe/migration
// operations and reconciliation over a Repository.
type Client struct {
	Twitch   platform.Twitch
	Store    Repository
	Accounts AccountDirectory
	Vars     platform.Vars
	Clock    platform.Clock
	Log      platform.Logger
}

// NewClient wires a Client from the platform environment and repository.
func NewClient(env *platform.Env, store Repository) *Client {
	client := &Client{Store: store}
	if env != nil {
		client.Twitch = env.Twitch
		client.Vars = env.Vars
		client.Clock = env.Clock
		client.Log = env.Log
		if accounts, ok := env.Twitch.(AccountDirectory); ok {
			client.Accounts = accounts
		}
	}
	if client.Vars == nil {
		client.Vars = platform.OSVars{}
	}
	if client.Clock == nil {
		client.Clock = platform.RealClock{}
	}
	return client
}

func (c *Client) vars() platform.Vars {
	if c != nil && c.Vars != nil {
		return c.Vars
	}
	return platform.OSVars{}
}

func (c *Client) now() time.Time {
	if c != nil && c.Clock != nil {
		return c.Clock.Now()
	}
	return time.Now()
}

func (c *Client) sleep(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if c != nil && c.Clock != nil {
		return c.Clock.Sleep(ctx, delay)
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	if ctx == nil {
		<-timer.C
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *Client) logError(ctx context.Context, message string, fields map[string]any) {
	if c == nil || c.Log == nil {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	_ = c.Log.Log(ctx, platform.LogLevelError, "eventsub_reconciliation", message, fields, platform.LogOptions{
		Destination: platform.LogDestinationConsole,
	})
}

func isAuthError(err error) bool {
	var authErr *twitch.AuthError
	return errors.As(err, &authErr)
}

func (c *Client) loadStreamerAccount(ctx context.Context, channelID string) (*twitch.Account, *OperationError, error) {
	if c == nil || c.Accounts == nil {
		return nil, &OperationError{Error: "Streamer not found", Message: "Streamer not found", Status: 404}, nil
	}
	account, err := c.Accounts.GetTwitchAccountByID(ctx, channelID)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		account = nil
	}
	if account == nil {
		return nil, &OperationError{Error: "Streamer not found", Message: "Streamer not found", Status: 404}, nil
	}
	return account, nil, nil
}

func (c *Client) validateStreamerHeader(ctx context.Context, account *twitch.Account, channelID string) (*OperationError, error) {
	if account.HasPermissions != "true" {
		return &OperationError{
			Error:   "Failed to get streamer header",
			Message: streamerPermissionsMessage,
			Status:  500,
		}, nil
	}
	token, err := c.Accounts.GetAccountTokenByID(ctx, channelID, "twitch", "")
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		token = ""
	}
	if token == "" {
		return &OperationError{
			Error:   "Failed to get streamer header",
			Message: streamerTokenMessage,
			Status:  500,
		}, nil
	}
	return nil, nil
}

// Subscribe mirrors subscribeTwitchEvent. Handled provider/account failures
// are returned in SubscribeResult.Error; transport, decode and database
// failures return a Go error.
func (c *Client) Subscribe(
	ctx context.Context,
	channelID, typ, version string,
	condition map[string]any,
	config map[string]any,
	options SubscribeOptions,
) (SubscribeResult, error) {
	if c.vars().Get("TWITCH_EVENTSUB_SECRET") == "" {
		return SubscribeResult{Error: &OperationError{
			Error:   eventsubSecretMissingError,
			Message: eventsubSecretMissingMessage,
			Status:  500,
		}}, nil
	}
	if condition == nil {
		condition = map[string]any{}
	}

	account, opErr, err := c.loadStreamerAccount(ctx, channelID)
	if err != nil {
		return SubscribeResult{}, err
	}
	if opErr != nil {
		return SubscribeResult{Error: opErr}, nil
	}

	if !options.IgnoreExisting {
		existing, err := c.findExistingEventsub(ctx, channelID, typ, version, condition)
		if err != nil {
			return SubscribeResult{}, err
		}
		if existing != nil && doc.String(existing, "id") != "" {
			return SubscribeResult{Response: ToEventsubResponse(existing)}, nil
		}
	}

	if !options.AppAuthOnly {
		headerErr, err := c.validateStreamerHeader(ctx, account, channelID)
		if err != nil {
			return SubscribeResult{}, err
		}
		if headerErr != nil {
			return SubscribeResult{Error: headerErr}, nil
		}
	}

	if c.vars().Get("CLIENT_ID") == "" {
		return SubscribeResult{Error: &OperationError{
			Error:   appCredentialsError,
			Message: appCredentialsMessage,
			Status:  500,
		}}, nil
	}
	if c.Twitch == nil {
		return SubscribeResult{}, errors.New("eventsub: Twitch integration is not configured")
	}
	secret := c.vars().Get("TWITCH_EVENTSUB_SECRET")
	body := map[string]any{
		"type":      typ,
		"version":   version,
		"condition": condition,
		"transport": map[string]any{
			"method":   "webhook",
			"callback": webhookCallbackURL,
			"secret":   secret,
		},
	}
	response, err := c.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		http.MethodPost, "eventsub/subscriptions", nil, body)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return SubscribeResult{}, ctx.Err()
		}
		if isAuthError(err) {
			return SubscribeResult{Error: &OperationError{
				Error:   appCredentialsError,
				Message: appCredentialsMessage,
				Status:  500,
			}}, nil
		}
		return SubscribeResult{}, err
	}

	payload, err := decodeJSONObject(response.Body)
	if err != nil {
		return SubscribeResult{}, err
	}
	if response.Status == 0 {
		response.Status = http.StatusBadGateway
	}
	data := arrayValues(doc.Get(payload, "data"))
	var first map[string]any
	if len(data) > 0 {
		first = doc.Map(data[0])
	}
	if response.Status < 200 || response.Status >= 300 || jsTruthy(doc.Get(payload, "error")) || len(data) == 0 || first == nil {
		errorText := jsStringValue(doc.Get(payload, "error"))
		if errorText == "" {
			errorText = fmt.Sprintf("Twitch returned HTTP %d", response.Status)
		}
		message := jsStringValue(doc.Get(payload, "message"))
		if message == "" {
			message = errorText
		}
		c.logError(ctx, fmt.Sprintf("Error subscribing to %s for %s: %s", typ, channelID, errorText), nil)
		return SubscribeResult{Error: &OperationError{Error: errorText, Message: message, Status: response.Status}}, nil
	}

	conditionValue := doc.Map(first, "condition")
	transportValue := doc.Map(first, "transport")
	eventsubPayload := map[string]any{
		"id":         doc.String(first, "id"),
		"status":     doc.String(first, "status"),
		"type":       doc.String(first, "type"),
		"version":    doc.String(first, "version"),
		"condition":  conditionValue,
		"created_at": doc.String(first, "created_at"),
		"transport":  transportValue,
		"cost":       doc.Float(first, "cost"),
		"channel":    account.Name,
		"channelID":  channelID,
	}
	for key, value := range config {
		eventsubPayload[key] = value
	}
	saved, err := c.Store.UpsertRemote(ctx, doc.String(first, "id"), eventsubPayload)
	if err != nil {
		return SubscribeResult{}, err
	}
	source := saved
	if source == nil {
		source = eventsubPayload
	}
	return SubscribeResult{Response: ToEventsubResponse(source)}, nil
}

func (c *Client) findExistingEventsub(ctx context.Context, channelID, typ, version string, condition map[string]any) (map[string]any, error) {
	conditionKey := SerializeCondition(condition)
	existing, err := c.Store.FindByChannelTypeVersion(ctx, channelID, typ, version)
	if err != nil {
		return nil, err
	}
	for _, item := range existing {
		conditionValue := conditionMapForDocument(item)
		if SerializeCondition(conditionValue) == conditionKey {
			return item, nil
		}
	}
	return nil, nil
}

// Unsubscribe mirrors unsubscribeTwitchEvent. 204 and 404 delete the local
// document and count as success.
func (c *Client) Unsubscribe(ctx context.Context, id string) (UnsubscribeResult, error) {
	if c.vars().Get("CLIENT_ID") == "" {
		return UnsubscribeResult{Error: appCredentialsError, Message: appCredentialsMessage, Status: 500}, nil
	}
	if c.Twitch == nil {
		return UnsubscribeResult{}, errors.New("eventsub: Twitch integration is not configured")
	}
	query := url.Values{"id": []string{id}}
	response, err := c.Twitch.Helix(ctx, platform.TwitchAuth{Kind: platform.TwitchAuthApp},
		http.MethodDelete, "eventsub/subscriptions", query, nil)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return UnsubscribeResult{}, ctx.Err()
		}
		if isAuthError(err) {
			return UnsubscribeResult{Error: appCredentialsError, Message: appCredentialsMessage, Status: 500}, nil
		}
		return UnsubscribeResult{}, err
	}
	if response.Status == http.StatusNoContent || response.Status == http.StatusNotFound {
		if err := c.Store.DeleteByID(ctx, id); err != nil {
			return UnsubscribeResult{}, err
		}
		return UnsubscribeResult{OK: true, Status: response.Status}, nil
	}
	payload, err := decodeJSONObject(response.Body)
	if err != nil {
		return UnsubscribeResult{}, err
	}
	providerError := jsStringValue(doc.Get(payload, "error"))
	providerMessage := jsStringValue(doc.Get(payload, "message"))
	errorMessage := providerMessage
	if errorMessage == "" {
		errorMessage = providerError
	}
	if errorMessage == "" {
		errorMessage = fmt.Sprintf("Twitch returned HTTP %d", response.Status)
	}
	errorText := providerError
	if errorText == "" {
		errorText = "Failed to unsubscribe EventSub"
	}
	c.logError(ctx, fmt.Sprintf("Error unsubscribing to %s: %s", id, errorMessage), nil)
	return UnsubscribeResult{Error: errorText, Message: errorMessage, Status: response.Status}, nil
}

// ToEventsubResponse mirrors toEventsubResponse's exact fields and defaults.
func ToEventsubResponse(raw map[string]any) map[string]any {
	if raw == nil {
		raw = map[string]any{}
	}
	condition := doc.Map(raw, "condition")
	if condition == nil {
		condition = map[string]any{}
	}
	transport := doc.Map(raw, "transport")
	if transport == nil {
		transport = map[string]any{"method": "", "callback": ""}
	}
	cheerTiers := doc.Array(raw, "cheerTiers")
	if cheerTiers == nil {
		cheerTiers = []any{}
	}
	response := map[string]any{
		"id":                 doc.String(raw, "id"),
		"status":             doc.String(raw, "status"),
		"type":               RaidConfigType(doc.String(raw, "type"), condition),
		"version":            doc.String(raw, "version"),
		"condition":          condition,
		"created_at":         doc.String(raw, "created_at"),
		"transport":          transport,
		"cost":               doc.Float(raw, "cost"),
		"channel":            doc.String(raw, "channel"),
		"channelID":          doc.String(raw, "channelID"),
		"enabled":            jsTruthy(doc.Get(raw, "enabled")),
		"message":            doc.String(raw, "message"),
		"endMessage":         doc.String(raw, "endMessage"),
		"endEnabled":         jsTruthy(doc.Get(raw, "endEnabled")),
		"minViewers":         doc.Float(raw, "minViewers"),
		"temporalBanMessage": doc.String(raw, "temporalBanMessage"),
		"clipEnabled":        jsTruthy(doc.Get(raw, "clipEnabled")),
		"delay":              doc.Float(raw, "delay"),
		"cheerTiers":         cheerTiers,
		"todayFollows":       doc.Get(raw, "todayFollows"),
	}
	if id := objectIDString(doc.Get(raw, "_id")); id != "" {
		response["_id"] = id
	}
	return response
}

func objectIDString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case bson.ObjectID:
		if typed.IsZero() {
			return ""
		}
		return typed.Hex()
	case string:
		return typed
	case *bson.ObjectID:
		if typed == nil || typed.IsZero() {
			return ""
		}
		return typed.Hex()
	default:
		if !jsTruthy(value) {
			return ""
		}
		return fmt.Sprint(value)
	}
}
