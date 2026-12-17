package usage

import (
	"context"
	"errors"
	"net/url"
	"regexp"

	"dimacron/internal/doc"
)

var creditSourceTextPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// CreditBenefitProperties mirrors benefit.properties on a Polar grant.
type CreditBenefitProperties struct {
	MeterID  *string  `json:"meter_id"`
	Units    *float64 `json:"units"`
	Rollover *bool    `json:"rollover"`
}

// CreditBenefit mirrors benefit on a Polar grant.
type CreditBenefit struct {
	ID         string                  `json:"id"`
	Type       string                  `json:"type"`
	Properties CreditBenefitProperties `json:"properties"`
}

// CreditGrant mirrors CreditGrant in ai_credit_sources.ts.
type CreditGrant struct {
	ID             string        `json:"id"`
	CustomerID     string        `json:"customer_id"`
	BenefitID      string        `json:"benefit_id"`
	OrderID        *string       `json:"order_id"`
	SubscriptionID *string       `json:"subscription_id"`
	Benefit        CreditBenefit `json:"benefit"`
}

// CreditOrder mirrors CreditOrder in ai_credit_sources.ts.
type CreditOrder struct {
	ID             string         `json:"id"`
	CustomerID     string         `json:"customer_id"`
	ProductID      string         `json:"product_id"`
	SubscriptionID *string        `json:"subscription_id"`
	Paid           bool           `json:"paid"`
	TotalAmount    float64        `json:"total_amount"`
	Metadata       map[string]any `json:"metadata"`
}

// CreditSourceReads reads Polar grants and orders for credit classification.
type CreditSourceReads interface {
	Grant(ctx context.Context, id string) (*CreditGrant, error)
	Order(ctx context.Context, id string) (*CreditOrder, error)
}

// PolarHTTPAPI is the read-only Polar surface used by reporting helpers.
type PolarHTTPAPI interface {
	GiftRequest(ctx context.Context, method, path string, body any, out any) error
}

type polarCreditReads struct {
	api        PolarHTTPAPI
	customerID string
	grants     map[string]*CreditGrant
	loaded     bool
}

// NewPolarCreditReads creates a per-customer credit source reader.
func NewPolarCreditReads(customerID string, api PolarHTTPAPI) CreditSourceReads {
	return &polarCreditReads{api: api, customerID: customerID, grants: map[string]*CreditGrant{}}
}

func (r *polarCreditReads) ensureGrants(ctx context.Context) (map[string]*CreditGrant, error) {
	if r.loaded {
		return r.grants, nil
	}
	result := make(map[string]*CreditGrant)
	for page := 1; page <= 100; page++ {
		query := url.Values{}
		query.Set("customer_id", r.customerID)
		query.Set("limit", "100")
		query.Set("page", itoa(page))
		query.Set("sorting", "-created_at")
		var response struct {
			Items      []CreditGrant   `json:"items"`
			Pagination PolarPagination `json:"pagination"`
		}
		if err := r.api.GiftRequest(ctx, "GET", "/v1/benefit-grants/?"+query.Encode(), nil, &response); err != nil {
			return nil, err
		}
		for i := range response.Items {
			grant := response.Items[i]
			result[grant.ID] = &grant
		}
		maxPage := response.Pagination.MaxPage
		if maxPage != nil {
			if float64(page) >= *maxPage {
				r.grants = result
				r.loaded = true
				return r.grants, nil
			}
		} else if len(response.Items) < 100 {
			r.grants = result
			r.loaded = true
			return r.grants, nil
		}
	}
	return nil, errors.New("Credit source grant history is too large")
}

func (r *polarCreditReads) Grant(ctx context.Context, id string) (*CreditGrant, error) {
	grants, err := r.ensureGrants(ctx)
	if err != nil {
		return nil, err
	}
	return grants[id], nil
}

func (r *polarCreditReads) Order(ctx context.Context, id string) (*CreditOrder, error) {
	var order CreditOrder
	if err := r.api.GiftRequest(ctx, "GET", "/v1/orders/"+url.PathEscape(id), nil, &order); err != nil {
		return nil, err
	}
	return &order, nil
}

func creditEventMetadata(event AiUsageEvent) map[string]any {
	if metadata := doc.Map(event, "metadata"); metadata != nil {
		return metadata
	}
	return map[string]any{}
}

func creditSourceText(value any) *string {
	s, ok := value.(string)
	if !ok || !creditSourceTextPattern.MatchString(s) {
		return nil
	}
	return &s
}

func creditEventAt(event AiUsageEvent) (int64, bool) {
	t, ok := parseDateValue(creditValue(event, "timestamp"))
	if !ok {
		return 0, false
	}
	return t.UnixMilli(), true
}

func creditValue(event AiUsageEvent, key string) any {
	return event[key]
}

type creditFilterEntry struct {
	event AiUsageEvent
	at    int64
	id    string
	meta  map[string]any
	index int
}

type creditMatch struct {
	creditPos  int
	benefitPos int
	grant      *CreditGrant
}

// ClassifyPolarCreditSources mirrors classifyPolarCreditSources. Reporting
// only; these reads never create grants or ingest balance changes.
func ClassifyPolarCreditSources(ctx context.Context, customerID string, events []AiUsageEvent, reads CreditSourceReads) (map[string]string, error) {
	credits := make([]creditFilterEntry, 0)
	benefits := make([]creditFilterEntry, 0)
	for _, event := range events {
		metadata := creditEventMetadata(event)
		name, _ := event["name"].(string)
		if name == "meter.credited" {
			idValue := creditSourceText(event["id"])
			if idValue == nil {
				continue
			}
			meterValue := nullish(metadata, "meterId", "meter_id")
			meterText, ok := meterValue.(string)
			if !ok || meterText != AICreditsMeterID {
				continue
			}
			units, ok := strictNumeric(metadata["units"])
			if !ok || units <= 0 {
				continue
			}
			if _, ok := metadata["rollover"].(bool); !ok {
				continue
			}
			at, ok := creditEventAt(event)
			if !ok {
				continue
			}
			credits = append(credits, creditFilterEntry{event: event, at: at, id: *idValue, meta: metadata})
			continue
		}
		if name == "benefit.granted" || name == "benefit.cycled" {
			benefitType := nullish(metadata, "benefitType", "benefit_type")
			benefitText, ok := benefitType.(string)
			if !ok || benefitText != "meter_credit" {
				continue
			}
			grantID := creditSourceText(nullish(metadata, "benefitGrantId", "benefit_grant_id"))
			if grantID == nil {
				continue
			}
			at, ok := creditEventAt(event)
			if !ok {
				continue
			}
			benefits = append(benefits, creditFilterEntry{event: event, at: at, id: *grantID, meta: metadata})
		}
	}
	if len(benefits) > 0 && reads == nil {
		return nil, errors.New("credit source reads are required")
	}
	grantCache := make(map[string]*CreditGrant)
	orderCache := make(map[string]*CreditOrder)
	matches := make([]creditMatch, 0)
	for benefitPos, benefit := range benefits {
		nearby := make([]int, 0)
		for creditPos, credit := range credits {
			if benefit.at >= credit.at && benefit.at-credit.at <= CreditSourceMatchMillis {
				nearby = append(nearby, creditPos)
			}
		}
		if len(nearby) == 0 {
			continue
		}
		grantID := benefit.id
		grant, cached := grantCache[grantID]
		if !cached {
			found, err := reads.Grant(ctx, grantID)
			if err != nil {
				return nil, err
			}
			if found == nil {
				continue
			}
			grant = found
			grantCache[grantID] = grant
		}
		benefitIDValue := nullish(benefit.meta, "benefitId", "benefit_id")
		benefitID, _ := benefitIDValue.(string)
		if grant.ID != grantID || grant.CustomerID != customerID ||
			grant.BenefitID != benefitID || grant.Benefit.ID != grant.BenefitID ||
			grant.Benefit.Type != "meter_credit" ||
			grant.Benefit.Properties.MeterID == nil || *grant.Benefit.Properties.MeterID != AICreditsMeterID {
			continue
		}
		hasSubscription := grant.SubscriptionID != nil && *grant.SubscriptionID != ""
		for _, creditPos := range nearby {
			credit := credits[creditPos]
			cm := credit.meta
			creditRollover, creditRolloverOK := cm["rollover"].(bool)
			if !creditRolloverOK || grant.Benefit.Properties.Rollover == nil || creditRollover != *grant.Benefit.Properties.Rollover {
				continue
			}
			if !hasSubscription {
				creditUnits, unitsOK := strictNumeric(cm["units"])
				if !unitsOK || grant.Benefit.Properties.Units == nil || creditUnits != *grant.Benefit.Properties.Units {
					continue
				}
			}
			matches = append(matches, creditMatch{creditPos: creditPos, benefitPos: benefitPos, grant: grant})
		}
	}
	result := make(map[string]string)
	for _, match := range matches {
		creditMatches := 0
		benefitMatches := 0
		for _, other := range matches {
			if other.creditPos == match.creditPos {
				creditMatches++
			}
			if other.benefitPos == match.benefitPos {
				benefitMatches++
			}
		}
		if creditMatches != 1 || benefitMatches != 1 {
			continue
		}
		grant := match.grant
		credit := credits[match.creditPos]
		hasSubscription := grant.SubscriptionID != nil && *grant.SubscriptionID != ""
		hasOrder := grant.OrderID != nil && *grant.OrderID != ""
		if hasSubscription && !hasOrder {
			result[credit.id] = "subscription_credits"
		} else if hasOrder && !hasSubscription {
			orderID := *grant.OrderID
			order, cached := orderCache[orderID]
			if !cached {
				found, err := reads.Order(ctx, orderID)
				if err != nil {
					return nil, err
				}
				if found == nil {
					continue
				}
				order = found
				orderCache[orderID] = order
			}
			if order.ID != orderID || order.CustomerID != customerID || !order.Paid ||
				(order.SubscriptionID != nil && *order.SubscriptionID != "") {
				continue
			}
			source := ""
			if order.Metadata != nil {
				if value, ok := order.Metadata["source"].(string); ok {
					source = value
				}
			}
			giftID := ""
			if order.Metadata != nil {
				if value := creditSourceText(order.Metadata["gift_id"]); value != nil {
					giftID = *value
				}
			}
			isGiftFulfillment := source == "dimabot_gift_fulfillment" && giftID != ""
			matchingGiftPair := false
			if isGiftFulfillment {
				for _, pair := range GiftPackPairs {
					if pair.FulfillmentProductID == order.ProductID {
						matchingGiftPair = true
						break
					}
				}
			}
			if isGiftFulfillment && matchingGiftPair && order.TotalAmount == 0 {
				result[credit.id] = "gifted_credits"
			} else if GetCreditPackDefinition(order.ProductID) != nil && source != "dimabot_gift_fulfillment" {
				result[credit.id] = "purchased_pack"
			}
		}
	}
	return result, nil
}
