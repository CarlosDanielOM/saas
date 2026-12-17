package indexes

import (
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// dimabot/src/schemas/{ast_variables,activity_log}.schema.ts and
// utils/availability/schema.ts (commands and redemption rewards).
var (
	variables = collection("astvariables", index("channelID"),
		unique("channelID", "scopeType", "scopeName", "userId"),
		unique("channelID", "scopeType", "scopeName", "userLogin"))
	commands    = collection("commands", with(options.Index().SetSparse(true), "availability.nextAt"))
	rewards     = collection("redemptionrewards", with(options.Index().SetSparse(true), "availability.nextAt"))
	activityLog = collection("activity_logs",
		ttl("expiresAt"), index("-at", "-_id"),
		index("channelID", "-at", "-_id"), index("kind", "-at", "-_id"),
		with(options.Index().SetName("problems_at").SetPartialFilterExpression(bson.M{
			"outcome": bson.M{"$in": bson.A{"skipped", "blocked", "failed"}},
		}), "-at", "-_id"),
		with(options.Index().SetPartialFilterExpression(bson.M{"actorID": bson.M{"$gt": ""}}), "actorID", "-at", "-_id"),
		with(options.Index().SetPartialFilterExpression(bson.M{"actorLogin": bson.M{"$gt": ""}}), "actorLogin", "-at", "-_id"))

	// src/duel/{service,stats,completion}.ts, src/{roulette,widgets}/service.ts.
	duels    = collection("duel_widgets", index("dueAt"))
	results  = collection("duel_results", index("channel", "winner", "loser"))
	restores = collection("duel_moderator_restores", index("dueAt"))
	roulette = collection("roulette_channels", index("dueAt"), index("actionDueAt"))
	widgets  = collection("widget_channels", index("dueAt"))
)
