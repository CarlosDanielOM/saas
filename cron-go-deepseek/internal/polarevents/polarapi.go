package polarevents

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/internal/billing"
	"dimacron/internal/domain"
	"dimacron/internal/platform"
)

const (
	polarEntitlementTimeout = 10 * time.Second
	graceGrantPageLimit     = 5
	graceGrantPageSize      = 100
	graceSubscriptionLimit  = 20
	graceSubscriptionBatch  = 4
)

type polarAPI interface {
	GetCustomerState(ctx context.Context, customerID string) (domain.PolarEntitlementState, error)
	GetGraceSubscriptions(ctx context.Context, customerID string, grants []domain.PolarEntitlementGrant) ([]domain.PolarEntitlementSubscription, error)
}

type billingAPI struct {
	env *platform.Env
}

func newPolarAPI(env *platform.Env) *billingAPI {
	return &billingAPI{env: env}
}

func (a *billingAPI) get(ctx context.Context, path string) (any, error) {
	if a == nil || a.env == nil {
		return nil, errors.New("Polar API environment is not configured")
	}
	client := billing.NewPolarClient(a.env)
	return client.Request(ctx, http.MethodGet, path, nil, polarEntitlementTimeout)
}

func (a *billingAPI) GetCustomerState(ctx context.Context, customerID string) (domain.PolarEntitlementState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := a.get(ctx, "/v1/customers/"+url.PathEscape(customerID)+"/state")
	if err != nil {
		return domain.PolarEntitlementState{}, err
	}
	record, ok := raw.(map[string]any)
	if !ok {
		return domain.PolarEntitlementState{}, errors.New("Polar entitlement state is malformed")
	}
	state := domain.PolarEntitlementState{}
	if idValue, exists := record["id"]; exists {
		id, ok := idValue.(string)
		if !ok {
			return domain.PolarEntitlementState{}, errors.New("Polar entitlement state is malformed")
		}
		state.ID = id
	}
	if rawSubscriptions, exists := record["active_subscriptions"]; exists {
		items, ok := rawSubscriptions.([]any)
		if !ok {
			return domain.PolarEntitlementState{}, errors.New("Polar entitlement state is malformed")
		}
		state.ActiveSubscriptions = make([]domain.PolarEntitlementSubscription, 0, len(items))
		for _, item := range items {
			subscription, parseErr := parseEntitlementSubscription(item, false)
			if parseErr != nil {
				return domain.PolarEntitlementState{}, parseErr
			}
			state.ActiveSubscriptions = append(state.ActiveSubscriptions, subscription)
		}
	}
	if rawGrants, exists := record["granted_benefits"]; exists {
		items, ok := rawGrants.([]any)
		if !ok {
			return domain.PolarEntitlementState{}, errors.New("Polar entitlement state is malformed")
		}
		state.GrantedBenefits = make([]domain.PolarEntitlementGrant, 0, len(items))
		for _, item := range items {
			grantDoc, ok := item.(map[string]any)
			if !ok {
				return domain.PolarEntitlementState{}, errors.New("Polar entitlement state is malformed")
			}
			id, idOK := grantDoc["id"].(string)
			benefitID, benefitOK := grantDoc["benefit_id"].(string)
			if !idOK || !benefitOK {
				return domain.PolarEntitlementState{}, errors.New("Polar entitlement state is malformed")
			}
			state.GrantedBenefits = append(state.GrantedBenefits, domain.PolarEntitlementGrant{ID: id, BenefitID: benefitID})
		}
	}
	return state, nil
}

func parseEntitlementSubscription(raw any, requireCustomer bool) (domain.PolarEntitlementSubscription, error) {
	record, ok := raw.(map[string]any)
	if !ok {
		return domain.PolarEntitlementSubscription{}, errors.New("Polar entitlement subscription is malformed")
	}
	id, idOK := record["id"].(string)
	productID, productOK := record["product_id"].(string)
	status, statusOK := record["status"].(string)
	if !idOK || !productOK || !statusOK {
		return domain.PolarEntitlementSubscription{}, errors.New("Polar entitlement subscription is malformed")
	}
	var customerID string
	if customerValue, exists := record["customer_id"]; exists {
		customerText, ok := customerValue.(string)
		if !ok {
			return domain.PolarEntitlementSubscription{}, errors.New("Polar entitlement subscription is malformed")
		}
		customerID = customerText
	} else if requireCustomer {
		return domain.PolarEntitlementSubscription{}, errors.New("Polar entitlement subscription is malformed")
	}
	parseDate := func(key string) (*time.Time, error) {
		value, exists := record[key]
		if !exists || value == nil {
			return nil, nil
		}
		text, ok := value.(string)
		if !ok {
			return nil, errors.New("Polar entitlement has an invalid expiry")
		}
		parsed, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			return nil, errors.New("Polar entitlement has an invalid expiry")
		}
		normalized := time.UnixMilli(parsed.UnixMilli()).UTC()
		return &normalized, nil
	}
	currentPeriodEnd, err := parseDate("current_period_end")
	if err != nil {
		return domain.PolarEntitlementSubscription{}, err
	}
	endsAt, err := parseDate("ends_at")
	if err != nil {
		return domain.PolarEntitlementSubscription{}, err
	}
	trialStart, err := parseDate("trial_start")
	if err != nil {
		return domain.PolarEntitlementSubscription{}, err
	}
	trialEnd, err := parseDate("trial_end")
	if err != nil {
		return domain.PolarEntitlementSubscription{}, err
	}
	return domain.PolarEntitlementSubscription{
		ID:               id,
		ProductID:        productID,
		Status:           status,
		CustomerID:       customerID,
		CurrentPeriodEnd: currentPeriodEnd,
		EndsAt:           endsAt,
		TrialStart:       trialStart,
		TrialEnd:         trialEnd,
	}, nil
}

func jsonInteger(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int32:
		return int(typed), true
	case int64:
		return int(typed), true
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || math.Trunc(typed) != typed {
			return 0, false
		}
		return int(typed), true
	default:
		return 0, false
	}
}

func (a *billingAPI) GetGraceSubscriptions(
	ctx context.Context,
	customerID string,
	grants []domain.PolarEntitlementGrant,
) ([]domain.PolarEntitlementSubscription, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	requested := make(map[string]string, len(grants))
	for _, grant := range grants {
		requested[grant.ID] = grant.BenefitID
	}
	subscriptionIDs := make([]string, 0)
	seen := make(map[string]bool)
	for page := 1; page <= graceGrantPageLimit; page++ {
		query := url.Values{}
		query.Set("customer_id", customerID)
		query.Set("is_granted", "true")
		query.Set("limit", strconv.Itoa(graceGrantPageSize))
		query.Set("page", strconv.Itoa(page))
		raw, err := a.get(ctx, "/v1/benefit-grants/?"+query.Encode())
		if err != nil {
			return nil, err
		}
		record, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("Polar benefit grants response is malformed")
		}
		itemsRaw, itemsExist := record["items"]
		items, itemsOK := itemsRaw.([]any)
		pagination, paginationOK := record["pagination"].(map[string]any)
		if !itemsExist || !itemsOK || !paginationOK {
			return nil, errors.New("Polar benefit grants response is malformed")
		}
		maxPageValue, maxPageExists := pagination["max_page"]
		maxPage, maxPageOK := jsonInteger(maxPageValue)
		if !maxPageExists || !maxPageOK || maxPage < 0 {
			return nil, errors.New("Polar benefit grants response is malformed")
		}
		for _, item := range items {
			grantDoc, ok := item.(map[string]any)
			if !ok {
				return nil, errors.New("Polar benefit grants response is malformed")
			}
			id, idOK := grantDoc["id"].(string)
			benefitID, benefitOK := grantDoc["benefit_id"].(string)
			grantCustomerID, customerOK := grantDoc["customer_id"].(string)
			isGranted, grantedOK := grantDoc["is_granted"].(bool)
			isRevoked, revokedOK := grantDoc["is_revoked"].(bool)
			subscriptionValue, subscriptionExists := grantDoc["subscription_id"]
			if !idOK || !benefitOK || !customerOK || !grantedOK || !revokedOK || !subscriptionExists {
				return nil, errors.New("Polar benefit grants response is malformed")
			}
			var subscriptionID string
			if subscriptionValue != nil {
				text, ok := subscriptionValue.(string)
				if !ok {
					return nil, errors.New("Polar benefit grants response is malformed")
				}
				subscriptionID = text
			}
			expectedBenefit, requestedGrant := requested[id]
			if !requestedGrant || expectedBenefit != benefitID || grantCustomerID != customerID ||
				!isGranted || isRevoked || subscriptionID == "" {
				continue
			}
			if !seen[subscriptionID] {
				seen[subscriptionID] = true
				subscriptionIDs = append(subscriptionIDs, subscriptionID)
			}
		}
		if len(subscriptionIDs) > graceSubscriptionLimit {
			return nil, errors.New("Polar entitlement subscription lookup exceeded bounded scope")
		}
		if page >= maxPage {
			return a.loadGraceSubscriptions(ctx, subscriptionIDs)
		}
	}
	return nil, errors.New("Polar entitlement grant lookup exceeded bounded scope")
}

func (a *billingAPI) loadGraceSubscriptions(
	ctx context.Context,
	subscriptionIDs []string,
) ([]domain.PolarEntitlementSubscription, error) {
	subscriptions := make([]domain.PolarEntitlementSubscription, 0, len(subscriptionIDs))
	for offset := 0; offset < len(subscriptionIDs); offset += graceSubscriptionBatch {
		end := offset + graceSubscriptionBatch
		if end > len(subscriptionIDs) {
			end = len(subscriptionIDs)
		}
		batch := make([]domain.PolarEntitlementSubscription, end-offset)
		batchErrors := make([]error, end-offset)
		var wait sync.WaitGroup
		for index := offset; index < end; index++ {
			wait.Add(1)
			go func(position int, subscriptionID string) {
				defer wait.Done()
				batch[position], batchErrors[position] = a.getSubscription(ctx, subscriptionID)
			}(index-offset, subscriptionIDs[index])
		}
		wait.Wait()
		for _, batchErr := range batchErrors {
			if batchErr != nil {
				return nil, batchErr
			}
		}
		subscriptions = append(subscriptions, batch...)
	}
	return subscriptions, nil
}

func (a *billingAPI) getSubscription(ctx context.Context, subscriptionID string) (domain.PolarEntitlementSubscription, error) {
	raw, err := a.get(ctx, "/v1/subscriptions/"+url.PathEscape(subscriptionID))
	if err != nil {
		return domain.PolarEntitlementSubscription{}, err
	}
	// Normalize bson.D values defensively when an injected transport returned
	// one instead of JSON maps; real billing requests always decode JSON maps.
	if document, ok := raw.(bson.M); ok {
		converted := make(map[string]any, len(document))
		for key, value := range document {
			converted[key] = value
		}
		raw = converted
	}
	subscription, parseErr := parseEntitlementSubscription(raw, true)
	if parseErr != nil {
		if strings.Contains(parseErr.Error(), "malformed") {
			return domain.PolarEntitlementSubscription{}, errors.New("Polar subscription response is malformed")
		}
		return domain.PolarEntitlementSubscription{}, parseErr
	}
	return subscription, nil
}
