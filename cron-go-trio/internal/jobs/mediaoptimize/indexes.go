package mediaoptimize

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// MediaAssetSchema indexes. The first compound index is also used by the
// library, the other compound index and sparse date index drive this worker.
func secondaryIndexes() []mongo.IndexModel {
	var indexes []mongo.IndexModel
	for _, field := range []string{"legacyTriggerFileID", "ownerUserID", "ownerChannelID", "mediaType", "scope", "marketplaceStatus", "thumbnailAssetID", "thumbnailStatus", "deletedAt"} {
		indexes = append(indexes, mongo.IndexModel{Keys: bson.D{{Key: field, Value: 1}}})
	}
	return append(indexes,
		mongo.IndexModel{Keys: bson.D{{Key: "scope", Value: 1}, {Key: "marketplaceStatus", Value: 1}, {Key: "mediaType", Value: 1}, {Key: "createdAt", Value: -1}}},
		mongo.IndexModel{Keys: bson.D{{Key: "optimize.status", Value: 1}, {Key: "optimize.nextAttemptAt", Value: 1}, {Key: "createdAt", Value: -1}}},
		mongo.IndexModel{Keys: bson.D{{Key: "deletion.requestedAt", Value: 1}}, Options: options.Index().SetSparse(true)},
	)
}

type createIndexes func(context.Context, []mongo.IndexModel) error

func (s *mongoStore) createIndexes(ctx context.Context, models []mongo.IndexModel) error {
	_, err := s.assets.Indexes().CreateMany(ctx, models)
	return err
}

// Mongoose builds indexes independently of worker setup. Only s3Key
// uniqueness is a safety requirement here: deletion relies on key ownership.
func prepareAssetIndexes(stopping context.Context, env *core.Env, create createIndexes) (func(context.Context) error, error) {
	ctx, cancel := context.WithTimeout(stopping, mongoTimeout)
	err := create(ctx, []mongo.IndexModel{{Keys: bson.D{{Key: "s3Key", Value: 1}}, Options: options.Index().SetUnique(true)}})
	cancel()
	if err != nil {
		env.Log.Error("media-optimize: cannot ensure unique s3Key index", indexFields(err))
		return nil, errors.New("mediaassets s3Key uniqueness could not be verified")
	}

	build := func() {
		ctx, cancel := context.WithTimeout(stopping, mongoTimeout)
		defer cancel()
		ensureSecondaryIndexes(ctx, env.Log, create, secondaryIndexes())
	}
	if env.HasArg("--once") {
		// An empty pass can end before a background build starts.
		build()
		return nil, nil
	}
	var group sync.WaitGroup
	group.Go(build)
	// core.Run cancels stopping before calling Close.
	return func(context.Context) error { group.Wait(); return nil }, nil
}

func indexFields(err error) core.Fields {
	fields := core.Fields{"worker": "media-optimize", "type": fmt.Sprintf("%T", err)}
	var cmd mongo.CommandError
	if errors.As(err, &cmd) {
		fields["errorCode"] = cmd.Code
	} else if errors.Is(err, context.DeadlineExceeded) {
		fields["errorCode"] = "timeout"
	}
	return fields
}

// A conflicting name or option rejects the whole batch. Isolate that
// index without dropping it or losing the other indexes in a fresh store.
func ensureSecondaryIndexes(ctx context.Context, log core.Logger, create createIndexes, models []mongo.IndexModel) {
	err := create(ctx, models)
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	var cmd mongo.CommandError
	if len(models) > 1 && errors.As(err, &cmd) && (cmd.Code == 85 || cmd.Code == 86) {
		for i := range models {
			if err := ctx.Err(); err != nil {
				if errors.Is(err, context.DeadlineExceeded) {
					log.Warn("media-optimize: secondary index recovery timed out", indexFields(err))
				}
				return
			}
			ensureSecondaryIndexes(ctx, log, create, models[i:i+1])
		}
		return
	}
	fields := indexFields(err)
	if len(models) == 1 {
		var parts []string
		for _, key := range models[0].Keys.(bson.D) {
			parts = append(parts, fmt.Sprintf("%s_%v", key.Key, key.Value))
		}
		fields["name"] = strings.Join(parts, "_")
	}
	log.Warn("media-optimize: could not ensure secondary mediaassets indexes", fields)
}
