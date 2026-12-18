// Package mediaoptimize processes one media asset or one deletion batch per pass.
package mediaoptimize

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/media"
	"dimacron/internal/objectstore"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	maxAttempts       = 3
	lease             = time.Minute
	heartbeatInterval = 20 * time.Second
	transferTimeout   = 90 * time.Second
	sweepInterval     = 5 * time.Minute
	maxSafeInteger    = 1<<53 - 1
)

type queue string

const (
	exhausted queue = "exhausted"
	fresh     queue = "fresh"
	backfill  queue = "backfill"
)

type asset struct {
	ID       bson.ObjectID   `bson:"_id"`
	Key      string          `bson:"s3Key"`
	Original string          `bson:"originalName"`
	File     string          `bson:"fileName"`
	MIME     string          `bson:"mimeType"`
	Type     media.MediaType `bson:"mediaType"`
	Bytes    int64           `bson:"bytes"`
	State    struct {
		NextAttempt time.Time              `bson:"nextAttemptAt"`
		Token       string                 `bson:"claim"`
		Attempts    int                    `bson:"attempts"`
		Reasons     []media.OptimizeReason `bson:"reasons"`
		Pending     []string               `bson:"pendingKeys"`
	} `bson:"optimize"`
}

type store interface {
	claim(context.Context, queue, string, time.Time) (*asset, error)
	heartbeat(context.Context, *asset, time.Time) (bool, error)
	track(context.Context, *asset, string, time.Time) (bool, error)
	finish(context.Context, *asset, time.Time, bson.M) (bool, error)
}

type storage interface {
	Download(context.Context, string, string, int64, time.Duration) error
	UploadVariant(context.Context, string, string, string, int64, time.Duration) error
	DeleteKeys(context.Context, []string) []string
}

type toolkit interface {
	ReadHostPressure() (media.HostPressure, error)
	ProbeWorkerFile(context.Context, string, media.ProbeOptions) (media.Probe, error)
	EncodeVariant(context.Context, string, string, media.Probe, media.Copy) (*media.EncodedFile, error)
}

type worker struct {
	env                       *core.Env
	stopping                  context.Context
	store                     store
	objects                   storage
	tools                     toolkit
	directory                 string
	sweep                     func(context.Context, time.Time) (core.Outcome, error)
	nextSweep                 time.Time
	backfillLimit, backfilled int64
	preferBackfill            bool
}

func parseLimit(vars core.Vars) (int64, error) {
	raw, ok := vars.Lookup("MEDIA_OPTIMIZE_BACKFILL_LIMIT")
	if !ok {
		return -1, nil
	}
	limit, err := strconv.ParseUint(raw, 10, 53)
	if err != nil {
		return 0, errors.New("MEDIA_OPTIMIZE_BACKFILL_LIMIT must be a non-negative integer")
	}
	return int64(limit), nil
}

func Run(ctx context.Context, env *core.Env) error {
	return core.Run(ctx, env, core.Spec{
		Name: "media-optimize", Prefix: "media_optimize", BatchMetric: "batch_assets",
		DryRun:    "media-optimize: check host pressure, then optimize at most one asset per pass",
		OnFailure: core.Retry,
		Setup: func(stopping context.Context) (core.Runtime, error) {
			limit, err := parseLimit(env.Vars)
			if err != nil {
				return core.Runtime{}, err
			}
			tools := media.New(env)
			directory := media.DefaultMediaOptimizeWorkDir()
			if err := tools.StopOrphanMediaProcesses(); err != nil {
				return core.Runtime{}, err
			}
			if err := media.PrepareWorkDirectory(directory); err != nil {
				return core.Runtime{}, err
			}
			db, err := env.Mongo.Database(stopping, "MediaOptimizeWorker")
			if err != nil {
				return core.Runtime{}, err
			}
			records, err := newStore(stopping, db, limit)
			if err != nil {
				return core.Runtime{}, err
			}
			w := &worker{env: env, stopping: stopping, store: records, tools: tools, objects: objectstore.New(env), directory: directory, backfillLimit: limit}
			w.sweep = func(ctx context.Context, now time.Time) (core.Outcome, error) {
				return w.sweepDeletions(ctx, records, now)
			}
			closeIndexes, err := prepareAssetIndexes(stopping, env, records.createIndexes)
			if err != nil {
				return core.Runtime{}, err
			}
			env.Log.Info("media-optimize: ready", nil)
			return core.Runtime{Pass: w.pass, Delay: delay, Close: closeIndexes}, nil
		},
	})
}

func delay(out *core.Outcome) time.Duration {
	if out != nil && out.Events != 0 {
		return 0
	}
	return 10 * time.Second
}

func (w *worker) pass(ctx context.Context) (core.Outcome, error) {
	if w.stopping.Err() != nil {
		return core.Outcome{}, nil
	}
	snapshot, err := w.tools.ReadHostPressure()
	if err != nil || !media.CanStartEncode(snapshot) {
		return core.Outcome{}, err
	}
	now := w.env.Clock.Now()
	if w.stopping.Err() == nil && w.sweep != nil && !now.Before(w.nextSweep) {
		w.nextSweep = now.Add(sweepInterval)
		result, err := w.sweep(ctx, now)
		if err != nil || result.Events > 0 || result.Failed {
			return result, err
		}
	}
	queues := [3]queue{exhausted, fresh, backfill}
	if w.preferBackfill {
		queues[1], queues[2] = backfill, fresh
	}
	for _, q := range queues {
		if w.stopping.Err() != nil {
			break
		}
		if q == backfill && w.backfillLimit >= 0 && w.backfilled >= w.backfillLimit {
			continue
		}
		var token [16]byte
		rand.Read(token[:])
		job, err := w.store.claim(ctx, q, hex.EncodeToString(token[:]), w.env.Clock.Now())
		if err != nil {
			return core.Outcome{}, err
		}
		if job == nil {
			continue
		}
		if q == backfill {
			w.backfilled++
		}
		if q != exhausted {
			w.preferBackfill = q == fresh
		}
		finish := core.BeginWorkerItem(w.env, job.State.NextAttempt)
		success, err := w.optimize(ctx, job, q == exhausted)
		if !success {
			finish(core.ErrPassFailed)
		} else {
			finish(err)
		}
		if err != nil {
			return core.Outcome{}, err
		}
		return core.Outcome{Events: 1, Failed: !success}, nil
	}
	return core.Outcome{}, nil
}

func (w *worker) deleteKeys(ctx context.Context, keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	return w.objects.DeleteKeys(ctx, keys)
}
