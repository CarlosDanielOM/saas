package activity

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// Mongoose collection names (lower-cased, pluralized model names).
const (
	CollActivity      = "stream_activities"
	CollAggregates    = "stream_activity_aggregates"
	CollState         = "stream_activity_states"
	CollDaily         = "dashboard_activity_dailies"
	CollSummary       = "dashboard_activity_summaries"
	CollInsights      = "dashboard_insights"
	CollSessions      = "streamsessions"
	CollSnapshots     = "streamviewersnapshots"
	CollDomainEvents  = "domain_events"
	CollMarkers       = "stream_markers"
	CollLedger        = "stream_subscription_ledgers"
	CollEventsubs     = "eventsubs"
	CollUsers         = "users"
	CollClipConfig    = "cliprecommendationconfigs"
	BotAccountID      = "698614112"
	ProjectorStateID  = "projector-v1"
	DashboardStateID  = "dashboard-daily-v1"
	day               = 24 * time.Hour
	activityRetention = 90 * day
	projectionLease   = 60 * time.Second
	heartbeatEvery    = 10 * time.Second
)

// Journaled is the { w: 1, j: true } write concern the source asks for.
func Journaled() *writeconcern.WriteConcern {
	j := true
	return &writeconcern.WriteConcern{W: 1, Journal: &j}
}

// DB resolves the process database for a caller label.
func DB(ctx context.Context, env *core.Env, caller string) (*mongo.Database, error) {
	return env.Mongo.Database(ctx, caller)
}

// JournaledCollection returns a collection whose writes use { w: 1, j: true }.
func JournaledCollection(db *mongo.Database, name string) *mongo.Collection {
	return db.Collection(name, options.Collection().SetWriteConcern(Journaled()))
}

// Exists is Model.exists: a projected findOne of _id.
func Exists(ctx context.Context, c *mongo.Collection, filter any, maxTime time.Duration) (bool, error) {
	if maxTime > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, maxTime)
		defer cancel()
	}
	err := c.FindOne(ctx, filter, options.FindOne().SetProjection(bson.D{{Key: "_id", Value: 1}})).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

// withMax is a maxTimeMS-like deadline for one operation. Zero means no limit.
func withMax(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, d)
}

func isDuplicate(err error) bool {
	if err == nil {
		return false
	}
	var bulk mongo.BulkWriteException
	if errors.As(err, &bulk) {
		if len(bulk.WriteErrors) == 0 {
			return false
		}
		for _, e := range bulk.WriteErrors {
			if e.Code != 11000 {
				return false
			}
		}
		return true
	}
	var write mongo.WriteException
	if errors.As(err, &write) {
		if len(write.WriteErrors) == 0 {
			return false
		}
		for _, e := range write.WriteErrors {
			if e.Code != 11000 {
				return false
			}
		}
		return true
	}
	var command mongo.CommandError
	if errors.As(err, &command) {
		return command.Code == 11000
	}
	return false
}

// Release clears a lease field with a fresh short context, ignoring errors:
// a failed release must not replace the caller's own error.
func release(ctx context.Context, c *mongo.Collection, filter, update any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = c.UpdateOne(ctx, filter, update)
}

var epoch = time.UnixMilli(0).UTC()
