package billing

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	Free             = "free"
	Premium          = "premium"
	Pro              = "pro"
	FreeProductID    = "fccf0669-adab-447d-89c8-d77d8b83bea5"
	PremiumProductID = "55c8d1d0-5cb8-405c-bcf2-d8dbb9ba0134"
	ProProductID     = "1468eea1-7ad0-40d2-b828-4d4cd6b4abdc"
	FreeLimit        = 25000
	PremiumLimit     = 200000
	ProLimit         = 800000
	PlanVersionField = "__polar_plan_version"
)

type User struct {
	CustomerID   string    `bson:"polar_sh_customer_id"`
	PlanTier     string    `bson:"plan_tier"`
	ExternalID   string    `bson:"-"`
	PlanEventKey string    `bson:"polar_plan_event_key"`
	PlanUntil    time.Time `bson:"plan_tier_until"`
	PlanEventAt  time.Time `bson:"polar_plan_event_at"`
}

func CreditLimit(tier string) int {
	switch tier {
	case Pro:
		return ProLimit
	case Premium:
		return PremiumLimit
	}
	return FreeLimit
}
func PlanTier(productID string) string {
	switch productID {
	case ProProductID:
		return Pro
	case PremiumProductID:
		return Premium
	}
	return Free
}

func IncludesPlanCredits(subscriptions []map[string]any) bool {
	if subscriptions == nil {
		return true
	}
	for _, sub := range subscriptions {
		id := sub["product_id"]
		if id == nil {
			id = sub["productId"]
		}
		switch id {
		case FreeProductID, PremiumProductID, ProProductID:
			return true
		}
	}
	return false
}

func PlanCacheVersion(at time.Time, key string) string {
	if at.IsZero() || key == "" {
		return ""
	}
	return fmt.Sprintf("%013d:%s", at.UnixMilli(), key)
}
func PlanCacheFenceKey(channelID string) string {
	return "twitch:" + channelID + ":ai:credits:plan-version"
}
func CreditPackBillingContextCacheKey(customerID string) string {
	digest := sha256.Sum256([]byte(customerID))
	return fmt.Sprintf("billing:credit-packs:context:v1:%x", digest[:10])
}

type subscription struct {
	ID               string     `json:"id"`
	Status           string     `json:"status"`
	ProductID        string     `json:"product_id"`
	EndedAt          *time.Time `json:"ended_at"`
	EndsAt           *time.Time `json:"ends_at"`
	CurrentPeriodEnd *time.Time `json:"current_period_end"`
}

func (s subscription) keepsRetention(now time.Time) bool {
	if s.EndedAt != nil && !s.EndedAt.After(now) {
		return false
	}
	switch s.Status {
	case "active", "trialing":
		return s.EndsAt == nil || s.EndsAt.After(now)
	case "past_due":
		return s.EndedAt == nil
	case "canceled":
		until := s.EndsAt
		if until == nil {
			until = s.CurrentPeriodEnd
		}
		return until != nil && until.After(now)
	}
	return false
}

func (c *Client) retentionSubscriptions(ctx context.Context, key, id string, byID map[string]subscription) error {
	q := url.Values{key: {id}, "limit": {"100"}}
	for page := 1; page <= 10; page++ {
		q.Set("page", strconv.Itoa(page))
		var response struct {
			Items      []subscription `json:"items"`
			Pagination struct {
				MaxPage *int `json:"max_page"`
			} `json:"pagination"`
		}
		pageCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := c.Get(pageCtx, "/v1/subscriptions/?"+q.Encode(), &response)
		cancel()
		if err != nil {
			return err
		}
		last := response.Pagination.MaxPage
		if response.Items == nil || last == nil || *last < 0 {
			return errors.New("malformed Polar subscription page")
		}
		for _, s := range response.Items {
			if s.ID == "" || s.Status == "" || s.ProductID == "" {
				return errors.New("malformed Polar subscription")
			}
			byID[s.ID] = s
		}
		if page >= *last {
			return nil
		}
	}
	return errors.New("Polar subscription list exceeded its page bound")
}

// A failed lookup must skip the channel. Returning free could shorten retention.
func (c *Client) ChatRetentionPlanTier(ctx context.Context, user User, now time.Time) (string, error) {
	tier := Free
	if user.PlanEventKey == "" && (user.PlanUntil.IsZero() || user.PlanUntil.After(now)) && (user.PlanTier == Pro || user.PlanTier == Premium) {
		tier = user.PlanTier
	}
	byID := map[string]subscription{}
	for _, lookup := range []struct{ key, id string }{{"external_customer_id", user.ExternalID}, {"customer_id", user.CustomerID}} {
		if id := strings.TrimSpace(lookup.id); id != "" {
			if err := c.retentionSubscriptions(ctx, lookup.key, id, byID); err != nil {
				return "", err
			}
		}
	}
	for _, s := range byID {
		candidate := PlanTier(s.ProductID)
		if s.keepsRetention(now) && CreditLimit(candidate) > CreditLimit(tier) {
			tier = candidate
		}
	}
	return tier, nil
}
