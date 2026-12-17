package functions

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	communityPetUsersCollection         = "users"
	communityPetSettingsCollection      = "pet_settings"
	communityPetRequestsCollection      = "pet_requests"
	communityPetRuntimesCollection      = "pet_runtimes"
	communityPetAssetsCollection        = "asset_libraries"
	communityPetPersonalitiesCollection = "channelaipersonalities"
	communityPetReadinessCollection     = "pet_readiness"
	communityPetOAuthCollection         = "oauth_sessions"
	communityPetTTSSettingsCollection   = "channel_tts_settings"
	communityPetWakeChannel             = "pet:runtime:wake:v1"
	communityPetDefaultQueueSize        = int64(5)
	communityPetQueueWaitMs             = int64(10 * 60 * 1000)
	communityPetRequestRetentionMs      = int64(7 * 24 * 60 * 60 * 1000)
	communityPetMongoCaller             = "pets"
	communityPetTTSCaller               = "pet-tts-lane"
	communityPetWakeCaller              = "pet-wakeups"
	communityPetMaxQueueWaiting         = int64(20)
	communityPetMaxTextRunes            = 2000
	communityPetMaxSamples              = 500
)

const communityPetTTSEnqueueLua = `-- DIMA032_ENQUEUE
local session = redis.call('GET', KEYS[3])
local item = cjson.decode(ARGV[1])
item.queueSession = session or cjson.null
redis.call('SET', KEYS[2], cjson.encode(item))
redis.call('ZADD', KEYS[1], ARGV[2], ARGV[3])
return session or ''`

var (
	communityPetChannelPattern    = regexp.MustCompile(`^[0-9]{1,30}$`)
	communityPetOwnerIDPattern    = regexp.MustCompile(`^[a-f0-9]{24}$`)
	communityPetVoiceAllowedMimes = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}
	communityPetTerminalStatuses  = map[string]bool{"completed": true, "cancelled": true, "failed": true, "expired": true}
)

type communityPetError struct {
	Code   string
	Status int
}

func (e *communityPetError) Error() string {
	if e == nil {
		return ""
	}
	return e.Code
}

func communityPetFail(code string, status int) *communityPetError {
	if status == 0 {
		status = 400
	}
	return &communityPetError{Code: code, Status: status}
}

type communityPetBadge struct {
	SetID string `json:"set_id"`
	ID    string `json:"id"`
	Info  string `json:"info"`
}

type communityPetActorChat struct {
	Login   string              `json:"login"`
	Message string              `json:"message"`
	Badges  []communityPetBadge `json:"badges"`
}

type communityPetActor struct {
	UserID      string                 `json:"userId"`
	DisplayName string                 `json:"displayName"`
	Chat        *communityPetActorChat `json:"chat,omitempty"`
}

type communityPetOrigin struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	OccurredAt string `json:"occurredAt"`
	SessionID  string `json:"sessionId,omitempty"`
}

type communityPetInput struct {
	ChannelID  string
	Operation  string
	Text       string
	ActionKey  string
	Origin     communityPetOrigin
	Actor      communityPetActor
	EmoteNames []string
}

type communityPetOutcome struct {
	RequestID string `json:"requestId"`
	Status    string `json:"status"`
}

type communityPetPayloadActor struct {
	UserID      string `json:"userId"`
	DisplayName string `json:"displayName"`
}

type communityPetPayloadChat struct {
	Login   string              `json:"login"`
	Message string              `json:"message"`
	Badges  []communityPetBadge `json:"badges"`
}

type communityPetPayload struct {
	Operation  string                   `json:"operation"`
	Text       string                   `json:"text"`
	Actor      communityPetPayloadActor `json:"actor"`
	OccurredAt string                   `json:"occurredAt"`
	Chat       *communityPetPayloadChat `json:"chat,omitempty"`
	SessionID  string                   `json:"sessionId,omitempty"`
}

type communityPetSettings struct {
	Enabled            bool
	TTSEnabled         bool
	SourcesIndependent bool
	Behavior           struct {
		RespondToChat   bool
		RespondToEvents bool
		CooldownSeconds int64
		MaxReplyLength  int64
		QueueSize       int64
		AskLane         string
	}
	Appearance struct {
		Kind           string
		IdleAssetID    string
		TalkingAssetID string
	}
	Playback struct {
		Target      string
		VTSessionID string
	}
	Personality struct {
		Source    string
		ProfileID string
		Prompt    string
	}
	TTS struct {
		Enabled  bool
		Provider string
		Language string
		Voice    string
	}
}

type communityPetRuntimeInfo struct {
	Enabled bool
	Issues  []string
}

type communityPetConfig struct {
	Revision int64
	Settings communityPetSettings
	Runtime  communityPetRuntimeInfo
}

type communityPetLease struct {
	LeaseID      string
	HolderPeerID string
	ExpiresAt    time.Time
}

type communityPetRuntimeRecord struct {
	ID              string
	ChannelID       string
	Generation      int64
	HasGeneration   bool
	ActiveRequestID *string
	Lease           *communityPetLease
	LastAcceptedAt  *time.Time
}

type communityPetRequest struct {
	ID               string
	OwnerID          string
	ChannelID        string
	Operation        string
	Text             string
	ActionKey        string
	PayloadHash      string
	Status           string
	ErrorCode        string
	Lane             string
	TTSSpeechID      string
	Admitted         bool
	Generation       int64
	SettingsRevision int64
	Version          int64
	Origin           communityPetOrigin
	Actor            communityPetActor
	EmoteNames       []string
	CreatedAt        time.Time
	PhaseDeadline    time.Time
	ExpiresAt        time.Time
}

func communityPetCleanEmoteNames(names []string) []string {
	if names == nil {
		return nil
	}
	seen := make(map[string]struct{})
	clean := make([]string, 0, len(names))
	for _, name := range names {
		if strings.TrimSpace(name) == "" || communityRuneLen(name) > 100 {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		clean = append(clean, name)
		if len(clean) >= 200 {
			break
		}
	}
	if len(clean) == 0 {
		return nil
	}
	return clean
}

func communityPetPayloadHash(input communityPetInput, desktop bool) string {
	badges := make([]communityPetBadge, 0)
	var chat *communityPetPayloadChat
	if input.Actor.Chat != nil {
		badges = append(badges, input.Actor.Chat.Badges...)
		chat = &communityPetPayloadChat{
			Login:   input.Actor.Chat.Login,
			Message: input.Actor.Chat.Message,
			Badges:  badges,
		}
	}
	payload := communityPetPayload{
		Operation:  input.Operation,
		Text:       input.Text,
		Actor:      communityPetPayloadActor{UserID: input.Actor.UserID, DisplayName: input.Actor.DisplayName},
		OccurredAt: input.Origin.OccurredAt,
		Chat:       chat,
	}
	if desktop {
		payload.SessionID = input.Origin.SessionID
	}
	return communitySHA256Hex(communityJSONStringify(payload))
}

func communityPetSpeechID() string {
	var b [13]byte
	if _, err := rand.Read(b[:]); err != nil {
		raw := strings.ToUpper(strings.ReplaceAll(communityUUID(), "-", ""))
		if len(raw) >= 13 {
			return raw[:13]
		}
		return "0000000000000"
	}
	const alphabet = "0123456789ABCDEF"
	out := make([]byte, 13)
	for i := range out {
		out[i] = alphabet[int(b[i])%len(alphabet)]
	}
	return string(out)
}

func communityPetDatabase(ctx context.Context, env *platform.Env) (*mongo.Database, error) {
	if env == nil || env.Mongo == nil {
		return nil, errors.New("MongoDB adapter is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := env.Mongo.Database(ctx, communityPetMongoCaller)
	if err != nil {
		return nil, err
	}
	if db == nil {
		return nil, errors.New("MongoDB database is unavailable")
	}
	return db, nil
}

func communityPetValidOriginDate(value string) bool {
	_, ok := communityParseDate(value)
	return ok
}

func communityPetValidateInput(input communityPetInput) error {
	if !communityPetChannelPattern.MatchString(input.ChannelID) ||
		(input.Operation != "talk" && input.Operation != "ask") ||
		strings.TrimSpace(input.Text) == "" || communityRuneLen(input.Text) > communityPetMaxTextRunes ||
		(input.Origin.Kind != "chat-command" && input.Origin.Kind != "twitch-event" && input.Origin.Kind != "oauth_desktop") ||
		strings.TrimSpace(input.Origin.ID) == "" || communityRuneLen(input.Origin.ID) > 200 ||
		!communityPetValidOriginDate(input.Origin.OccurredAt) ||
		strings.TrimSpace(input.ActionKey) == "" || communityRuneLen(input.ActionKey) > 200 ||
		input.Actor.UserID == "" || communityRuneLen(input.Actor.UserID) > 100 ||
		communityRuneLen(input.Actor.DisplayName) > 100 {
		return communityPetFail("invalid_origin", 400)
	}
	return nil
}

func communityPetDecodeActor(raw any) communityPetActor {
	actorMap := doc.Map(raw)
	actor := communityPetActor{
		UserID:      doc.String(actorMap, "userId"),
		DisplayName: doc.String(actorMap, "displayName"),
	}
	if chatMap := doc.Map(actorMap, "chat"); chatMap != nil {
		chat := &communityPetActorChat{
			Login:   doc.String(chatMap, "login"),
			Message: doc.String(chatMap, "message"),
		}
		for _, rawBadge := range doc.Array(chatMap, "badges") {
			badge := doc.Map(rawBadge)
			if badge == nil {
				continue
			}
			chat.Badges = append(chat.Badges, communityPetBadge{
				SetID: doc.String(badge, "set_id"),
				ID:    doc.String(badge, "id"),
				Info:  doc.String(badge, "info"),
			})
		}
		actor.Chat = chat
	}
	return actor
}

func communityPetDecodeRequest(raw bson.M) *communityPetRequest {
	if raw == nil {
		return nil
	}
	request := &communityPetRequest{
		ID:               doc.String(raw, "_id"),
		OwnerID:          doc.String(raw, "ownerId"),
		ChannelID:        doc.String(raw, "channelId"),
		Operation:        doc.String(raw, "operation"),
		Text:             doc.String(raw, "text"),
		ActionKey:        doc.String(raw, "actionKey"),
		PayloadHash:      doc.String(raw, "payloadHash"),
		Status:           doc.String(raw, "status"),
		ErrorCode:        doc.String(raw, "errorCode"),
		Lane:             doc.String(raw, "lane"),
		TTSSpeechID:      doc.String(raw, "ttsSpeechId"),
		Admitted:         doc.Bool(raw, "admitted"),
		Generation:       doc.Int(raw, "generation"),
		SettingsRevision: doc.Int(raw, "settingsRevision"),
		Version:          doc.Int(raw, "version"),
		Actor:            communityPetDecodeActor(raw["actor"]),
		CreatedAt:        doc.Time(raw, "createdAt"),
		PhaseDeadline:    doc.Time(raw, "phaseDeadline"),
		ExpiresAt:        doc.Time(raw, "expiresAt"),
	}
	if originMap := doc.Map(raw, "origin"); originMap != nil {
		request.Origin = communityPetOrigin{
			Kind:       doc.String(originMap, "kind"),
			ID:         doc.String(originMap, "id"),
			OccurredAt: doc.String(originMap, "occurredAt"),
			SessionID:  doc.String(originMap, "sessionId"),
		}
	}
	for _, item := range doc.Array(raw, "emoteNames") {
		if value, ok := item.(string); ok {
			request.EmoteNames = append(request.EmoteNames, value)
		}
	}
	return request
}

func communityPetDecodeRuntime(raw bson.M) *communityPetRuntimeRecord {
	if raw == nil {
		return nil
	}
	record := &communityPetRuntimeRecord{
		ID:              doc.String(raw, "_id"),
		ChannelID:       doc.String(raw, "channelId"),
		Generation:      doc.Int(raw, "generation"),
		ActiveRequestID: nil,
	}
	if rawValue, exists := raw["generation"]; exists && rawValue != nil {
		record.HasGeneration = true
	}
	if rawActive, exists := raw["activeRequestId"]; exists && rawActive != nil {
		if value, ok := rawActive.(string); ok {
			copyValue := value
			record.ActiveRequestID = &copyValue
		}
	}
	if leaseMap := doc.Map(raw, "lease"); leaseMap != nil {
		lease := &communityPetLease{
			LeaseID:      doc.String(leaseMap, "leaseId"),
			HolderPeerID: doc.String(leaseMap, "holderPeerId"),
			ExpiresAt:    doc.Time(leaseMap, "expiresAt"),
		}
		record.Lease = lease
	}
	if rawAccepted, exists := raw["lastAcceptedAt"]; exists && rawAccepted != nil {
		acceptedAt := doc.Time(raw, "lastAcceptedAt")
		if !acceptedAt.IsZero() {
			record.LastAcceptedAt = &acceptedAt
		}
	}
	return record
}

func communityPetFindRequest(ctx context.Context, db *mongo.Database, filter bson.M) (*communityPetRequest, error) {
	var raw bson.M
	err := db.Collection(communityPetRequestsCollection).FindOne(ctx, filter).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return communityPetDecodeRequest(raw), nil
}

func communityPetFindRequestByID(ctx context.Context, db *mongo.Database, id string) (*communityPetRequest, error) {
	return communityPetFindRequest(ctx, db, bson.M{"_id": id})
}

func communityPetIsTerminal(status string) bool {
	return communityPetTerminalStatuses[status]
}

func communityPetOutcomeFromRecord(record *communityPetRequest) (communityPetOutcome, error) {
	if record == nil {
		return communityPetOutcome{}, communityPetFail("admission_expired", 409)
	}
	switch record.ErrorCode {
	case "busy":
		return communityPetOutcome{}, communityPetFail("busy", 409)
	case "queue_full":
		return communityPetOutcome{}, communityPetFail("queue_full", 429)
	case "admission_expired":
		return communityPetOutcome{}, communityPetFail("admission_expired", 409)
	}
	return communityPetOutcome{RequestID: record.ID, Status: record.Status}, nil
}

func communityPetNotify(ctx context.Context, env *platform.Env, ownerID string) {
	defer func() { _ = recover() }()
	if !communityPetOwnerIDPattern.MatchString(ownerID) || env == nil || env.Cache == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	wakeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	client, err := env.Cache.Client(wakeCtx, communityPetWakeCaller)
	if err != nil || client == nil {
		return
	}
	_ = client.Publish(wakeCtx, communityPetWakeChannel, communityJSONStringify([]string{ownerID})).Err()
}

func communityPetRuntimeFor(ctx context.Context, db *mongo.Database, ownerID, channelID string) (*communityPetRuntimeRecord, error) {
	insert := bson.M{
		"channelId":       channelID,
		"generation":      1,
		"activeRequestId": nil,
		"lease":           nil,
		"notBefore":       time.Unix(0, 0).UTC(),
		"lastAcceptedAt":  nil,
		"tokenHash":       nil,
		"overlayToken":    nil,
	}
	_, err := db.Collection(communityPetRuntimesCollection).UpdateOne(
		ctx,
		bson.M{"_id": ownerID},
		bson.M{"$setOnInsert": insert},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil {
		return nil, err
	}
	var raw bson.M
	err = db.Collection(communityPetRuntimesCollection).FindOne(ctx, bson.M{"_id": ownerID}).Decode(&raw)
	if err != nil {
		return nil, err
	}
	return communityPetDecodeRuntime(raw), nil
}

func communityPetReadConfiguration(ctx context.Context, db *mongo.Database, env *platform.Env, ownerID, channelID string) (*communityPetConfig, error) {
	ownerObjectID, err := bson.ObjectIDFromHex(ownerID)
	if err != nil {
		return nil, communityPetFail("access_denied", 403)
	}
	var userRaw bson.M
	err = db.Collection(communityPetUsersCollection).FindOne(
		ctx,
		bson.M{"_id": ownerObjectID, "accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": channelID}}},
		options.FindOne().SetProjection(bson.M{"plan_tier": 1}),
	).Decode(&userRaw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, communityPetFail("access_denied", 403)
	}
	if err != nil {
		return nil, err
	}
	planTier := doc.String(userRaw, "plan_tier")
	if planTier != "premium" && planTier != "pro" {
		return nil, communityPetFail("plan_required", 403)
	}

	var settingsRaw bson.M
	err = db.Collection(communityPetSettingsCollection).FindOne(ctx, bson.M{"userId": ownerObjectID}).Decode(&settingsRaw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		settingsRaw = nil
	} else if err != nil {
		return nil, err
	}
	var personalityRaw bson.M
	err = db.Collection(communityPetPersonalitiesCollection).FindOne(ctx, bson.M{"channelID": channelID}).Decode(&personalityRaw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		personalityRaw = nil
	} else if err != nil {
		return nil, err
	}
	var runtimeRaw bson.M
	err = db.Collection(communityPetRuntimesCollection).FindOne(ctx, bson.M{"_id": ownerID}).Decode(&runtimeRaw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		runtimeRaw = nil
	} else if err != nil {
		return nil, err
	}
	runtimeRecord := communityPetDecodeRuntime(runtimeRaw)

	revision := int64(0)
	if settingsRaw != nil {
		revision = doc.Int(settingsRaw, "revision")
	}
	settingsMap := doc.Map(settingsRaw, "settings")
	if settingsMap == nil {
		settingsMap = bson.M{}
	}

	settings := communityPetDefaultSettings()
	if value, ok := settingsMap["enabled"].(bool); ok {
		settings.Enabled = value
	}
	if ttsMap := doc.Map(settingsMap, "tts"); ttsMap != nil {
		if value, ok := ttsMap["enabled"].(bool); ok {
			settings.TTSEnabled = value
		}
		if value, ok := ttsMap["provider"].(string); ok {
			settings.TTS.Provider = value
		}
		if value, ok := ttsMap["language"].(string); ok {
			settings.TTS.Language = value
		}
		if value, ok := ttsMap["voice"].(string); ok {
			settings.TTS.Voice = value
		}
	}
	if sourcesMap := doc.Map(settingsMap, "sources"); sourcesMap != nil {
		if value, ok := sourcesMap["independent"].(bool); ok {
			settings.SourcesIndependent = value
		}
	}
	if appearanceMap := doc.Map(settingsMap, "appearance"); appearanceMap != nil {
		if value, ok := appearanceMap["kind"].(string); ok {
			settings.Appearance.Kind = value
		}
		if value, ok := appearanceMap["idleAssetId"].(string); ok {
			settings.Appearance.IdleAssetID = value
		}
		if value, ok := appearanceMap["talkingAssetId"].(string); ok {
			settings.Appearance.TalkingAssetID = value
		}
	}
	if playbackMap := doc.Map(settingsMap, "playback"); playbackMap != nil {
		if value, ok := playbackMap["target"].(string); ok {
			settings.Playback.Target = value
		}
		if value, ok := playbackMap["vtsSessionId"].(string); ok {
			settings.Playback.VTSessionID = value
		}
	}
	if personalityMap := doc.Map(settingsMap, "personality"); personalityMap != nil {
		if value, ok := personalityMap["source"].(string); ok {
			settings.Personality.Source = value
		}
		if value, ok := personalityMap["profileId"].(string); ok {
			settings.Personality.ProfileID = value
		}
		if value, ok := personalityMap["prompt"].(string); ok {
			settings.Personality.Prompt = value
		}
	}
	if behaviorMap := doc.Map(settingsMap, "behavior"); behaviorMap != nil {
		if value, ok := behaviorMap["respondToChat"].(bool); ok {
			settings.Behavior.RespondToChat = value
		}
		if value, ok := behaviorMap["respondToEvents"].(bool); ok {
			settings.Behavior.RespondToEvents = value
		}
		if value, ok := behaviorMap["cooldownSeconds"]; ok {
			if parsed, valid := communityPetNumberValue(value); valid && parsed >= 0 && parsed <= 3600 {
				settings.Behavior.CooldownSeconds = int64(parsed)
			}
		}
		if value, ok := behaviorMap["maxReplyLength"]; ok {
			if parsed, valid := communityPetNumberValue(value); valid && parsed >= 30 && parsed <= 500 {
				settings.Behavior.MaxReplyLength = int64(parsed)
			}
		}
		if value, ok := behaviorMap["queueSize"]; ok {
			if parsed, valid := communityPetNumberValue(value); valid && parsed >= 1 && parsed <= 10 {
				settings.Behavior.QueueSize = int64(parsed)
			}
		}
		if value, ok := behaviorMap["askLane"].(string); ok && (value == "independent" || value == "tts") {
			settings.Behavior.AskLane = value
		}
	}
	// Saved before the queue settings existed: normalize queue defaults on read.
	if settings.Behavior.QueueSize <= 0 {
		settings.Behavior.QueueSize = communityPetDefaultQueueSize
	}
	if settings.Behavior.AskLane == "" {
		settings.Behavior.AskLane = "independent"
	}
	if settings.Behavior.CooldownSeconds < 0 {
		settings.Behavior.CooldownSeconds = 0
	}
	if settings.Behavior.MaxReplyLength < 30 {
		settings.Behavior.MaxReplyLength = 280
	}

	issues := make([]string, 0)
	if settings.SourcesIndependent && settings.Personality.Source == "profile" {
		found := false
		for _, rawProfile := range doc.Array(personalityRaw, "profiles") {
			profile := doc.Map(rawProfile)
			if profile != nil && doc.String(profile, "profileID") == settings.Personality.ProfileID {
				found = true
				break
			}
		}
		if !found {
			issues = append(issues, "personality_unavailable")
		}
	}
	if settings.Appearance.Kind == "png" {
		valid := settings.Appearance.IdleAssetID != "" && settings.Appearance.TalkingAssetID != ""
		if valid {
			for _, assetID := range []string{settings.Appearance.IdleAssetID, settings.Appearance.TalkingAssetID} {
				if !communityPetAssetUsable(ctx, db, channelID, assetID) {
					valid = false
					break
				}
			}
		}
		if !valid {
			issues = append(issues, "appearance_unavailable")
		}
	} else {
		now := communityNow(env)
		ready := false
		if runtimeRecord != nil && runtimeRecord.HasGeneration && settings.Playback.VTSessionID != "" {
			ready = communityPetSharedVTSReadiness(ctx, db, ownerID, runtimeRecord.Generation, revision, settings.Playback.VTSessionID, now)
		}
		if !ready {
			issues = append(issues, "vts_unavailable")
		}
	}

	return &communityPetConfig{
		Revision: revision,
		Settings: settings,
		Runtime: communityPetRuntimeInfo{
			Enabled: settings.Enabled && len(issues) == 0,
			Issues:  issues,
		},
	}, nil
}

func communityPetDefaultSettings() communityPetSettings {
	settings := communityPetSettings{}
	settings.TTSEnabled = true
	settings.SourcesIndependent = true
	settings.Behavior.RespondToChat = true
	settings.Behavior.RespondToEvents = true
	settings.Behavior.CooldownSeconds = 15
	settings.Behavior.MaxReplyLength = 280
	settings.Behavior.QueueSize = communityPetDefaultQueueSize
	settings.Behavior.AskLane = "independent"
	settings.Appearance.Kind = "png"
	settings.Playback.Target = "browser"
	settings.Personality.Source = "custom"
	settings.TTS.Enabled = true
	settings.TTS.Provider = "kokoro"
	settings.TTS.Language = "es"
	settings.TTS.Voice = "em_alex"
	return settings
}

func communityPetNumberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return v, true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case int:
		return float64(v), true
	case int8:
		return float64(v), true
	case int16:
		return float64(v), true
	case int32:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint:
		return float64(v), true
	case uint8:
		return float64(v), true
	case uint16:
		return float64(v), true
	case uint32:
		return float64(v), true
	case uint64:
		return float64(v), true
	default:
		return 0, false
	}
}

func communityPetAssetUsable(ctx context.Context, db *mongo.Database, channelID, assetID string) bool {
	var raw bson.M
	err := db.Collection(communityPetAssetsCollection).FindOne(
		ctx,
		bson.M{"_id": channelID},
		options.FindOne().SetProjection(bson.M{"assets": 1}),
	).Decode(&raw)
	if err != nil {
		return false
	}
	for _, item := range doc.Array(raw, "assets") {
		asset := doc.Map(item)
		if asset == nil || doc.String(asset, "id") != assetID {
			continue
		}
		if doc.String(asset, "state") != "ready" || doc.String(asset, "purpose") == "pet-mood" {
			return false
		}
		return doc.String(asset, "kind") == "image" && communityPetVoiceAllowedMimes[doc.String(asset, "mime")]
	}
	return false
}

func communityPetSharedVTSReadiness(ctx context.Context, db *mongo.Database, ownerID string, generation, revision int64, sessionID string, now time.Time) bool {
	var instanceRaw bson.M
	err := db.Collection(communityPetReadinessCollection).FindOne(
		ctx,
		bson.M{"_id": "api-instance"},
		options.FindOne().SetProjection(bson.M{"apiInstanceId": 1}),
	).Decode(&instanceRaw)
	if err != nil {
		return false
	}
	instanceID := doc.String(instanceRaw, "apiInstanceId")
	if instanceID == "" {
		return false
	}
	filter := bson.M{
		"_id":                    ownerID,
		"apiInstanceId":          instanceID,
		"generation":             generation,
		"settingsRevision":       revision,
		"sessionId":              sessionID,
		"expiresAt":              bson.M{"$gt": now},
		"authorizationExpiresAt": bson.M{"$gt": now},
		"validatedAt":            bson.M{"$gt": now.Add(-15 * time.Second), "$lte": now},
	}
	count, err := db.Collection(communityPetReadinessCollection).CountDocuments(ctx, filter, options.Count().SetLimit(1))
	if err != nil {
		return false
	}
	return count > 0
}

func communityPetRejectUnadmitted(ctx context.Context, env *platform.Env, db *mongo.Database, ownerID string, record *communityPetRequest, code string) (communityPetOutcome, error) {
	status := "expired"
	if code == "busy" {
		status = "failed"
	}
	update := bson.M{
		"$set": bson.M{"status": status, "errorCode": code},
		"$inc": bson.M{"version": 1},
	}
	filter := bson.M{"_id": record.ID, "admitted": false, "status": "accepted"}
	var rejectedRaw bson.M
	err := db.Collection(communityPetRequestsCollection).FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&rejectedRaw)
	if err == nil {
		rejected := communityPetDecodeRequest(rejectedRaw)
		_, err = db.Collection(communityPetRuntimesCollection).UpdateOne(
			ctx,
			bson.M{"_id": ownerID, "activeRequestId": record.ID, "generation": record.Generation},
			bson.M{"$set": bson.M{"activeRequestId": nil}, "$unset": bson.M{"admissionClaimId": 1}},
		)
		if err != nil {
			return communityPetOutcome{}, err
		}
		communityPetNotify(ctx, env, ownerID)
		return communityPetOutcomeFromRecord(rejected)
	}
	if !errors.Is(err, mongo.ErrNoDocuments) {
		return communityPetOutcome{}, err
	}
	current, err := communityPetFindRequestByID(ctx, db, record.ID)
	if err != nil {
		return communityPetOutcome{}, err
	}
	if current != nil && (current.Admitted || current.Status != "accepted") {
		return communityPetOutcomeFromRecord(current)
	}
	return communityPetOutcome{}, communityPetFail("admission_expired", 409)
}

func communityPetResolveAdmission(ctx context.Context, env *platform.Env, db *mongo.Database, ownerID, channelID string, record *communityPetRequest, desktop bool) (communityPetOutcome, error) {
	if record.Admitted || record.Status != "accepted" {
		return communityPetOutcomeFromRecord(record)
	}
	config, err := communityPetReadConfiguration(ctx, db, env, ownerID, channelID)
	if err != nil {
		return communityPetOutcome{}, err
	}
	runtime, err := communityPetRuntimeFor(ctx, db, ownerID, channelID)
	if err != nil {
		return communityPetOutcome{}, err
	}
	now := communityNow(env)
	if !config.Runtime.Enabled || !config.Settings.TTSEnabled || !config.Settings.SourcesIndependent ||
		config.Revision != record.SettingsRevision || runtime.Generation != record.Generation ||
		runtime.Lease == nil || !runtime.Lease.ExpiresAt.After(now) {
		return communityPetRejectUnadmitted(ctx, env, db, ownerID, record, "admission_expired")
	}
	claimID := communityUUID()
	filter := bson.M{
		"_id":                      ownerID,
		"activeRequestId":          nil,
		"generation":               record.Generation,
		"ttsReservation.expiresAt": bson.M{"$not": bson.M{"$gt": now}},
		"lease.leaseId":            runtime.Lease.LeaseID,
		"lease.expiresAt":          bson.M{"$gt": now},
	}
	if !desktop {
		cutoff := now.Add(-time.Duration(config.Settings.Behavior.CooldownSeconds) * time.Second)
		filter["$or"] = bson.A{
			bson.M{"lastAcceptedAt": nil},
			bson.M{"lastAcceptedAt": bson.M{"$lte": cutoff}},
		}
	}
	update := bson.M{"$set": bson.M{
		"activeRequestId":  record.ID,
		"lastAcceptedAt":   now,
		"admissionClaimId": claimID,
	}}
	var claimedRaw bson.M
	claimErr := db.Collection(communityPetRuntimesCollection).FindOneAndUpdate(ctx, filter, update).Decode(&claimedRaw)
	claimedFound := claimErr == nil
	if claimErr != nil && !errors.Is(claimErr, mongo.ErrNoDocuments) {
		return communityPetOutcome{}, claimErr
	}
	claimFilter := bson.M{
		"_id":              ownerID,
		"activeRequestId":  record.ID,
		"generation":       record.Generation,
		"admissionClaimId": claimID,
		"lease.leaseId":    runtime.Lease.LeaseID,
	}
	linked := claimedFound
	if !linked {
		var linkRaw bson.M
		linkErr := db.Collection(communityPetRuntimesCollection).FindOne(ctx, bson.M{"_id": ownerID, "activeRequestId": record.ID, "generation": record.Generation}).Decode(&linkRaw)
		if linkErr == nil {
			linked = true
		} else if !errors.Is(linkErr, mongo.ErrNoDocuments) {
			return communityPetOutcome{}, linkErr
		}
	}
	if !linked {
		return communityPetRejectUnadmitted(ctx, env, db, ownerID, record, "busy")
	}
	var admittedRaw bson.M
	admitErr := db.Collection(communityPetRequestsCollection).FindOneAndUpdate(
		ctx,
		bson.M{"_id": record.ID, "admitted": false, "status": "accepted"},
		bson.M{"$set": bson.M{"admitted": true}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&admittedRaw)
	if admitErr != nil && !errors.Is(admitErr, mongo.ErrNoDocuments) {
		return communityPetOutcome{}, admitErr
	}
	if admitErr != nil {
		current, err := communityPetFindRequestByID(ctx, db, record.ID)
		if err != nil {
			return communityPetOutcome{}, err
		}
		if claimedFound && (current == nil || communityPetIsTerminal(current.Status)) {
			var previousAccepted any
			if rawValue, exists := claimedRaw["lastAcceptedAt"]; exists && rawValue != nil {
				acceptedAt := doc.Time(claimedRaw, "lastAcceptedAt")
				if !acceptedAt.IsZero() {
					previousAccepted = acceptedAt
				}
			}
			undoFilter := bson.M{
				"_id":              ownerID,
				"activeRequestId":  record.ID,
				"generation":       record.Generation,
				"admissionClaimId": claimID,
				"lease.leaseId":    runtime.Lease.LeaseID,
				"lastAcceptedAt":   now,
			}
			if _, err := db.Collection(communityPetRuntimesCollection).UpdateOne(
				ctx,
				undoFilter,
				bson.M{
					"$set":   bson.M{"activeRequestId": nil, "lastAcceptedAt": previousAccepted},
					"$unset": bson.M{"admissionClaimId": 1},
				},
			); err != nil {
				return communityPetOutcome{}, err
			}
			communityPetNotify(ctx, env, ownerID)
		} else if claimedFound && current != nil && current.Admitted {
			if _, err := db.Collection(communityPetRuntimesCollection).UpdateOne(
				ctx,
				claimFilter,
				bson.M{"$unset": bson.M{"admissionClaimId": 1}},
			); err != nil {
				return communityPetOutcome{}, err
			}
		}
		if current != nil && (current.Admitted || current.Status != "accepted") {
			return communityPetOutcomeFromRecord(current)
		}
		return communityPetOutcome{}, communityPetFail("admission_expired", 409)
	}
	if claimedFound {
		if _, err := db.Collection(communityPetRuntimesCollection).UpdateOne(
			ctx,
			claimFilter,
			bson.M{"$unset": bson.M{"admissionClaimId": 1}},
		); err != nil {
			return communityPetOutcome{}, err
		}
	}
	communityPetNotify(ctx, env, ownerID)
	return communityPetOutcomeFromRecord(communityPetDecodeRequest(admittedRaw))
}

func communityPetDuplicateAdmission(ctx context.Context, env *platform.Env, db *mongo.Database, ownerID, channelID string, identity bson.M, payloadHash string, desktop bool) (*communityPetOutcome, error) {
	prior, err := communityPetFindRequest(ctx, db, identity)
	if err != nil {
		return nil, err
	}
	if prior == nil {
		return nil, nil
	}
	if prior.PayloadHash != payloadHash {
		return nil, communityPetFail("idempotency_conflict", 409)
	}
	if prior.ErrorCode == "busy" {
		return nil, communityPetFail("busy", 409)
	}
	outcome, err := communityPetResolveAdmission(ctx, env, db, ownerID, channelID, prior, desktop)
	if err != nil {
		return nil, err
	}
	return &outcome, nil
}

func communityPetChannelQueueSize(ctx context.Context, db *mongo.Database, channelID string) (int64, error) {
	var raw bson.M
	err := db.Collection(communityPetTTSSettingsCollection).FindOne(ctx, bson.M{"channelID": channelID}).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 5, nil
	}
	if err != nil {
		return 0, err
	}
	queueMap := doc.Map(raw, "queue")
	if queueMap == nil {
		return 5, nil
	}
	value, exists := queueMap["maxItems"]
	if !exists {
		return 5, nil
	}
	parsed, ok := ParseJavascriptNumber(value)
	if !ok || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 5, nil
	}
	if parsed < 1 {
		return 1, nil
	}
	if parsed > float64(communityPetMaxQueueWaiting) {
		return communityPetMaxQueueWaiting, nil
	}
	return int64(math.Trunc(parsed)), nil
}

// communityPetLaneItem mirrors the TTS queue payload's `pet` metadata.
type communityPetLaneItem struct {
	RequestID string `json:"requestId"`
	OwnerID   string `json:"ownerId"`
	Operation string `json:"operation"`
}

func communityPetEnqueueTTS(ctx context.Context, cache redis.UniversalClient, input communityPetInput, ownerID, requestID, speechID string, timestamp int64) error {
	lane := communityPetLaneItem{RequestID: requestID, OwnerID: ownerID, Operation: input.Operation}
	payload := struct {
		ChannelID string               `json:"channelID"`
		Source    string               `json:"source"`
		Mode      string               `json:"mode"`
		Provider  string               `json:"provider"`
		Text      string               `json:"text"`
		Language  string               `json:"language"`
		Voice     string               `json:"voice"`
		SpeechID  string               `json:"speechID"`
		Timestamp int64                `json:"timestamp"`
		Pet       communityPetLaneItem `json:"pet"`
	}{
		ChannelID: input.ChannelID,
		Source:    "ast",
		Mode:      "speak",
		Provider:  "kokoro",
		Text:      communityTruncateRunes(input.Text, communityPetMaxSamples),
		Language:  "en",
		Voice:     "",
		SpeechID:  speechID,
		Timestamp: timestamp,
		Pet:       lane,
	}
	keys := []string{
		"twitch:" + input.ChannelID + ":tts:queue",
		"twitch:" + input.ChannelID + ":tts:queue:data:" + speechID,
		"twitch:" + input.ChannelID + ":tts:session",
	}
	return cache.Eval(ctx, communityPetTTSEnqueueLua, keys, communityJSONStringify(payload), communityFormatInt64(timestamp), speechID).Err()
}

func communityFormatInt64(value int64) string {
	if value == 0 {
		return "0"
	}
	negative := value < 0
	if negative {
		value = -value
	}
	var buf [20]byte
	i := len(buf)
	for value > 0 {
		i--
		buf[i] = byte('0' + value%10)
		value /= 10
	}
	if negative {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func communityPetFailQueued(ctx context.Context, db *mongo.Database, requestID, code string, status int) error {
	var raw bson.M
	err := db.Collection(communityPetRequestsCollection).FindOneAndUpdate(
		ctx,
		bson.M{"_id": requestID, "status": "queued"},
		bson.M{"$set": bson.M{"status": "failed", "errorCode": code}, "$inc": bson.M{"version": 1}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil
	}
	if err != nil {
		return err
	}
	return communityPetFail(code, status)
}

func communityPetAdmit(ctx context.Context, env *platform.Env, input communityPetInput) (communityPetOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := communityPetValidateInput(input); err != nil {
		return communityPetOutcome{}, err
	}
	db, err := communityPetDatabase(ctx, env)
	if err != nil {
		return communityPetOutcome{}, err
	}
	var userRaw bson.M
	err = db.Collection(communityPetUsersCollection).FindOne(
		ctx,
		bson.M{"accounts": bson.M{"$elemMatch": bson.M{"type": "twitch", "id": input.ChannelID}}},
		options.FindOne().SetProjection(bson.M{"_id": 1}),
	).Decode(&userRaw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return communityPetOutcome{}, communityPetFail("account_required", 403)
	}
	if err != nil {
		return communityPetOutcome{}, err
	}
	ownerIDRaw := doc.Get(userRaw, "_id")
	ownerID, ok := communityPetObjectIDString(ownerIDRaw)
	if !ok {
		return communityPetOutcome{}, errors.New("pet owner identity is unavailable")
	}
	desktop := input.Origin.Kind == "oauth_desktop"
	if desktop {
		if input.Operation != "talk" || input.Actor.UserID != input.ChannelID || input.Origin.SessionID == "" {
			return communityPetOutcome{}, communityPetFail("invalid_origin", 403)
		}
		sessionID, err := bson.ObjectIDFromHex(input.Origin.SessionID)
		if err != nil {
			return communityPetOutcome{}, communityPetFail("invalid_origin", 403)
		}
		ownerObjectID, err := bson.ObjectIDFromHex(ownerID)
		if err != nil {
			return communityPetOutcome{}, communityPetFail("invalid_origin", 403)
		}
		now := communityNow(env)
		count, err := db.Collection(communityPetOAuthCollection).CountDocuments(ctx, bson.M{
			"_id":             sessionID,
			"user_id":         ownerObjectID,
			"channel_id":      input.ChannelID,
			"scopes":          "pet:interact",
			"revoked_at":      nil,
			"expires_at":      bson.M{"$gt": now},
			"idle_expires_at": bson.M{"$gt": now},
		}, options.Count().SetLimit(1))
		if err != nil {
			return communityPetOutcome{}, err
		}
		if count == 0 {
			return communityPetOutcome{}, communityPetFail("invalid_origin", 403)
		}
	}
	payloadHash := communityPetPayloadHash(input, desktop)
	identity := bson.M{
		"ownerId":     ownerID,
		"origin.kind": input.Origin.Kind,
		"origin.id":   input.Origin.ID,
		"actionKey":   input.ActionKey,
	}
	if prior, err := communityPetDuplicateAdmission(ctx, env, db, ownerID, input.ChannelID, identity, payloadHash, desktop); err != nil {
		return communityPetOutcome{}, err
	} else if prior != nil {
		return *prior, nil
	}

	config, err := communityPetReadConfiguration(ctx, db, env, ownerID, input.ChannelID)
	if err != nil {
		return communityPetOutcome{}, err
	}
	settings := config.Settings
	if !settings.SourcesIndependent {
		return communityPetOutcome{}, communityPetFail("pet_source_disabled", 403)
	}
	if !config.Runtime.Enabled || !settings.TTSEnabled {
		code := "pet_unavailable"
		if len(config.Runtime.Issues) > 0 {
			code = config.Runtime.Issues[0]
		}
		return communityPetOutcome{}, communityPetFail(code, 409)
	}
	if !desktop {
		respond := settings.Behavior.RespondToEvents
		if input.Origin.Kind == "chat-command" {
			respond = settings.Behavior.RespondToChat
		}
		if !respond {
			return communityPetOutcome{}, communityPetFail("trigger_disabled", 403)
		}
	}
	if input.Operation == "talk" && communityRuneLen(input.Text) > int(settings.Behavior.MaxReplyLength) {
		return communityPetOutcome{}, communityPetFail("text_too_long", 400)
	}
	runtime, err := communityPetRuntimeFor(ctx, db, ownerID, input.ChannelID)
	if err != nil {
		return communityPetOutcome{}, err
	}
	now := communityNow(env)
	if runtime.Lease == nil || !runtime.Lease.ExpiresAt.After(now) {
		return communityPetOutcome{}, communityPetFail("player_unavailable", 409)
	}
	if desktop {
		// No player peer socket exists in the cron process; a desktop request
		// can only be admitted by the API runtime that owns the peer.
		return communityPetOutcome{}, communityPetFail("output_unavailable", 409)
	}
	lane := "independent"
	if input.Operation == "talk" || settings.Behavior.AskLane == "tts" {
		lane = "tts"
	}
	queueSize := settings.Behavior.QueueSize
	if queueSize <= 0 {
		queueSize = communityPetDefaultQueueSize
	}
	var cache redis.UniversalClient
	if lane == "tts" {
		queueSize, err = communityPetChannelQueueSize(ctx, db, input.ChannelID)
		if err != nil {
			return communityPetOutcome{}, err
		}
		if env == nil || env.Cache == nil {
			return communityPetOutcome{}, errors.New("cache client is not configured")
		}
		cache, err = env.Cache.Client(ctx, communityPetTTSCaller)
		if err != nil {
			return communityPetOutcome{}, err
		}
		if cache == nil {
			return communityPetOutcome{}, errors.New("cache client is unavailable")
		}
		waiting, err := cache.ZCard(ctx, "twitch:"+input.ChannelID+":tts:queue").Result()
		if err != nil {
			return communityPetOutcome{}, err
		}
		if waiting >= queueSize {
			return communityPetOutcome{}, communityPetFail("queue_full", 429)
		}
	} else {
		waiting, err := db.Collection(communityPetRequestsCollection).CountDocuments(ctx, bson.M{
			"ownerId": ownerID,
			"status":  "queued",
			"lane":    bson.M{"$ne": "tts"},
		})
		if err != nil {
			return communityPetOutcome{}, err
		}
		if waiting >= queueSize {
			return communityPetOutcome{}, communityPetFail("queue_full", 429)
		}
	}

	now = communityNow(env)
	requestID := communityUUID()
	ttsSpeechID := ""
	if lane == "tts" {
		ttsSpeechID = "PET" + communityPetSpeechID()
	}
	var emoteNames []string
	if input.Operation == "talk" {
		emoteNames = communityPetCleanEmoteNames(input.EmoteNames)
	}
	originDoc := bson.M{
		"kind":       input.Origin.Kind,
		"id":         input.Origin.ID,
		"occurredAt": input.Origin.OccurredAt,
	}
	if input.Origin.SessionID != "" {
		originDoc["sessionId"] = input.Origin.SessionID
	}
	actorDoc := bson.M{
		"userId":      input.Actor.UserID,
		"displayName": input.Actor.DisplayName,
	}
	if input.Actor.Chat != nil {
		badges := make(bson.A, 0, len(input.Actor.Chat.Badges))
		for _, badge := range input.Actor.Chat.Badges {
			badges = append(badges, bson.M{"set_id": badge.SetID, "id": badge.ID, "info": badge.Info})
		}
		actorDoc["chat"] = bson.M{
			"login":   input.Actor.Chat.Login,
			"message": input.Actor.Chat.Message,
			"badges":  badges,
		}
	}
	document := bson.M{
		"_id":              requestID,
		"ownerId":          ownerID,
		"channelId":        input.ChannelID,
		"operation":        input.Operation,
		"text":             input.Text,
		"origin":           originDoc,
		"actionKey":        input.ActionKey,
		"actor":            actorDoc,
		"payloadHash":      payloadHash,
		"status":           "queued",
		"version":          1,
		"lane":             lane,
		"admitted":         false,
		"generation":       runtime.Generation,
		"settingsRevision": config.Revision,
		"phaseDeadline":    now.Add(time.Duration(communityPetQueueWaitMs) * time.Millisecond),
		"createdAt":        now,
		"expiresAt":        now.Add(time.Duration(communityPetRequestRetentionMs) * time.Millisecond),
	}
	if ttsSpeechID != "" {
		document["ttsSpeechId"] = ttsSpeechID
	}
	if len(emoteNames) > 0 {
		document["emoteNames"] = emoteNames
	}
	_, err = db.Collection(communityPetRequestsCollection).InsertOne(ctx, document)
	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			prior, duplicateErr := communityPetDuplicateAdmission(ctx, env, db, ownerID, input.ChannelID, identity, payloadHash, desktop)
			if duplicateErr != nil {
				return communityPetOutcome{}, duplicateErr
			}
			if prior != nil {
				return *prior, nil
			}
			return communityPetOutcome{}, err
		}
		return communityPetOutcome{}, err
	}
	if lane == "tts" {
		if err := communityPetEnqueueTTS(ctx, cache, input, ownerID, requestID, ttsSpeechID, now.UnixMilli()); err != nil {
			if failErr := communityPetFailQueued(ctx, db, requestID, "queue_unavailable", 503); failErr != nil {
				return communityPetOutcome{}, failErr
			}
		} else {
			communityPetNotify(ctx, env, ownerID)
			final, err := communityPetFindRequestByID(ctx, db, requestID)
			if err != nil {
				return communityPetOutcome{}, err
			}
			return communityPetOutcomeFromRecord(final)
		}
	} else {
		createdAt, _ := document["createdAt"].(time.Time)
		ahead, err := db.Collection(communityPetRequestsCollection).CountDocuments(ctx, bson.M{
			"ownerId": ownerID,
			"status":  "queued",
			"lane":    bson.M{"$ne": "tts"},
			"$or": bson.A{
				bson.M{"createdAt": bson.M{"$lt": createdAt}},
				bson.M{"createdAt": createdAt, "_id": bson.M{"$lt": requestID}},
			},
		})
		if err != nil {
			return communityPetOutcome{}, err
		}
		if ahead >= queueSize {
			if failErr := communityPetFailQueued(ctx, db, requestID, "queue_full", 429); failErr != nil {
				return communityPetOutcome{}, failErr
			}
		}
	}
	communityPetNotify(ctx, env, ownerID)
	final, err := communityPetFindRequestByID(ctx, db, requestID)
	if err != nil {
		return communityPetOutcome{}, err
	}
	return communityPetOutcomeFromRecord(final)
}

func communityPetObjectIDString(value any) (string, bool) {
	switch id := value.(type) {
	case bson.ObjectID:
		return id.Hex(), true
	case string:
		oid, err := bson.ObjectIDFromHex(id)
		if err != nil {
			return "", false
		}
		return oid.Hex(), true
	default:
		return "", false
	}
}
