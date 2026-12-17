package usage

import "fmt"

// AiUsageReceiptValidationError mirrors the validation error class.
type AiUsageReceiptValidationError struct{ Message string }

func (e *AiUsageReceiptValidationError) Error() string { return e.Message }

// AiUsageReceiptLimitError mirrors the range/history limit error class.
type AiUsageReceiptLimitError struct{ Message string }

func (e *AiUsageReceiptLimitError) Error() string { return e.Message }

func validationError(message string) error {
	return &AiUsageReceiptValidationError{Message: message}
}

func limitError(message string) error {
	return &AiUsageReceiptLimitError{Message: message}
}

// AdjustmentInput mirrors classifyAdjustment input.
type AdjustmentInput struct {
	EntryKind      any
	Operation      any
	Source         any
	Reason         any
	AdjustmentType any
}

func jsTruthyString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return ""
	case float64:
		if v == 0 {
			return ""
		}
		return fmt.Sprintf("%v", v)
	case int:
		if v == 0 {
			return ""
		}
		return fmt.Sprintf("%d", v)
	case int64:
		if v == 0 {
			return ""
		}
		return fmt.Sprintf("%d", v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

func validAdjustmentType(value any) (string, bool) {
	s, ok := value.(string)
	if !ok {
		return "", false
	}
	for _, candidate := range AdjustmentTypes {
		if candidate == s {
			return s, true
		}
	}
	return "", false
}

// ClassifyAdjustment mirrors classifyAdjustment.
func ClassifyAdjustment(input AdjustmentInput) *string {
	if kind, ok := input.EntryKind.(string); !ok || kind != "adjustment" {
		return nil
	}
	if found, ok := validAdjustmentType(input.AdjustmentType); ok {
		return strPtr(found)
	}
	source := jsTruthyString(input.Source)
	operation := jsTruthyString(input.Operation)
	switch {
	case source == "polar_meter_credit":
		return strPtr("native_grant")
	case source == "free_credit_reset" || source == "free_credit_reset_worker" || operation == "monthly_reset":
		return strPtr("monthly_reset")
	case source == "admin_credit_grant":
		return strPtr("manual_grant")
	case source == "credit_pack_purchase" || operation == "purchase_pack":
		return strPtr("purchased_pack")
	case operation == "refund":
		return strPtr("refund")
	case operation == "correction":
		return strPtr("correction")
	case source == "activation" || jsTruthyString(input.Reason) == "Free benefits":
		return strPtr("activation")
	default:
		return strPtr("other")
	}
}

func classifyAdjustmentForReceipt(receipt QueuedAiUsageReceipt) *string {
	var adjustment any
	if receipt.AdjustmentType != nil {
		adjustment = *receipt.AdjustmentType
	}
	return ClassifyAdjustment(AdjustmentInput{
		EntryKind: receipt.EntryKind, Operation: receipt.Operation, Source: derefString(receipt.Source),
		AdjustmentType: adjustment,
	})
}

func classifyAdjustmentForDocument(doc ReceiptDocument) *string {
	var adjustment any
	if doc.AdjustmentType != nil {
		adjustment = *doc.AdjustmentType
	}
	return ClassifyAdjustment(AdjustmentInput{
		EntryKind: doc.EntryKind, Operation: doc.Operation, Source: derefString(doc.Source),
		AdjustmentType: adjustment,
	})
}

func derefString(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func nullableStringValue(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}
