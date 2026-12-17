package mediaoptimize

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type indexLog struct {
	core.Logger
	warnings, failures []core.Fields
}

func (l *indexLog) Warn(_ string, fields core.Fields)  { l.warnings = append(l.warnings, fields) }
func (l *indexLog) Error(_ string, fields core.Fields) { l.failures = append(l.failures, fields) }

func indexOptions(t *testing.T, model mongo.IndexModel) options.IndexOptions {
	t.Helper()
	var opts options.IndexOptions
	for _, set := range model.Options.List() {
		if err := set(&opts); err != nil {
			t.Fatal(err)
		}
	}
	return opts
}

func TestUniqueIndexRequiredBeforeSecondaryBuild(t *testing.T) {
	for _, code := range []int32{85, 86, 11000} {
		log := &indexLog{}
		calls := 0
		closeFn, err := prepareAssetIndexes(t.Context(), &core.Env{Log: log}, func(ctx context.Context, models []mongo.IndexModel) error {
			calls++
			if _, ok := ctx.Deadline(); !ok || len(models) != 1 || !reflect.DeepEqual(models[0].Keys, bson.D{{Key: "s3Key", Value: 1}}) {
				t.Fatalf("expected bounded unique index check, got %v", models)
			}
			if unique := indexOptions(t, models[0]).Unique; unique == nil || !*unique {
				t.Fatal("s3Key must be unique")
			}
			return mongo.CommandError{Code: code, Message: "private-key"}
		})
		if err == nil || closeFn != nil || calls != 1 || len(log.failures) != 1 || log.failures[0]["errorCode"] != code ||
			strings.Contains(fmt.Sprint(err, log.failures), "private-key") {
			t.Fatalf("unexpected handling of code %d: %v %v", code, err, log.failures)
		}
	}
}

func TestSecondaryConflictLeavesOtherIndexesIntact(t *testing.T) {
	for _, code := range []int32{85, 86} {
		log := &indexLog{}
		env := &core.Env{Log: log, Args: []string{"--once"}}
		var built []string
		_, err := prepareAssetIndexes(t.Context(), env, func(ctx context.Context, models []mongo.IndexModel) error {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("unbounded index request")
			}
			for _, model := range models {
				if model.Keys.(bson.D)[0].Key == "ownerUserID" {
					return fmt.Errorf("wrapped: %w", mongo.CommandError{Code: code, Message: "private-key"})
				}
			}
			for _, model := range models {
				var names []string
				for _, key := range model.Keys.(bson.D) {
					if key.Value == -1 {
						key.Key = "-" + key.Key
					}
					names = append(names, key.Key)
				}
				if names[0] == "deletion.requestedAt" {
					if sparse := indexOptions(t, model).Sparse; sparse == nil || !*sparse {
						t.Fatal("deletion index must be sparse")
					}
				}
				built = append(built, strings.Join(names, " "))
			}
			return nil
		})
		const want = "s3Key,legacyTriggerFileID,ownerChannelID,mediaType,scope,marketplaceStatus,thumbnailAssetID,thumbnailStatus,deletedAt," +
			"scope marketplaceStatus mediaType -createdAt,optimize.status optimize.nextAttemptAt -createdAt,deletion.requestedAt"
		if err != nil || strings.Join(built, ",") != want || len(log.warnings) != 1 || log.warnings[0]["errorCode"] != code ||
			log.warnings[0]["name"] != "ownerUserID_1" || strings.Contains(fmt.Sprint(log.warnings), "private-key") {
			t.Fatal(err, built, log.warnings)
		}
	}
}

func TestSecondaryTimeoutWarnsWithoutRetryingEveryIndex(t *testing.T) {
	log := &indexLog{}
	calls := 0
	ensureSecondaryIndexes(t.Context(), log, func(context.Context, []mongo.IndexModel) error {
		calls++
		return context.DeadlineExceeded
	}, secondaryIndexes())
	if calls != 1 || len(log.warnings) != 1 || log.warnings[0]["errorCode"] != "timeout" {
		t.Fatal(calls, log.warnings)
	}
}

func TestSecondaryBuildDoesNotBlockStartupAndJoinsOnStop(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	started, ended := make(chan struct{}), make(chan struct{})
	log := &indexLog{}
	closeFn, err := prepareAssetIndexes(ctx, &core.Env{Log: log}, func(ctx context.Context, models []mongo.IndexModel) error {
		if len(models) == 1 {
			return nil
		}
		close(started)
		<-ctx.Done()
		close(ended)
		return ctx.Err()
	})
	if err != nil || closeFn == nil {
		t.Fatal("expected a managed background build", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("secondary build never started")
	}
	select {
	case <-ended:
		t.Fatal("startup waited for the secondary build")
	default:
	}
	stop()
	if err := closeFn(t.Context()); err != nil || len(log.warnings) != 0 {
		t.Fatal(err, log.warnings)
	}
	select {
	case <-ended:
	default:
		t.Fatal("index builder survived close")
	}
}
