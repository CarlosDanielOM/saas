package goals

import (
	"fmt"
	"math/big"
	"regexp"
)

var goalCurrencies = []string{"USD", "EUR", "GBP", "CAD", "AUD"}

var goalItemKeyPattern = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)

// GoalCurrencyItem is one custom item conversion for a currency goal.
type GoalCurrencyItem struct {
	Key            string  `json:"key"`
	Label          *string `json:"label,omitempty"`
	UnitAmount     int64   `json:"unitAmount"`
	FeeBasisPoints int64   `json:"feeBasisPoints"`
}

// GoalCurrency is the configured conversion for a currency goal.
type GoalCurrency struct {
	Code              string             `json:"code"`
	BitValue          int64              `json:"bitValue"`
	SubscriptionValue int64              `json:"subscriptionValue"`
	Items             []GoalCurrencyItem `json:"items"`
}

func nonNegativeInteger(value any, max int64) (int64, error) {
	number, ok := safeIntegerValue(value)
	if !ok || number < 0 || number > max {
		return 0, goalError("invalid", fmt.Sprintf("Expected an integer between 0 and %d", max))
	}
	return number, nil
}

// GoalItemKey validates an item key (1-48 lowercase ASCII alphanumerics/underscore).
func GoalItemKey(value any) (string, error) {
	key, ok := value.(string)
	if !ok || !goalItemKeyPattern.MatchString(key) {
		return "", goalError("invalid", "Item key must contain 1–48 lowercase letters, digits or underscores")
	}
	return key, nil
}

// ParseGoalCurrency validates a currency configuration.
func ParseGoalCurrency(value any) (*GoalCurrency, error) {
	input, err := objectValue(value)
	if err != nil {
		return nil, err
	}
	if hasUnknownKeys(input, "code", "bitValue", "subscriptionValue", "items") {
		return nil, goalError("invalid", "Unknown currency setting")
	}
	code, ok := input["code"].(string)
	supported := false
	if ok {
		for _, candidate := range goalCurrencies {
			if candidate == code {
				supported = true
				break
			}
		}
	}
	if !supported {
		return nil, goalError("invalid", "Choose a supported two-decimal currency")
	}
	bitValue, err := nonNegativeInteger(input["bitValue"], 1_000_000_000)
	if err != nil {
		return nil, err
	}
	subscriptionValue, err := nonNegativeInteger(input["subscriptionValue"], 1_000_000_000)
	if err != nil {
		return nil, err
	}
	rawItems, ok := arrayValue(input["items"])
	if !ok || len(rawItems) > 20 {
		return nil, goalError("invalid", "Items must contain at most 20 entries")
	}
	seen := make(map[string]bool, len(rawItems))
	items := make([]GoalCurrencyItem, 0, len(rawItems))
	hasPositiveNetItem := false
	for _, rawItem := range rawItems {
		item, err := objectValue(rawItem)
		if err != nil {
			return nil, err
		}
		if hasUnknownKeys(item, "key", "label", "unitAmount", "feeBasisPoints") {
			return nil, goalError("invalid", "Unknown item setting")
		}
		key, err := GoalItemKey(item["key"])
		if err != nil {
			return nil, err
		}
		if seen[key] {
			return nil, goalError("invalid", "Item keys must be unique")
		}
		seen[key] = true
		var label *string
		if labelValue, present := item["label"]; present {
			name, err := GoalLabel(labelValue)
			if err != nil {
				return nil, err
			}
			label = &name
		}
		unitAmount, err := GoalInteger(item["unitAmount"])
		if err != nil {
			return nil, err
		}
		feeBasisPoints, err := nonNegativeInteger(item["feeBasisPoints"], 10_000)
		if err != nil {
			return nil, err
		}
		if feeBasisPoints < 10_000 {
			hasPositiveNetItem = true
		}
		items = append(items, GoalCurrencyItem{
			Key:            key,
			Label:          label,
			UnitAmount:     unitAmount,
			FeeBasisPoints: feeBasisPoints,
		})
	}
	if bitValue == 0 && subscriptionValue == 0 && !hasPositiveNetItem {
		return nil, goalError("invalid", "Choose at least one currency source with a positive net amount")
	}
	return &GoalCurrency{
		Code:              code,
		BitValue:          bitValue,
		SubscriptionValue: subscriptionValue,
		Items:             items,
	}, nil
}

// GoalWeightedAmount computes floor((unitAmount * quantity * (10000-fee) + 5000) / 10000)
// with BigInt semantics and default fee 0.
func GoalWeightedAmount(unitAmount, quantity any) (int64, error) {
	return GoalWeightedAmountWithFee(unitAmount, quantity, int64(0))
}

// GoalWeightedAmountWithFee is GoalWeightedAmount with explicit fee basis points.
func GoalWeightedAmountWithFee(unitAmount, quantity, feeBasisPoints any) (int64, error) {
	unit, err := nonNegativeInteger(unitAmount, 1_000_000_000)
	if err != nil {
		return 0, err
	}
	qty, err := GoalInteger(quantity)
	if err != nil {
		return 0, err
	}
	fee, err := nonNegativeInteger(feeBasisPoints, 10_000)
	if err != nil {
		return 0, err
	}
	result := new(big.Int).SetInt64(unit)
	result.Mul(result, big.NewInt(qty))
	result.Mul(result, big.NewInt(10_000-fee))
	result.Add(result, big.NewInt(5_000))
	result.Quo(result, big.NewInt(10_000))
	if result.Sign() < 0 || !result.IsInt64() || result.Int64() > maxSafeInteger {
		return 0, goalError("invalid", "Currency contribution exceeds the safe integer limit")
	}
	return result.Int64(), nil
}

// CustomGoalDelta converts a custom item quantity; a nil result means the
// item is not configured.
func CustomGoalDelta(currency *GoalCurrency, itemKey any, quantity any) (*int64, error) {
	key, err := GoalItemKey(itemKey)
	if err != nil {
		return nil, err
	}
	qty, err := GoalInteger(quantity)
	if err != nil {
		return nil, err
	}
	if currency == nil {
		return nil, nil
	}
	for _, item := range currency.Items {
		if item.Key == key {
			amount, err := GoalWeightedAmountWithFee(item.UnitAmount, qty, item.FeeBasisPoints)
			if err != nil {
				return nil, err
			}
			return &amount, nil
		}
	}
	return nil, nil
}
