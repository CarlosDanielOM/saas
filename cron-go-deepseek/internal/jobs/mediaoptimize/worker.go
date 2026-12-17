package mediaoptimize

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"dimacron/internal/integrations/objectstore"
	"dimacron/internal/media"
	"dimacron/internal/platform"
)

// Run is the media-optimize worker entry point. It checks host pressure, then
// optimizes at most one claimed media asset per pass and sweeps old tombstones.
func Run(ctx context.Context, env *platform.Env) error {
	return platform.Run(ctx, env, platform.Spec{
		Name:        workerName,
		Prefix:      prefix,
		BatchMetric: batchMetric,
		DryRun:      dryRunText,
		OnFailure:   platform.Retry,
		Setup:       setup,
	})
}

func setup(ctx context.Context, env *platform.Env) (*platform.Runtime, error) {
	if env == nil {
		return nil, errors.New("media optimize environment is missing")
	}
	cfg, err := loadConfig(env)
	if err != nil {
		return nil, err
	}
	var vars platform.Vars = platform.OSVars{}
	if env.Vars != nil {
		vars = env.Vars
	}
	client, err := objectstore.NewClient(vars, env.HTTP)
	if err != nil {
		return nil, err
	}
	directory := filepath.Join(os.TempDir(), "dima-media-optimize")
	if err := media.StopOrphanMediaProcesses(ctx); err != nil {
		return nil, err
	}
	if err := media.PrepareWorkDirectory(ctx, directory); err != nil {
		return nil, err
	}
	if env.Mongo == nil {
		return nil, errors.New("media optimize Mongo client is not configured")
	}
	database, err := env.Mongo.Database(ctx, mongoCaller)
	if err != nil {
		return nil, err
	}
	store, err := newStore(ctx, database, collection, cfg.BackfillLimit)
	if err != nil {
		return nil, err
	}
	now := time.Now
	if env.Clock != nil {
		now = env.Clock.Now
	}
	monoStart := time.Now()
	logFn := func(logCtx context.Context, message string, details any) {
		if env.Log == nil {
			return
		}
		fields := map[string]any{}
		switch value := details.(type) {
		case nil:
		case map[string]any:
			for key, item := range value {
				fields[key] = item
			}
		case []string:
			fields["details"] = value
		default:
			fields["details"] = value
		}
		_ = env.Log.Log(logCtx, platform.LogLevelWarn, workerName, message, fields, platform.LogOptions{
			Destination: platform.LogDestinationConsole,
		})
	}
	storage := &objectStorage{client: client}
	deps := OptimizeDependencies{
		Store:     store,
		Storage:   storage,
		Directory: directory,
		ReadPressure: func(pressureCtx context.Context) (media.HostPressure, error) {
			return media.ReadHostPressure(pressureCtx)
		},
		SweepDeletions: func(sweepCtx context.Context, at time.Time) (SweepOutcome, error) {
			return store.SweepDeletions(sweepCtx, at, SweepCallbacks{
				DeleteKeys: storage.Delete,
				Log:        logFn,
			})
		},
		Probe: func(probeCtx context.Context, path string, job *ClaimedMedia) (*media.Probe, error) {
			return media.ProbeWorkerFile(probeCtx, path, media.ProbeOptions{
				Timeout:  probeTimeout,
				MimeType: job.MimeType,
				FileName: job.FileName,
			})
		},
		Encode: func(encodeCtx context.Context, input, output string, probe *media.Probe, copy media.VariantCopy) (*media.EncodedFile, error) {
			return media.EncodeVariant(encodeCtx, input, output, probe, copy)
		},
		Log: logFn,
		Now: now,
		Monotonic: func() time.Duration {
			return time.Since(monoStart)
		},
	}
	_, _ = fmt.Fprintln(os.Stdout, "media-optimize: ready")
	pass := OptimizePass(&deps, cfg.BackfillLimit)
	return &platform.Runtime{
		Pass: func(passCtx context.Context) (platform.Outcome, error) {
			result, err := pass(passCtx)
			if err != nil {
				return platform.Outcome{}, err
			}
			return platform.Outcome{Events: result.Events, Failed: result.Failed}, nil
		},
		Delay: func(outcome platform.Outcome, err error) time.Duration {
			return passDelay(outcome)
		},
	}, nil
}

// objectStorage adapts the shared S3 client to OptimizeStorage with the exact
// per-call deadlines from media_optimize.worker.ts.
type objectStorage struct {
	client *objectstore.Client
}

func (s *objectStorage) Download(ctx context.Context, job *ClaimedMedia, path string) (DownloadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, transferTimeout)
	defer cancel()
	err := s.client.DownloadToFile(callCtx, job.S3Key, path, maxInputBytes)
	if err != nil {
		var tooLarge *objectstore.DownloadTooLargeError
		if errors.As(err, &tooLarge) {
			return DownloadLarge, nil
		}
		return "", err
	}
	return Downloaded, nil
}

func (s *objectStorage) Upload(ctx context.Context, key, path string, variant MediaVariant) error {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, transferTimeout)
	defer cancel()
	return s.client.UploadMediaVariant(callCtx, key, path, variant.MimeType, variant.Bytes)
}

func (s *objectStorage) Delete(ctx context.Context, keys []string) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteKeysTimeout)
	defer cancel()
	return s.client.DeleteKeys(callCtx, keys), nil
}
