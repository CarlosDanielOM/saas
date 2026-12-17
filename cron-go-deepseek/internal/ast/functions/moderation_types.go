package functions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	moderationBotAccountID       = "698614112"
	moderationMaxTimeoutSeconds  = int64(604800)
	moderationMaxTempRoleDays    = int64(365)
	moderationDayMillis          = int64(24 * 60 * 60 * 1000)
	moderationRemodQueueKey      = "twitch:moderation:banmod:restore:queue"
	moderationRemodDataKeyPrefix = "twitch:moderation:banmod:restore:data:"
	moderationRemodTTLSeconds    = moderationMaxTimeoutSeconds + 86400
	moderationTempRoleTTLSeconds = int64(7200)
)

const (
	moderationUserNotFound = "User not found"
	moderationInternalErr  = "Internal server error"
)

var moderationUserLevelRequirements = map[string]int{
	"ban":        7,
	"vip":        7,
	"unvip":      7,
	"mod":        8,
	"unmod":      8,
	"clear.chat": 7,
	"emoteonly":  7,
	"permit":     7,
}

type moderationDaysState int

const (
	moderationDaysNone moderationDaysState = iota
	moderationDaysValid
	moderationDaysInvalid
)

type moderationTimeoutState int

const (
	moderationTimeoutNull moderationTimeoutState = iota
	moderationTimeoutValid
	moderationTimeoutInvalid
)

type moderationUserData struct {
	ID          string
	Login       string
	DisplayName string
}

type moderationUserLookupResult struct {
	Error   bool
	Message string
	Status  int
	Data    *moderationUserData
}

type moderationChannelResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

type moderationAddModeratorResult struct {
	Status  int
	Message string
	Error   string
	Type    string
}

type moderationBanResult struct {
	Error              bool
	Message            string
	Status             int
	Type               string
	Data               map[string]any
	RateLimitRemaining *float64
	RateLimitResetAt   *float64
	RetryAfterMs       *float64
}

type moderationWarnResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

type moderationEmoteSettingsResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Data    bool
}

type moderationSetEmotesResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Data    map[string]any
}

type moderationSentChatData struct {
	MessageID string
	IsSent    *bool
	Raw       map[string]any
}

type moderationSendChatResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Data    *moderationSentChatData
}

type moderationPinnedMessage struct {
	MessageID string
	Raw       map[string]any
}

type moderationPinnedListResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
	Data    []moderationPinnedMessage
}

type moderationPinnedMutationResult struct {
	Error   bool
	Message string
	Status  int
	Type    string
}

type moderationModeratorEntry struct {
	UserID    string `json:"user_id"`
	UserLogin string `json:"user_login"`
	UserName  string `json:"user_name"`
}

type moderationModeratorsCache struct {
	Error        bool                       `json:"error"`
	Message      string                     `json:"message"`
	Data         []moderationModeratorEntry `json:"data"`
	IDs          []string                   `json:"ids"`
	Logins       []string                   `json:"logins"`
	DisplayNames []string                   `json:"displayNames"`
}

type moderationModeratorsResult struct {
	Error        bool
	Message      string
	Status       int
	Data         []moderationModeratorEntry
	IDs          []string
	Logins       []string
	DisplayNames []string
}

type moderationModeratorStatus struct {
	Error       bool
	IsModerator bool
	Message     string
}

type moderationLoginMapping struct {
	Login string
	ID    string
}

func moderationLog(ctx context.Context, env *platform.Env, level, worker, message string, fields map[string]any, destination, channelID string) {
	if env == nil || env.Log == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opt := platform.LogOptions{ChannelID: channelID}
	if destination != "" {
		opt.Destination = destination
	}
	_ = env.Log.Log(ctx, level, worker, message, fields, opt)
}

func moderationActionError(ctx context.Context, env *platform.Env, worker, message string, fields map[string]any, channelID string) {
	moderationLog(ctx, env, platform.LogLevelError, worker, message, fields, platform.LogDestinationBoth, channelID)
}

func moderationNow(env *platform.Env) time.Time {
	if env != nil && env.Clock != nil {
		return env.Clock.Now()
	}
	return time.Now()
}

func moderationNowMs(env *platform.Env) int64 {
	return moderationNow(env).UnixMilli()
}

func moderationTruthyString(value any) string {
	if !Truthy(value) {
		return ""
	}
	return ValueString(value)
}

func moderationNormalizeLogin(value any) string {
	text := strings.TrimSpace(moderationTruthyString(value))
	text = strings.TrimLeft(text, "@")
	return strings.ToLower(text)
}

func moderationNormalizePermitLogin(raw string) string {
	text := strings.TrimSpace(raw)
	text = strings.TrimLeft(text, "@")
	return strings.ToLower(text)
}

func moderationParseTargetAndDays(args []ast.Value, fallback string) (string, *string) {
	if len(args) > 0 {
		user := moderationNormalizeLogin(args[0])
		if len(args) > 1 && args[1] != nil {
			raw := strings.TrimSpace(ValueString(args[1]))
			return user, &raw
		}
		return user, nil
	}
	parts := strings.Fields(strings.TrimSpace(fallback))
	user := ""
	if len(parts) > 0 {
		user = moderationNormalizeLogin(parts[0])
	}
	if len(parts) > 1 {
		raw := parts[1]
		return user, &raw
	}
	return user, nil
}

func moderationParseDurationDays(raw *string) (int64, moderationDaysState) {
	if raw == nil || *raw == "" {
		return 0, moderationDaysNone
	}
	parsed, ok := ParseIntPrefix(strings.TrimSpace(*raw))
	if !ok || parsed < 1 || parsed > moderationMaxTempRoleDays {
		return 0, moderationDaysInvalid
	}
	return parsed, moderationDaysValid
}

func moderationParseTimeoutSeconds(raw any) (int64, moderationTimeoutState) {
	if raw == nil {
		return 0, moderationTimeoutNull
	}
	if strings.TrimSpace(ValueString(raw)) == "" {
		return 0, moderationTimeoutNull
	}
	number, ok := ParseJavascriptNumber(raw)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) || number != math.Trunc(number) ||
		number <= 0 || number > float64(moderationMaxTimeoutSeconds) {
		return 0, moderationTimeoutInvalid
	}
	return int64(number), moderationTimeoutValid
}

func moderationParseBooleanFlag(raw any) *bool {
	if raw == nil {
		return nil
	}
	normalized := strings.ToLower(strings.TrimSpace(ValueString(raw)))
	switch normalized {
	case "true":
		value := true
		return &value
	case "false":
		value := false
		return &value
	default:
		return nil
	}
}

func moderationUsageError(reason string) string {
	return fmt.Sprintf("Usage error: %s. Use $(ban.mod user seconds true|false). Seconds must be a positive integer between 1 and %d.", reason, moderationMaxTimeoutSeconds)
}

func moderationDenyIfBelowLevel(commandName string, ctx *ast.Context) string {
	if ctx == nil || !ctx.EnforceFunctionPermissions {
		return ""
	}
	required, ok := moderationUserLevelRequirements[commandName]
	if !ok {
		return ""
	}
	actual := ctx.UserLevel
	if actual == 0 {
		actual = 1
	}
	if actual >= required {
		return ""
	}
	return ast.BuildPermissionDeniedMessage(commandName, required, actual)
}

func moderationShouldRemoveModerator(status moderationModeratorStatus) bool {
	return !status.Error && status.IsModerator
}

func moderationCanUseTemporaryRoles(plan ast.Plan) bool {
	return plan == ast.PlanPremium || plan == ast.PlanPro
}

func moderationJoinTrimmed(args []ast.Value) string {
	if len(args) == 0 {
		return ""
	}
	return strings.TrimSpace(JoinArgs(args, 0))
}

func moderationArgsOrArgument(args []ast.Value, fallback string) string {
	if len(args) > 0 {
		joined := JoinArgs(args, 0)
		if joined != "" {
			return joined
		}
	}
	return fallback
}

func moderationRoleExpiration(now time.Time, days int64) (time.Time, map[string]any, map[string]any) {
	expireTimestamp := now.Add(time.Duration(days*moderationDayMillis) * time.Millisecond)
	expireDate := map[string]any{
		"day":   expireTimestamp.Day(),
		"month": int(expireTimestamp.Month()) - 1,
		"year":  expireTimestamp.Year(),
	}
	date := map[string]any{
		"day":   now.Day(),
		"month": int(now.Month()) - 1,
		"year":  now.Year(),
	}
	return expireTimestamp, expireDate, date
}

func moderationMarshalJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	out := buffer.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return append([]byte(nil), out...), nil
}

func moderationDecodeJSON(body []byte) (any, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("empty response")
	}
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		return nil, err
	}
	return value, nil
}

// moderationDecodeObject mirrors reading JSON from fetch and accessing fields
// on the result: invalid JSON and JSON null fail; other valid JSON values
// behave as objects with missing properties.
func moderationDecodeObject(body []byte) (map[string]any, bool) {
	value, err := moderationDecodeJSON(body)
	if err != nil || value == nil {
		return nil, false
	}
	if object, ok := value.(map[string]any); ok {
		return object, true
	}
	return map[string]any{}, true
}

func moderationDecodeJSONOrEmpty(body []byte) map[string]any {
	value, err := moderationDecodeJSON(body)
	if err != nil {
		return map[string]any{}
	}
	if value == nil {
		return nil
	}
	if object, ok := value.(map[string]any); ok {
		return object
	}
	return map[string]any{}
}

func moderationJSONStatus(object map[string]any) (int, bool) {
	raw, exists := object["status"]
	if !exists || raw == nil {
		return 0, false
	}
	number, ok := ParseJavascriptNumber(raw)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) || number != math.Trunc(number) {
		return 0, false
	}
	return int(number), true
}

func moderationErrorField(object map[string]any) string {
	raw, ok := object["error"]
	if !ok || raw == nil {
		return ""
	}
	if text, ok := raw.(string); ok {
		return text
	}
	if Truthy(raw) {
		return ValueString(raw)
	}
	return ""
}

func moderationMessageField(object map[string]any) string {
	return doc.String(object, "message")
}

func moderationStatusText(status int) string {
	return strings.TrimSpace(http.StatusText(status))
}

func moderationJSONMessageOr(object map[string]any, fallback string) string {
	if message := moderationMessageField(object); message != "" {
		return message
	}
	return fallback
}

func moderationRandomBase36(length int) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	if length <= 0 {
		return ""
	}
	out := make([]byte, length)
	random := make([]byte, length)
	if _, err := rand.Read(random); err != nil {
		now := time.Now().UnixNano()
		for i := range random {
			random[i] = byte(now >> (uint(i%8) * 8))
		}
	}
	for i := range out {
		out[i] = alphabet[int(random[i])%len(alphabet)]
	}
	return string(out)
}

func moderationCacheClient(ctx context.Context, env *platform.Env, caller string) (redis.UniversalClient, error) {
	if env == nil || env.Cache == nil {
		return nil, errors.New("cache adapter is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	client, err := env.Cache.Client(ctx, caller)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("cache client is unavailable")
	}
	return client, nil
}

func moderationDatabase(ctx context.Context, env *platform.Env, caller string) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("MongoDB adapter is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := env.Mongo.Database(ctx, caller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("MongoDB database is unavailable")
	}
	return db, nil
}

func moderationQuery(pairs ...string) url.Values {
	values := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		values.Set(pairs[i], pairs[i+1])
	}
	return values
}

func moderationInt64Pointer(value int64) *int64 {
	copy := value
	return &copy
}

func moderationRuneSlice(text string, max int) string {
	if max < 0 || utf8.RuneCountInString(text) <= max {
		return text
	}
	runes := []rune(text)
	return string(runes[:max])
}

func moderationJSArraySpliceRemove(values []string, index int) []string {
	if len(values) == 0 {
		return values
	}
	if index < 0 {
		index = len(values) + index
	}
	if index < 0 {
		index = 0
	}
	if index >= len(values) {
		return values
	}
	return append(values[:index], values[index+1:]...)
}

func moderationEntrySpliceRemove(values []moderationModeratorEntry, index int) []moderationModeratorEntry {
	if len(values) == 0 {
		return values
	}
	if index < 0 {
		index = len(values) + index
	}
	if index < 0 {
		index = 0
	}
	if index >= len(values) {
		return values
	}
	return append(values[:index], values[index+1:]...)
}

func moderationRedisZAdd(client redis.UniversalClient, ctx context.Context, key string, score float64, member string) error {
	return client.ZAdd(ctx, key, redis.Z{Score: score, Member: member}).Err()
}

func moderationMongoUpdateOne(ctx context.Context, collection *mongo.Collection, filter, update bson.M) error {
	_, err := collection.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	return err
}

func moderationFilterByChannelUser(channelID, userID string) bson.M {
	return bson.M{"channelID": channelID, "userID": userID}
}

func moderationVIPUpdate(channelID, userID, username, channelName string, days int64, now time.Time) bson.M {
	expireTimestamp, expireDate, date := moderationRoleExpiration(now, days)
	_ = channelID
	_ = userID
	return bson.M{
		"$set": bson.M{
			"username":        username,
			"channel":         channelName,
			"duration":        days,
			"vip":             true,
			"expireDate":      expireDate,
			"expireTimestamp": expireTimestamp,
			"date":            date,
		},
		"$setOnInsert": bson.M{
			"createdAt": now,
		},
	}
}

func moderationTemporaryModeratorUpdate(channelID, userID, username, channelName string, days int64, expireTimestamp, now time.Time) bson.M {
	_ = channelID
	_ = userID
	return bson.M{
		"$set": bson.M{
			"username":        username,
			"channel":         channelName,
			"durationDays":    days,
			"expireTimestamp": expireTimestamp,
		},
		"$setOnInsert": bson.M{
			"createdAt": now,
		},
	}
}

func moderationSaveVIP(ctx context.Context, env *platform.Env, channelID, userID, username, channelName string, days int64, now time.Time) error {
	db, err := moderationDatabase(ctx, env, "AST parser")
	if err != nil {
		return err
	}
	return moderationMongoUpdateOne(ctx, db.Collection("vips"),
		moderationFilterByChannelUser(channelID, userID),
		moderationVIPUpdate(channelID, userID, username, channelName, days, now))
}

func moderationSaveTemporaryModerator(ctx context.Context, env *platform.Env, channelID, userID, username, channelName string, days int64, expireTimestamp, now time.Time) error {
	db, err := moderationDatabase(ctx, env, "AST parser")
	if err != nil {
		return err
	}
	return moderationMongoUpdateOne(ctx, db.Collection("temporary_moderators"),
		moderationFilterByChannelUser(channelID, userID),
		moderationTemporaryModeratorUpdate(channelID, userID, username, channelName, days, expireTimestamp, now))
}

func moderationSecondsUntil(from, to int64) int64 {
	if to <= from {
		return 0
	}
	// Math.ceil((expiresAt - now) / 1000) for positive millisecond deltas.
	return (to - from + 999) / 1000
}

func moderationIntString(value int64) string {
	return strconv.FormatInt(value, 10)
}
