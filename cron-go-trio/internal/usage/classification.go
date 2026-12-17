package usage

import "slices"

// AdjustmentTypes lists the stored adjustment classifications.
var AdjustmentTypes = []string{"manual_grant", "monthly_reset", "subscription_credits", "purchased_pack", "gifted_credits", "native_grant", "refund", "correction", "activation", "other"}

// AdjustmentInput holds raw values; nil means null or undefined (both falsy).
type AdjustmentInput struct {
	EntryKind, Operation, Source, Reason, AdjustmentType any
}

func textOrEmpty(v any) string {
	if !jsTruthy(v, v != nil) {
		return ""
	}
	return jsToString(v)
}

// ClassifyAdjustment is classifyAdjustment: nil for usage entries.
func ClassifyAdjustment(in AdjustmentInput) *string {
	if in.EntryKind != "adjustment" {
		return nil
	}
	if t, ok := in.AdjustmentType.(string); ok && slices.Contains(AdjustmentTypes, t) {
		return &t
	}
	source, operation := textOrEmpty(in.Source), textOrEmpty(in.Operation)
	result := "other"
	switch {
	case source == "polar_meter_credit":
		result = "native_grant"
	case source == "free_credit_reset" || source == "free_credit_reset_worker" || operation == "monthly_reset":
		result = "monthly_reset"
	case source == "admin_credit_grant":
		result = "manual_grant"
	case source == "credit_pack_purchase" || operation == "purchase_pack":
		result = "purchased_pack"
	case operation == "refund":
		result = "refund"
	case operation == "correction":
		result = "correction"
	case source == "activation" || in.Reason == "Free benefits":
		result = "activation"
	}
	return &result
}

func strPtr(s string) *string { return &s }

func ptrValue(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}
