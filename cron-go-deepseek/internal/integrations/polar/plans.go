package polar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"dimacron/internal/doc"
	"dimacron/internal/platform"
)

const (
	productIDFree    = "fccf0669-adab-447d-89c8-d77d8b83bea5"
	productIDPremium = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	productIDPro     = "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"
)

var planRank = map[string]int{
	"free":    0,
	"premium": 1,
	"pro":     2,
}

type retentionLookup struct {
	customerID         string
	externalCustomerID string
}

type retentionSubscription struct {
	id               string
	status           string
	productID        string
	endedAt          *time.Time
	endsAt           *time.Time
	currentPeriodEnd *time.Time
}

type retentionUser struct {
	id                string
	planTier          string
	planTierUntil     *time.Time
	polarCustomerID   string
	polarPlanEventKey string
}

func parseDateString(value string) (time.Time, error) {
	text := strings.TrimSpace(value)
	if parsed, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return parsed, nil
	}
	if parsed, err := time.Parse("2006-01-02", text); err == nil {
		return parsed, nil
	}
	return time.Time{}, fmt.Errorf("invalid date %q", value)
}

func optionalSubscriptionDate(value any) (*time.Time, bool) {
	if value == nil {
		return nil, true
	}
	text, ok := value.(string)
	if !ok {
		return nil, false
	}
	parsed, err := parseDateString(text)
	if err != nil {
		return nil, false
	}
	return &parsed, true
}

func parseRetentionSubscription(value any) (retentionSubscription, bool) {
	root := doc.Map(map[string]any{"item": value}, "item")
	if root == nil {
		return retentionSubscription{}, false
	}
	id := doc.String(root, "id")
	status := doc.String(root, "status")
	productID := doc.String(root, "product_id")
	if id == "" || status == "" || productID == "" {
		return retentionSubscription{}, false
	}
	endedAt, ok := optionalSubscriptionDate(doc.Get(root, "ended_at"))
	if !ok {
		return retentionSubscription{}, false
	}
	endsAt, ok := optionalSubscriptionDate(doc.Get(root, "ends_at"))
	if !ok {
		return retentionSubscription{}, false
	}
	currentPeriodEnd, ok := optionalSubscriptionDate(doc.Get(root, "current_period_end"))
	if !ok {
		return retentionSubscription{}, false
	}
	return retentionSubscription{
		id:               id,
		status:           status,
		productID:        productID,
		endedAt:          endedAt,
		endsAt:           endsAt,
		currentPeriodEnd: currentPeriodEnd,
	}, true
}

// subscriptionKeepsChatRetention mirrors the TS retention rule: a tier lasts
// until the subscription has actually ended (active/trialing while not ended,
// past_due without ended_at, canceled inside its paid period).
func subscriptionKeepsChatRetention(subscription retentionSubscription, now time.Time) bool {
	if subscription.endedAt != nil && !subscription.endedAt.After(now) {
		return false
	}
	switch subscription.status {
	case "active", "trialing":
		return subscription.endsAt == nil || subscription.endsAt.After(now)
	case "past_due":
		return subscription.endedAt == nil
	case "canceled":
		paidUntil := subscription.endsAt
		if paidUntil == nil {
			paidUntil = subscription.currentPeriodEnd
		}
		return paidUntil != nil && paidUntil.After(now)
	default:
		return false
	}
}

func getChatRetentionPlanFromSubscriptions(subscriptions []retentionSubscription, now time.Time) string {
	plan := "free"
	for _, subscription := range subscriptions {
		if !subscriptionKeepsChatRetention(subscription, now) {
			continue
		}
		tier := "free"
		switch subscription.productID {
		case productIDPro:
			tier = "pro"
		case productIDPremium:
			tier = "premium"
		}
		if planRank[tier] > planRank[plan] {
			plan = tier
		}
	}
	return plan
}

func (c *Client) listRetentionSubscriptions(ctx context.Context, lookup retentionLookup) ([]retentionSubscription, error) {
	doer, err := c.doer()
	if err != nil {
		return nil, err
	}
	var subscriptions []retentionSubscription
	for page := 1; page <= subscriptionsMaxPages; page++ {
		token, err := c.polarToken()
		if err != nil {
			return nil, err
		}
		params := url.Values{}
		if lookup.customerID != "" {
			params.Set("customer_id", lookup.customerID)
		} else {
			params.Set("external_customer_id", lookup.externalCustomerID)
		}
		params.Set("limit", strconv.Itoa(subscriptionsPageSize))
		params.Set("page", strconv.Itoa(page))
		endpoint := c.polarBaseURL() + "/v1/subscriptions/?" + params.Encode()
		requestCtx, cancel := context.WithTimeout(ctx, subscriptionTimeout)
		req, reqErr := http.NewRequestWithContext(requestCtx, http.MethodGet, endpoint, nil)
		if reqErr != nil {
			cancel()
			return nil, reqErr
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, doErr := doer.Do(req)
		if doErr != nil {
			cancel()
			return nil, doErr
		}
		if resp == nil {
			cancel()
			return nil, errors.New("Polar subscription list returned no response")
		}
		var raw []byte
		if resp.Body != nil {
			raw, err = io.ReadAll(io.LimitReader(resp.Body, ingestResponseLimit))
			resp.Body.Close()
		}
		cancel()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, &APIError{Status: resp.StatusCode, Body: string(raw)}
		}
		var payload any
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, errors.New("Polar subscription list response is malformed")
		}
		itemsRaw := doc.Get(payload, "items")
		items, itemsOK := itemsRaw.([]any)
		maxPageValue := doc.Get(payload, "pagination", "max_page")
		maxPage, maxPageOK := integerValue(maxPageValue)
		if !itemsOK || !maxPageOK || maxPage < 0 {
			return nil, errors.New("Polar subscription list response is malformed")
		}
		parsed := make([]retentionSubscription, 0, len(items))
		for _, item := range items {
			subscription, ok := parseRetentionSubscription(item)
			if !ok {
				return nil, errors.New("Polar subscription list response is malformed")
			}
			parsed = append(parsed, subscription)
		}
		subscriptions = append(subscriptions, parsed...)
		if page >= maxPage {
			return subscriptions, nil
		}
	}
	return nil, errors.New("Polar subscription list exceeded its page bound")
}

func integerValue(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) || math.Trunc(f) != f {
			return 0, false
		}
		return int(f), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, false
		}
		return int(v), true
	default:
		return 0, false
	}
}

// RetentionTier resolves a channel's chat-log retention tier (free, premium
// or pro) from the owner's unended Polar subscriptions plus a valid manual
// plan. Polar/Mongo failures are returned, never treated as free.
func (c *Client) RetentionTier(ctx context.Context, channelID string) (string, error) {
	now := c.now()
	find := c.findRetentionUser
	if find == nil {
		find = c.findRetentionUserMongo
	}
	user, err := find(ctx, channelID)
	if err != nil {
		return "", err
	}
	return c.resolveRetentionTier(ctx, user, now)
}

func (c *Client) resolveRetentionTier(ctx context.Context, user *retentionUser, now time.Time) (string, error) {
	if user == nil {
		return "free", nil
	}
	manual := "free"
	untilValid := user.planTierUntil == nil || user.planTierUntil.After(now)
	if user.polarPlanEventKey == "" && untilValid && (user.planTier == "pro" || user.planTier == "premium") {
		manual = user.planTier
	}
	externalID := strings.TrimSpace(user.id)
	customerID := strings.TrimSpace(user.polarCustomerID)
	var lookups []retentionLookup
	if externalID != "" {
		lookups = append(lookups, retentionLookup{externalCustomerID: externalID})
	}
	if customerID != "" {
		lookups = append(lookups, retentionLookup{customerID: customerID})
	}
	if len(lookups) == 0 {
		return manual, nil
	}
	byID := make(map[string]retentionSubscription)
	for _, lookup := range lookups {
		subscriptions, err := c.listRetentionSubscriptions(ctx, lookup)
		if err != nil {
			return "", err
		}
		for _, subscription := range subscriptions {
			byID[subscription.id] = subscription
		}
	}
	all := make([]retentionSubscription, 0, len(byID))
	for _, subscription := range byID {
		all = append(all, subscription)
	}
	polarPlan := getChatRetentionPlanFromSubscriptions(all, now)
	if planRank[polarPlan] > planRank[manual] {
		return polarPlan, nil
	}
	return manual, nil
}

func (c *Client) findRetentionUserMongo(ctx context.Context, channelID string) (*retentionUser, error) {
	if c == nil || c.env == nil || c.env.Mongo == nil {
		return nil, errors.New("Polar Mongo client is not configured")
	}
	db, err := c.env.Mongo.Database(ctx, "ChatLogRetentionWorker")
	if err != nil {
		return nil, err
	}
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	filter := bson.D{{
		Key: "accounts",
		Value: bson.D{{
			Key: "$elemMatch",
			Value: bson.D{
				{Key: "type", Value: "twitch"},
				{Key: "id", Value: channelID},
			},
		}},
	}}
	projection := bson.D{
		{Key: "_id", Value: 1},
		{Key: "plan_tier", Value: 1},
		{Key: "plan_tier_until", Value: 1},
		{Key: "polar_sh_customer_id", Value: 1},
		{Key: "polar_plan_event_key", Value: 1},
	}
	var raw bson.M
	err = db.Collection("users").FindOne(queryCtx, filter, options.FindOne().SetProjection(projection)).Decode(&raw)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	user := &retentionUser{
		id:                mongoIDString(doc.Get(raw, "_id")),
		planTier:          doc.String(raw, "plan_tier"),
		polarCustomerID:   doc.String(raw, "polar_sh_customer_id"),
		polarPlanEventKey: doc.String(raw, "polar_plan_event_key"),
	}
	if until := doc.Time(raw, "plan_tier_until"); !until.IsZero() {
		user.planTierUntil = &until
	}
	return user, nil
}

func mongoIDString(value any) string {
	switch id := value.(type) {
	case bson.ObjectID:
		return id.Hex()
	case string:
		return id
	case nil:
		return ""
	default:
		return fmt.Sprint(id)
	}
}

// Keep the shared platform import explicit for the integration contract.
var _ platform.Polar = (*Client)(nil)
