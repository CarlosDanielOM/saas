package indexes

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// dimabot/src/schemas/{ai_usage_receipt,ai_usage_daily,ai_usage_ledger_state,
// ai_usage_dashboard,tts_usage_pending,credit_gift}.schema.ts
var (
	receipts     = collection("ai_usage_receipts", receiptIndexes()...)
	dailies      = collection("ai_usage_dailies", unique("channelID", "customerId", "date"), ttl("expiresAt"))
	ledgerStates = collection("ai_usage_ledger_states", unique("channelID", "customerId"))
	dashboards   = collection("ai_usage_dashboards",
		unique("key"), index("channelID", "customerId"), index("dirty", "refreshedAt"), ttl("expiresAt"))
	pendingSpeech = collection("tts_usage_pending", unique("entryId"), index("nextAttemptAt"))
	// Go only: one row per billing email, plus the worker's own state row.
	billingEmails = collection("billing_emails",
		unique("key"), index("status", "nextAttemptAt"), index("userId"), ttl("expiresAt"))
	gifts = collection("creditgifts", index("nextAttemptAt", "leaseUntil"), index("checkoutId"))
)

func receiptIndexes() []mongo.IndexModel {
	models := []mongo.IndexModel{
		unique("channelID", "customerId", "entryId"),
		index("channelID", "customerId", "-occurredAt", "-entryId"),
	}
	for _, field := range []string{"category", "source", "resourceId", "requestId", "entryKind", "adjustmentType"} {
		models = append(models, index("channelID", "customerId", field, "-occurredAt", "-entryId"))
	}
	return append(models, ttl("expiresAt"), index("-occurredAt", "-entryId"),
		index("category", "-occurredAt", "-entryId"),
		with(options.Index().SetPartialFilterExpression(bson.M{"actorId": bson.M{"$type": "string"}}), "actorId", "-occurredAt", "-entryId"),
		// Go owns the recovery markers and the covered UTC-day rebuild.
		with(options.Index().SetName("channelID_1_customerId_1_aggDay_1_aggPending_1_partial").
			SetPartialFilterExpression(bson.M{"aggPending": bson.M{"$type": "string"}}),
			"channelID", "customerId", "aggDay", "aggPending"),
		with(options.Index().SetName("channelID_1_customerId_1_occurredAt_1_expiresAt_1_rollup"),
			"channelID", "customerId", "occurredAt", "expiresAt", "category", "entryKind", "credits"))
}
