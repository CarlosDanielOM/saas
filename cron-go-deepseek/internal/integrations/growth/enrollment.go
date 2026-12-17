package growth

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	httpx "dimacron/internal/adapters/http"
	"dimacron/internal/wire"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	LiveAttributionStaleMs   = int64(20 * 60_000)
	streamObservedJitterMs   = int64(30_000)
	streamObservedMaxTracked = 20_000
	streamEndedMaxAgeMs      = int64(48 * 60 * 60 * 1000)
)

// Acquisition is the closed public acquisition payload.
type Acquisition struct {
	Event   string
	Visitor string
	Source  string
}

// VisitorID accepts only a 32-character lowercase hex visitor ID.
func VisitorID(v any) bool {
	s, ok := v.(string)
	return ok && growthHex(s, 32)
}

// Acquisition parses the closed public acquisition input.
func ParseAcquisition(value any) (*Acquisition, bool) {
	m, ok := growthAsMap(value)
	if !ok {
		return nil, false
	}
	event, _ := m["event"].(string)
	visitor, _ := m["visitor"].(string)
	if !VisitorID(visitor) {
		return nil, false
	}
	size := len(m)
	if event == "visit" && size == 3 {
		source, _ := m["source"].(string)
		if containsString(sources, source) {
			return &Acquisition{Event: event, Visitor: visitor, Source: source}, true
		}
	}
	if event == "registration_started" && size == 2 {
		return &Acquisition{Event: event, Visitor: visitor}, true
	}
	return nil, false
}

// Broadcaster returns the broadcaster account matching platform and id.
func Broadcaster(user any, platform, id string) map[string]any {
	u, ok := growthAsMap(user)
	if !ok {
		return nil
	}
	accounts, ok := growthAsArray(u["accounts"])
	if !ok {
		return nil
	}
	for _, raw := range accounts {
		account, ok := growthAsMap(raw)
		if !ok {
			continue
		}
		typ, _ := account["type"].(string)
		accountID, _ := account["id"].(string)
		if typ != platform || accountID != id {
			continue
		}
		if growthAbsentOrNil(account, "account_role") {
			return account
		}
		if role, ok := account["account_role"].(string); ok && role == "broadcaster" {
			return account
		}
	}
	return nil
}

// BroadcasterQuery is the users collection filter for an authenticated
// broadcaster ID (never a bot account).
func BroadcasterQuery(platform, id string) bson.M {
	return bson.M{
		"accounts": bson.M{"$elemMatch": bson.M{
			"type": platform, "id": id, "account_role": bson.M{"$ne": "bot"},
		}},
	}
}

// BotState reports whether the bot is configured to operate on the account.
func BotState(account any) string {
	if account == nil {
		return "unknown"
	}
	a, ok := growthAsMap(account)
	if !ok {
		return "unknown"
	}
	actived, hasActived := a["actived"].(bool)
	permissions, hasPermissions := a["has_permissions"].(bool)
	chat, hasChat := a["chat_enabled"].(bool)
	if (hasActived && hasPermissions && actived && permissions) || (hasChat && chat) {
		return "enabled"
	}
	if hasChat && !chat && ((hasActived && !actived) || (hasPermissions && !permissions)) {
		return "disabled"
	}
	return "unknown"
}

func growthPlanOf(v any) (string, bool) {
	s, ok := v.(string)
	if !ok || !containsString(creatorPlans, s) {
		return "", false
	}
	return s, true
}

// StreamObservedInput mirrors the sighting input.
type StreamObservedInput struct {
	Platform   string
	Channel    string
	StreamID   string
	Owner      string
	Plan       any
	Account    any
	Receipt    string
	ObservedAt time.Time
	NowMs      int64
}

// StreamObservedEvent returns the event for one fresh verified sighting, or
// nil when stale/future/malformed.
func StreamObservedEvent(ids *GrowthIDs, input StreamObservedInput) (Event, error) {
	if ids == nil {
		return nil, nil
	}
	at := input.ObservedAt.UnixMilli()
	if input.ObservedAt.IsZero() {
		return nil, nil
	}
	now := input.NowMs
	if now == 0 {
		now = time.Now().UnixMilli()
	}
	if now-at > StreamObservedMaxAgeMs || at-now > StreamObservedMaxSkewMs {
		return nil, nil
	}
	if !containsString(platforms, input.Platform) || input.Channel == "" || input.StreamID == "" || input.Owner == "" {
		return nil, nil
	}
	if input.Receipt == "" || !utf8.ValidString(input.Receipt) || utf8.RuneCountInString(input.Receipt) > MaxObservedReceiptLength {
		return nil, nil
	}
	botState := BotState(input.Account)
	plan, hasPlan := growthPlanOf(input.Plan)
	creatorRef, err := ids.CreatorRef(input.Owner)
	if err != nil {
		return nil, err
	}
	channelRef, err := ids.ChannelRef(input.Platform, input.Channel)
	if err != nil {
		return nil, err
	}
	streamRef, err := ids.StreamRef(input.Platform, input.Channel, input.StreamID)
	if err != nil {
		return nil, err
	}
	planKey := "-"
	if hasPlan {
		planKey = plan
	}
	receipt := "observed/" + input.Receipt + "/" + int64String(at) + "/" + botState + "/" + planKey + "/" + input.Owner
	eventID, err := ids.EventID(EventIDInput{
		Type:      "stream_observed",
		Receipt:   receipt,
		Platform:  &input.Platform,
		ChannelID: &input.Channel,
		StreamID:  &input.StreamID,
	})
	if err != nil {
		return nil, err
	}
	event := Event{
		"type":        "stream_observed",
		"occurred_at": time.UnixMilli(at).UTC(),
		"platform":    input.Platform,
		"creator_ref": creatorRef,
		"channel_ref": channelRef,
		"stream_ref":  streamRef,
		"bot_state":   botState,
		"event_id":    eventID,
	}
	if hasPlan {
		event["plan_at_use"] = plan
	}
	return event, nil
}

func int64String(n int64) string {
	return strconv.FormatInt(n, 10)
}

type observationEntry struct {
	key   string
	at    int64
	state string
	elem  *list.Element
}

type observationThrottle struct {
	mu         sync.Mutex
	repeatMs   int64
	maxTracked int
	entries    map[string]*observationEntry
	order      *list.List
}

func newObservationThrottle() *observationThrottle {
	return NewObservationThrottle(StreamObservedRepeatMs, streamObservedMaxTracked)
}

// NewObservationThrottle bounds reported stream sightings in process memory.
func NewObservationThrottle(repeatMs int64, maxTracked int) *observationThrottle {
	if maxTracked <= 0 {
		maxTracked = streamObservedMaxTracked
	}
	return &observationThrottle{
		repeatMs:   repeatMs,
		maxTracked: maxTracked,
		entries:    map[string]*observationEntry{},
		order:      list.New(),
	}
}

func (t *observationThrottle) Claim(key string, at int64, state string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	prev := t.entries[key]
	if prev != nil && prev.state == state && (at < prev.at || at-prev.at < t.repeatMs-streamObservedJitterMs) {
		return false
	}
	if prev == nil && len(t.entries) >= t.maxTracked {
		for elem := t.order.Front(); elem != nil; {
			next := elem.Next()
			entry := elem.Value.(*observationEntry)
			if at-entry.at > 2*t.repeatMs {
				delete(t.entries, entry.key)
				t.order.Remove(elem)
			}
			elem = next
		}
		for len(t.entries) >= t.maxTracked {
			front := t.order.Front()
			if front == nil {
				break
			}
			entry := front.Value.(*observationEntry)
			delete(t.entries, entry.key)
			t.order.Remove(front)
		}
	}
	if prev != nil {
		delete(t.entries, key)
		if prev.elem != nil {
			t.order.Remove(prev.elem)
		}
	}
	entry := &observationEntry{key: key, at: at, state: state}
	entry.elem = t.order.PushBack(entry)
	t.entries[key] = entry
	return true
}

func (t *observationThrottle) Release(key string, at int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if entry := t.entries[key]; entry != nil && entry.at == at {
		delete(t.entries, key)
		if entry.elem != nil {
			t.order.Remove(entry.elem)
		}
	}
}

func (t *observationThrottle) Size() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// SessionCovers reports whether an action at at belongs to a session.
func SessionCovers(session any, at time.Time) bool {
	s, ok := growthAsMap(session)
	if !ok {
		return false
	}
	t := at.UnixMilli()
	var seen int64
	hasSeen := false
	if raw := s["last_seen_live_at"]; raw != nil {
		if seenTime, ok := growthTimeValue(raw); ok {
			seen = seenTime.UnixMilli()
			hasSeen = !seenTime.IsZero()
		}
	}
	if !hasSeen {
		return true
	}
	if s["status"] == "live" && growthAbsentOrNil(s, "ended_at") {
		return t-seen <= LiveAttributionStaleMs
	}
	if s["status"] == "orphaned" && s["closure_source"] == "snapshot" {
		return t <= seen
	}
	return true
}

// Milestone is the producer milestone accepted by RecordChannel.
type Milestone struct {
	Type           string
	Module         string
	OwnerAction    bool
	OccurredAt     time.Time
	StreamID       string
	Receipt        string
	Metric         string
	Value          int64
	StreamSeconds  int64
	Count          int64
	CommandKind    string
	TTSCharacters  int64
	VoiceTier      string
	InputOrigin    string
	MeasuredBy     string
	CreditsSpent   int64
	OverlaySeconds int64
	Action         string
	Reason         string
	Initiator      string
	Outcome        string
}

type broadcasterLookup struct {
	done chan struct{}
	user map[string]any
	err  error
}

// ResolveBroadcaster resolves only the authenticated platform ID.
func (c *Client) ResolveBroadcaster(ctx context.Context, platform, id string) (map[string]any, error) {
	if id == "" || !containsString(platforms, platform) {
		return nil, nil
	}
	db, err := growthDatabase(ctx, c.env)
	if err != nil {
		return nil, err
	}
	readCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	projection := bson.M{
		"_id": 1, "plan_tier": 1,
		"accounts.type": 1, "accounts.id": 1, "accounts.account_role": 1,
		"accounts.actived": 1, "accounts.chat_enabled": 1, "accounts.has_permissions": 1,
	}
	cur, err := db.Collection("users").Find(readCtx, BroadcasterQuery(platform, id),
		options.Find().SetProjection(projection).SetLimit(2))
	if err != nil {
		return nil, err
	}
	defer cur.Close(readCtx)
	var users []bson.M
	if err := cur.All(readCtx, &users); err != nil {
		return nil, err
	}
	if len(users) != 1 {
		return nil, nil
	}
	user := map[string]any(users[0])
	if Broadcaster(user, platform, id) == nil {
		return nil, nil
	}
	return user, nil
}

func (c *Client) lookupBroadcaster(ctx context.Context, platform, channel string) (map[string]any, error) {
	key := platform + ":" + channel
	c.lookupsMu.Lock()
	if call, ok := c.lookups[key]; ok {
		c.lookupsMu.Unlock()
		<-call.done
		return call.user, call.err
	}
	call := &broadcasterLookup{done: make(chan struct{})}
	c.lookups[key] = call
	c.lookupsMu.Unlock()
	user, err := c.ResolveBroadcaster(ctx, platform, channel)
	call.user, call.err = user, err
	c.lookupsMu.Lock()
	delete(c.lookups, key)
	c.lookupsMu.Unlock()
	close(call.done)
	return user, err
}

// CollectAcquisition persists a public acquisition event. It returns false
// when growth is not configured for runtime events or the write failed.
func (c *Client) CollectAcquisition(ctx context.Context, input any) bool {
	if c == nil || !c.runtimeEnabled() {
		return false
	}
	acq, ok := ParseAcquisition(input)
	if !ok {
		c.counters.dropped(1)
		return false
	}
	ids := c.growthIDs()
	if ids == nil {
		return false
	}
	anonRef, err := ids.AnonRef(acq.Visitor)
	if err != nil {
		c.counters.dropped(1)
		return false
	}
	eventID, err := ids.EventIDStrings(acq.Event, growthNewUUID(), "", "", "")
	if err != nil {
		c.counters.dropped(1)
		return false
	}
	event := Event{
		"type": acq.Event, "occurred_at": time.UnixMilli(c.growthNowMs()).UTC(),
		"anon_ref": anonRef, "event_id": eventID,
	}
	if acq.Event == "visit" {
		event["source"] = acq.Source
	}
	return c.SaveEvent(ctx, event)
}

func (c *Client) runtimeEnabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runtimeOn
}

// RecordLogin records a signup and/or a visitor link; it mirrors recordLogin.
func (c *Client) RecordLogin(ctx context.Context, ownerID string, visitor any, signup bool) {
	if c == nil || !c.runtimeEnabled() {
		return
	}
	ids := c.growthIDs()
	if ids == nil {
		return
	}
	creatorRef, err := ids.CreatorRef(ownerID)
	if err != nil {
		c.counters.dropped(1)
		return
	}
	occurred := time.UnixMilli(c.growthNowMs()).UTC()
	if signup {
		eventID, err := ids.EventIDStrings("signup", ownerID, "", "", "")
		if err == nil {
			c.SaveEvent(ctx, Event{
				"type": "signup", "occurred_at": occurred, "creator_ref": creatorRef, "event_id": eventID,
			})
		}
	}
	if VisitorID(visitor) {
		visitorString := visitor.(string)
		anonRef, anonErr := ids.AnonRef(visitorString)
		eventID, idErr := ids.EventIDStrings("link", growthNewUUID(), "", "", "")
		if anonErr == nil && idErr == nil {
			c.SaveEvent(ctx, Event{
				"type": "link", "occurred_at": occurred, "creator_ref": creatorRef,
				"anon_ref": anonRef, "event_id": eventID,
			})
		}
	}
	if !signup {
		c.RecordReturn(ctx, ownerID)
	}
}

// RecordReturn records a throttled dashboard_return per creator.
func (c *Client) RecordReturn(ctx context.Context, ownerID string) {
	if c == nil || !c.runtimeEnabled() {
		return
	}
	ids := c.growthIDs()
	if ids == nil {
		return
	}
	creatorRef, err := ids.CreatorRef(ownerID)
	if err != nil {
		c.counters.dropped(1)
		return
	}
	now := c.growthNowMs()
	c.returnedMu.Lock()
	if until, ok := c.returned[creatorRef]; ok && until > now {
		c.returnedMu.Unlock()
		return
	}
	if len(c.returned) >= 10_000 {
		c.returned = map[string]int64{}
	}
	c.returned[creatorRef] = now + 60_000
	c.returnedMu.Unlock()
	eventID, err := ids.EventIDStrings("dashboard_return", growthNewUUID(), "", "", "")
	if err != nil {
		c.counters.dropped(1)
		return
	}
	saved := c.SaveEvent(ctx, Event{
		"type": "dashboard_return", "creator_ref": creatorRef,
		"occurred_at": time.UnixMilli(now).UTC(), "event_id": eventID,
	})
	if !saved {
		c.returnedMu.Lock()
		delete(c.returned, creatorRef)
		c.returnedMu.Unlock()
	}
}

// RecordAuthorization records a broadcaster authorization for a configured
// platform account.
func (c *Client) RecordAuthorization(ctx context.Context, user any, platform, id string) {
	if c == nil || !c.runtimeEnabled() {
		return
	}
	if Broadcaster(user, platform, id) == nil {
		return
	}
	ids := c.growthIDs()
	if ids == nil {
		return
	}
	u, _ := growthAsMap(user)
	owner := growthDocIDString(u["_id"])
	creatorRef, err := ids.CreatorRef(owner)
	if err != nil {
		c.counters.dropped(1)
		return
	}
	channelRef, err := ids.ChannelRef(platform, id)
	if err != nil {
		c.counters.dropped(1)
		return
	}
	eventID, err := ids.EventID(EventIDInput{
		Type: "account_authorized", Receipt: growthNewUUID(),
		Platform: &platform, ChannelID: &id,
	})
	if err != nil {
		c.counters.dropped(1)
		return
	}
	c.SaveEvent(ctx, Event{
		"type": "account_authorized", "occurred_at": time.UnixMilli(c.growthNowMs()).UTC(),
		"creator_ref": creatorRef, "platform": platform, "channel_ref": channelRef,
		"account_role": "broadcaster", "event_id": eventID,
	})
}

// RecordChannel records a channel milestone as a producer; failures are
// counted and never returned so growth cannot fail the feature reporting it.
func (c *Client) RecordChannel(ctx context.Context, channel string, milestone Milestone, platform string) {
	if platform == "" {
		platform = "twitch"
	}
	if c == nil || channel == "" || !containsString(platforms, platform) {
		return
	}
	ids := c.growthIDs()
	if ids == nil {
		return
	}
	c.mu.Lock()
	if c.pendingAttribute >= 512 {
		c.mu.Unlock()
		c.counters.dropped(1)
		c.deliveryWarning(ctx)
		return
	}
	c.pendingAttribute++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.pendingAttribute--
		c.mu.Unlock()
	}()
	if err := c.attributeChannel(ctx, ids, platform, channel, milestone); err != nil {
		c.counters.dropped(1)
		c.deliveryWarning(ctx)
	}
}

func (c *Client) attributeChannel(ctx context.Context, ids *GrowthIDs, platform, channel string, milestone Milestone) error {
	occurredAt := milestone.OccurredAt
	if occurredAt.IsZero() {
		occurredAt = time.UnixMilli(c.growthNowMs()).UTC()
	}
	if milestone.Type == "stream_observed" && c.growthNowMs()-occurredAt.UnixMilli() > StreamObservedMaxAgeMs {
		return nil
	}
	user, err := c.lookupBroadcaster(ctx, platform, channel)
	if err != nil {
		return err
	}
	if user == nil {
		return nil
	}
	owner := growthDocIDString(user["_id"])
	if milestone.Type == "dashboard_return" {
		c.RecordReturn(ctx, owner)
		return nil
	}
	account := Broadcaster(user, platform, channel)
	if account == nil {
		return nil
	}
	creatorRef, err := ids.CreatorRef(owner)
	if err != nil {
		return err
	}
	channelRef, err := ids.ChannelRef(platform, channel)
	if err != nil {
		return err
	}
	if milestone.Type == "feature_configured" {
		eventID, err := ids.EventIDStrings(milestone.Type, growthNewUUID(), platform, channel, "")
		if err != nil {
			return err
		}
		c.SaveEvent(ctx, Event{
			"type": "feature_configured", "occurred_at": occurredAt, "creator_ref": creatorRef,
			"platform": platform, "channel_ref": channelRef, "module": milestone.Module, "event_id": eventID,
		})
		action := ""
		if milestone.Module == "commands" {
			action = "command_saved"
		} else if milestone.Module == "overlays" {
			action = "overlay_saved"
		}
		if c.productEnabled() && milestone.OwnerAction && action != "" {
			productID, idErr := ids.EventIDStrings("product_action", eventID, "", "", "")
			if idErr == nil {
				c.SaveEvent(ctx, Event{
					"type": "product_action", "product_action": action,
					"creator_ref": creatorRef, "occurred_at": occurredAt, "event_id": productID,
				})
			}
		}
		return nil
	}
	if milestone.Type == "stream_observed" {
		event, err := StreamObservedEvent(ids, StreamObservedInput{
			Platform: platform, Channel: channel, StreamID: milestone.StreamID, Owner: owner,
			Plan: user["plan_tier"], Account: account, Receipt: milestone.Receipt,
			ObservedAt: occurredAt, NowMs: c.growthNowMs(),
		})
		if err != nil || event == nil {
			return err
		}
		botState, _ := event["bot_state"].(string)
		planKey := "-"
		if plan, ok := event["plan_at_use"].(string); ok {
			planKey = plan
		}
		key := platform + ":" + channel + "/" + milestone.StreamID
		at := occurredAt.UnixMilli()
		stateKey := botState + "/" + planKey + "/" + owner
		if !c.observations.Claim(key, at, stateKey) {
			return nil
		}
		if !c.SaveEvent(ctx, event) {
			c.observations.Release(key, at)
		}
		return nil
	}
	scope := "ecosystem"
	if (growthTruthy(account["actived"]) && growthTruthy(account["has_permissions"])) || growthTruthy(account["chat_enabled"]) {
		scope = "authorized"
	}
	if milestone.Type == "stream_ended" {
		streamRef, err := ids.StreamRef(platform, channel, milestone.StreamID)
		if err != nil {
			return err
		}
		eventID, err := ids.StreamEndedEventID(platform, channel, milestone.StreamID)
		if err != nil {
			return err
		}
		c.SaveEvent(ctx, Event{
			"type": "stream_ended", "occurred_at": occurredAt, "creator_ref": creatorRef,
			"platform": platform, "channel_ref": channelRef, "stream_ref": streamRef,
			"scope": scope, "stream_seconds": milestone.StreamSeconds, "event_id": eventID,
		})
		return nil
	}
	if milestone.Receipt == "" {
		return nil
	}
	streamID := milestone.StreamID
	if streamID == "" && platform == "twitch" {
		streamID = c.activeStream(ctx, channel, occurredAt)
	}
	prefix := milestone.Module
	if milestone.Type == "module_metric" {
		prefix = milestone.Module + "/" + milestone.Metric
	}
	eventID, err := ids.EventIDStrings(milestone.Type, prefix+"/"+milestone.Receipt, platform, channel, "")
	if err != nil {
		return err
	}
	event := Event{
		"type": milestone.Type, "occurred_at": occurredAt, "creator_ref": creatorRef,
		"platform": platform, "channel_ref": channelRef, "scope": scope,
		"module": milestone.Module, "event_id": eventID,
	}
	if streamID != "" {
		streamRef, err := ids.StreamRef(platform, channel, streamID)
		if err != nil {
			return err
		}
		event["stream_ref"] = streamRef
	}
	if milestone.Type == "module_metric" {
		event["metric"] = milestone.Metric
		event["value"] = milestone.Value
	} else {
		if plan, ok := growthPlanOf(user["plan_tier"]); ok {
			event["plan_at_use"] = plan
		}
		if milestone.Count > 0 {
			event["count"] = milestone.Count
		}
		if milestone.CommandKind != "" {
			event["command_kind"] = milestone.CommandKind
		}
		if milestone.TTSCharacters > 0 {
			event["tts_characters"] = milestone.TTSCharacters
		}
		if milestone.VoiceTier != "" {
			event["voice_tier"] = milestone.VoiceTier
		}
		if milestone.InputOrigin != "" {
			event["input_origin"] = milestone.InputOrigin
		}
		if milestone.MeasuredBy != "" {
			event["measured_by"] = milestone.MeasuredBy
		}
		if milestone.CreditsSpent > 0 {
			event["credits_spent"] = milestone.CreditsSpent
		}
		if milestone.OverlaySeconds > 0 {
			event["overlay_seconds"] = milestone.OverlaySeconds
		}
		if milestone.Action != "" {
			event["action"] = milestone.Action
		}
		if milestone.Reason != "" {
			event["reason"] = milestone.Reason
		}
		if milestone.Initiator != "" {
			event["initiator"] = milestone.Initiator
		}
		if milestone.Outcome != "" {
			event["outcome"] = milestone.Outcome
		}
	}
	c.SaveEvent(ctx, event)
	return nil
}

func (c *Client) productEnabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.productOn
}

// GrowthEraseError reports a failed creator erasure with a fixed code.
type GrowthEraseError struct {
	Code string
}

func (e *GrowthEraseError) Error() string { return "growth erase failed: " + e.Code }

// StartGrowth validates the process role environment and enables runtime
// producer recording. It mirrors startGrowth(service).
func (c *Client) StartGrowth(ctx context.Context, service string) error {
	if c == nil || c.env == nil {
		return nil
	}
	urlValue := growthVar(c.env, "GROWTH_URL")
	ingest := growthVar(c.env, "GROWTH_INGEST_KEY")
	hmacKey := growthVar(c.env, "GROWTH_HMAC_KEY")
	if urlValue == "" && ingest == "" && hmacKey == "" {
		return nil
	}
	if urlValue == "" || ingest == "" || hmacKey == "" || urlValue != ExpectedGrowthURL {
		return newGrowthError("incomplete private growth configuration")
	}
	for _, role := range []string{"READ", "BUSINESS", "SIGNALS"} {
		if HasRoleKey(c.env.Vars, role) {
			return newGrowthError("unexpected growth privilege")
		}
	}
	eraseKey := growthVar(c.env, "GROWTH_ERASE_KEY")
	if service == "bot" && (growthVar(c.env, "GROWTH_ADMIN_READ_KEY") != "" || eraseKey != "" ||
		growthVar(c.env, "GROWTH_PREFERENCES_KEY") != "" || growthVar(c.env, "GROWTH_PRODUCT_KEY") != "") {
		return newGrowthError("unexpected privileged growth key on bot")
	}
	product := false
	if service == "api" {
		preference := growthVar(c.env, "GROWTH_PREFERENCES_KEY")
		productKey := growthVar(c.env, "GROWTH_PRODUCT_KEY")
		if preference == "" || !ValidRoleToken(preference) || productKey == "" || !ValidRoleToken(productKey) ||
			eraseKey == "" || distinctCount(ingest, preference, productKey, eraseKey, hmacKey) != 5 {
			return newGrowthError("incomplete growth API roles")
		}
		if read := growthVar(c.env, "GROWTH_ADMIN_READ_KEY"); read != "" {
			if !ValidRoleToken(read) || containsString([]string{ingest, preference, productKey, eraseKey, hmacKey}, read) {
				return newGrowthError("invalid growth reporting credentials")
			}
		}
		product = true
	}
	if !ValidRoleToken(ingest) {
		return newGrowthError("growth ingest key is invalid")
	}
	if eraseKey != "" && !ValidRoleToken(eraseKey) {
		return newGrowthError("growth erase key is invalid")
	}
	keys := []string{ingest, hmacKey}
	if eraseKey != "" {
		keys = append(keys, eraseKey)
	}
	if distinctCount(keys...) != len(keys) {
		return newGrowthError("growth keys must be distinct")
	}
	ids, err := NewGrowthIDs(hmacKey)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.ids = ids
	c.runtimeOn = true
	if product {
		c.productOn = true
	}
	c.mu.Unlock()
	c.counters.identify(service)
	_ = c.counters.start(ctx)
	if product {
		c.wakeProduct(0)
	}
	return nil
}

func distinctCount(values ...string) int {
	seen := map[string]bool{}
	for _, value := range values {
		seen[value] = true
	}
	return len(seen)
}

// Close is the service shutdown hook: bounded wait for writes and a final
// counter flush. It mirrors closeGrowth().
func (c *Client) Close(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.productMu.Lock()
	c.productClosed = true
	if c.productTimer != nil {
		close(c.productTimer)
		c.productTimer = nil
	}
	c.productMu.Unlock()
	closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	_ = c.WaitForWrites(closeCtx)
	return c.counters.stop(closeCtx)
}

// EraseGrowth scrubs the durable queues, sends DELETE /v1/creator and writes
// the permanent delivery veto. It mirrors eraseGrowth(ownerId).
func (c *Client) EraseGrowth(ctx context.Context, ownerID string) error {
	if c == nil {
		return newGrowthError("growth erasure unavailable")
	}
	if !c.runtimeEnabled() && growthVar(c.env, "GROWTH_URL") == "" {
		return nil
	}
	if !c.runtimeEnabled() || !c.productEnabled() {
		return newGrowthError("growth erasure unavailable")
	}
	ids := c.growthIDs()
	if ids == nil {
		return newGrowthError("growth erasure unavailable")
	}
	ref, err := ids.CreatorRef(ownerID)
	if err != nil {
		return err
	}
	c.returnedMu.Lock()
	delete(c.returned, ref)
	c.returnedMu.Unlock()
	if err := c.ScrubQueues(ctx, ref); err != nil {
		return err
	}
	if err := c.eraseCreator(ctx, ref, 6500); err != nil {
		return err
	}
	return c.SyncGate(ctx, ref, 9007199254740991, true, true)
}

func growthCreatorURL(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("growth url is invalid")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("growth url is invalid")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("growth url must be a plain http(s) URL")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/") + "/v1/creator", nil
}

func (c *Client) eraseCreator(ctx context.Context, creatorRef string, timeoutMs int64) error {
	if !growthHex(creatorRef, 64) {
		return &GrowthEraseError{Code: "invalid_creator_ref"}
	}
	eraseKey := growthVar(c.env, "GROWTH_ERASE_KEY")
	if eraseKey == "" {
		return &GrowthEraseError{Code: "erase_key_missing"}
	}
	if !ValidRoleToken(eraseKey) {
		return newGrowthError("growth erase key is invalid")
	}
	creatorURL, err := growthCreatorURL(growthVar(c.env, "GROWTH_URL"))
	if err != nil {
		return err
	}
	if timeoutMs < 0 {
		timeoutMs = 5_000
	}
	budget := timeoutMs
	if budget > 60_000 {
		budget = 60_000
	}
	if budget < 0 {
		budget = 0
	}
	deadline := c.growthNowMs() + budget
	requestTimeoutMs := int64(5_000)
	for attempt := 0; ; attempt++ {
		remaining := deadline - c.growthNowMs()
		requestBudget := requestTimeoutMs
		if remaining < requestBudget {
			requestBudget = remaining
		}
		if requestBudget <= 0 {
			return &GrowthEraseError{Code: "timeout"}
		}
		reqCtx, cancel := context.WithTimeout(ctx, time.Duration(requestBudget)*time.Millisecond)
		reqCtx = httpx.WithManualRedirect(reqCtx)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodDelete, creatorURL, nil)
		if err != nil {
			cancel()
			return &GrowthEraseError{Code: "network"}
		}
		req.Header.Set("authorization", "Bearer "+eraseKey)
		req.Header.Set("x-creator-ref", creatorRef)
		var doer growthHTTPDoer
		if c.env != nil {
			doer = c.env.HTTP
		}
		var res *http.Response
		if doer != nil {
			res, err = doer.Do(req)
		} else {
			err = errors.New("growth http client is unavailable")
		}
		if err == nil && res != nil {
			if res.StatusCode == http.StatusOK {
				var decoded map[string]any
				var decodeErr error
				if res.Body != nil {
					dec := json.NewDecoder(io.LimitReader(res.Body, 1<<20))
					decodeErr = dec.Decode(&decoded)
					_ = res.Body.Close()
				} else {
					decodeErr = errors.New("empty body")
				}
				cancel()
				erased, _ := decoded["erased"].(bool)
				if decodeErr != nil || !erased {
					return &GrowthEraseError{Code: "invalid_response"}
				}
				return nil
			}
			if res.Body != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
				_ = res.Body.Close()
			}
			code := "http_" + strconv.Itoa(res.StatusCode)
			status := res.StatusCode
			cancel()
			if status < 500 && status != 408 && status != 429 {
				return &GrowthEraseError{Code: code}
			}
			err = &GrowthEraseError{Code: code}
		} else {
			cancel()
			if errors.Is(err, context.DeadlineExceeded) {
				err = &GrowthEraseError{Code: "timeout"}
			} else {
				err = &GrowthEraseError{Code: "network"}
			}
		}
		lastCode := "network"
		if eraseErr, ok := err.(*GrowthEraseError); ok {
			lastCode = eraseErr.Code
		}
		delay := int64(250) << attempt
		if attempt >= 2 || c.growthNowMs()+delay >= deadline {
			return &GrowthEraseError{Code: lastCode}
		}
		if delay > 0 {
			sleepCtx, sleepCancel := context.WithTimeout(ctx, time.Duration(delay)*time.Millisecond)
			<-sleepCtx.Done()
			sleepCancel()
		}
	}
}

// PreferencesFor forwards the creator's growth preferences to the engine and
// mirrors the delivery veto. A nil snapshot is a GET; anything else is a PUT.
func (c *Client) PreferencesFor(ctx context.Context, ownerID string, snapshot any) (int, map[string]any, error) {
	if c == nil || !c.runtimeEnabled() || growthVar(c.env, "GROWTH_PREFERENCES_KEY") == "" {
		return 0, nil, newGrowthError("growth preferences unavailable")
	}
	ids := c.growthIDs()
	if ids == nil {
		return 0, nil, newGrowthError("growth preferences unavailable")
	}
	ref, err := ids.CreatorRef(ownerID)
	if err != nil {
		return 0, nil, err
	}
	method := http.MethodGet
	var bodyReader io.Reader
	if snapshot != nil {
		method = http.MethodPut
		encoded, err := wire.MarshalJSON(snapshot)
		if err != nil {
			return 0, nil, err
		}
		bodyReader = strings.NewReader(string(encoded))
	}
	reqCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	reqCtx = httpx.WithManualRedirect(reqCtx)
	req, err := http.NewRequestWithContext(reqCtx, method, ExpectedGrowthURL+"/v1/preferences", bodyReader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("authorization", "Bearer "+growthVar(c.env, "GROWTH_PREFERENCES_KEY"))
	req.Header.Set("X-Creator-Ref", ref)
	req.Header.Set("Content-Type", "application/json")
	var doer growthHTTPDoer
	if c.env != nil {
		doer = c.env.HTTP
	}
	if doer == nil {
		return 0, nil, newGrowthError("growth http client is unavailable")
	}
	res, err := doer.Do(req)
	if err != nil {
		return 0, nil, err
	}
	if res.Body != nil {
		defer res.Body.Close()
	}
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		if res.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		}
		return 0, nil, newGrowthError("growth preferences redirect refused")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if res.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
		}
		status := 503
		if res.StatusCode == 400 || res.StatusCode == 409 {
			status = res.StatusCode
		}
		return status, map[string]any{"error": true}, nil
	}
	var body map[string]any
	if res.Body == nil {
		return 0, nil, newGrowthError("invalid growth preferences")
	}
	dec := json.NewDecoder(io.LimitReader(res.Body, 1<<20))
	if err := dec.Decode(&body); err != nil {
		return 0, nil, newGrowthError("invalid growth preferences")
	}
	version, okVersion := growthSafeInteger(body["version"])
	productAnalytics, okBool := body["product_analytics"].(bool)
	if !okVersion || !okBool {
		return 0, nil, newGrowthError("invalid growth preferences")
	}
	if err := c.SyncGate(ctx, ref, version, !productAnalytics, false); err != nil {
		return 0, nil, err
	}
	if !productAnalytics {
		c.returnedMu.Lock()
		delete(c.returned, ref)
		c.returnedMu.Unlock()
	}
	return 200, body, nil
}

func (c *Client) activeStream(ctx context.Context, channel string, at time.Time) string {
	db, err := growthDatabase(ctx, c.env)
	if err != nil {
		c.deliveryWarning(ctx)
		return ""
	}
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var session bson.M
	err = db.Collection("streamsessions").FindOne(readCtx, bson.M{
		"channelID":  channel,
		"status":     bson.M{"$in": []string{"live", "offline", "orphaned"}},
		"started_at": bson.M{"$lte": at},
		"$or": []bson.M{
			{"ended_at": nil},
			{"ended_at": bson.M{"$gt": at}},
		},
	}, options.FindOne().SetSort(bson.D{{Key: "started_at", Value: -1}}).SetProjection(bson.M{
		"stream_id": 1, "status": 1, "closure_source": 1, "ended_at": 1, "last_seen_live_at": 1,
	})).Decode(&session)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return ""
	}
	if err != nil {
		c.deliveryWarning(ctx)
		return ""
	}
	streamID, _ := session["stream_id"].(string)
	if streamID == "" || strings.HasPrefix(streamID, "stream-") {
		return ""
	}
	if !SessionCovers(map[string]any(session), at) {
		return ""
	}
	return streamID
}
