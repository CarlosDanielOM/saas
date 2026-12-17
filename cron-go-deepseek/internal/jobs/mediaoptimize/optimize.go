package mediaoptimize

import (
	"context"
	cryptorand "crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"dimacron/internal/media"
	"dimacron/internal/platform"
)

const (
	interruptShutdown = "shutdown"
	interruptPressure = "pressure"
	interruptLost     = "lost"
)

type jobInterrupted struct {
	kind string
}

func (e *jobInterrupted) Error() string {
	if e == nil {
		return ""
	}
	return e.kind
}

func checkInterruption(jobCtx context.Context) error {
	if jobCtx == nil || jobCtx.Err() == nil {
		return nil
	}
	if cause := context.Cause(jobCtx); cause != nil {
		var interrupted *jobInterrupted
		if errors.As(cause, &interrupted) {
			return &jobInterrupted{kind: interrupted.kind}
		}
	}
	return &jobInterrupted{kind: interruptShutdown}
}

func interruptionKind(jobCtx context.Context, original error) string {
	if jobCtx != nil && jobCtx.Err() != nil {
		if cause := context.Cause(jobCtx); cause != nil {
			var interrupted *jobInterrupted
			if errors.As(cause, &interrupted) {
				return interrupted.kind
			}
		}
		return interruptShutdown
	}
	if original != nil {
		var interrupted *jobInterrupted
		if errors.As(original, &interrupted) {
			return interrupted.kind
		}
	}
	return ""
}

func interruptedError(jobCtx context.Context, err error) error {
	if kind := interruptionKind(jobCtx, err); kind != "" {
		return &jobInterrupted{kind: kind}
	}
	return nil
}

// OptimizeJob executes one claimed media asset with the exact lease heartbeat,
// crash-key cleanup, per-copy isolation, publish and retry semantics of
// optimize_job.ts. exhausted handles a third expired lease without encoding.
func OptimizeJob(ctx context.Context, job *ClaimedMedia, deps *OptimizeDependencies, exhausted bool) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if deps == nil || deps.Store == nil || deps.Storage == nil {
		return false, errors.New("media optimize dependencies are missing")
	}
	if job == nil {
		return false, errors.New("media optimize job is missing")
	}
	nowFn := deps.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	monoStart := time.Now()
	monotonic := deps.Monotonic
	if monotonic == nil {
		monotonic = func() time.Duration { return time.Since(monoStart) }
	}
	scheduler := deps.Scheduler
	if scheduler == nil {
		scheduler = realScheduler{}
	}
	random := deps.random
	if random == nil {
		random = cryptorand.Reader
	}

	jobCtx, cancelJob := context.WithCancelCause(ctx)
	defer cancelJob(nil)
	persistent := context.WithoutCancel(ctx)
	logCtx := context.WithoutCancel(ctx)

	var renewing atomic.Bool
	stopHeartbeat := scheduler.Every(heartbeatInterval, func() {
		if jobCtx.Err() != nil {
			return
		}
		if !renewing.CompareAndSwap(false, true) {
			return
		}
		defer renewing.Store(false)
		owned, err := deps.Store.Heartbeat(context.WithoutCancel(jobCtx), job, nowFn())
		if err != nil {
			deps.log(logCtx, "Heartbeat failed", errorText(err))
			cancelJob(&jobInterrupted{kind: interruptLost})
			return
		}
		if !owned {
			cancelJob(&jobInterrupted{kind: interruptLost})
		}
	})

	var pressuredSince *time.Duration
	var checkingPressure atomic.Bool
	stopPressure := scheduler.Every(pressureInterval, func() {
		if jobCtx.Err() != nil {
			return
		}
		if !checkingPressure.CompareAndSwap(false, true) {
			return
		}
		defer checkingPressure.Store(false)
		if deps.ReadPressure == nil {
			deps.log(logCtx, "Host pressure check failed", "host pressure reader is not configured")
			cancelJob(&jobInterrupted{kind: interruptPressure})
			return
		}
		snapshot, err := deps.ReadPressure(context.WithoutCancel(jobCtx))
		if err != nil {
			deps.log(logCtx, "Host pressure check failed", errorText(err))
			cancelJob(&jobInterrupted{kind: interruptPressure})
			return
		}
		if !media.ShouldStopEncode(snapshot) {
			pressuredSince = nil
			return
		}
		now := monotonic()
		if pressuredSince == nil {
			start := now
			pressuredSince = &start
		}
		if now-*pressuredSince >= sustainedPressure {
			cancelJob(&jobInterrupted{kind: interruptPressure})
		}
	})

	var directory string
	defer func() {
		stopHeartbeat.Stop()
		stopPressure.Stop()
		if directory != "" {
			_ = os.RemoveAll(directory)
		}
	}()

	var probe *media.Probe
	reasons := make([]string, 0, len(job.Optimize.Reasons))
	reasons = append(reasons, job.Optimize.Reasons...)
	pending := newStringSet(job.Optimize.PendingKeys)
	owned := newStringSet(nil)
	variants := make([]MediaVariant, 0)
	failedKinds := make([]media.VariantKind, 0)
	var lastError *string

	clean := func(keys []string) []string {
		listed := make([]string, len(keys))
		copy(listed, keys)
		if len(listed) == 0 {
			return make([]string, 0)
		}
		failedKeys, err := deps.Storage.Delete(persistent, listed)
		if err != nil {
			failedKeys = listed
		}
		failedSet := make(map[string]struct{}, len(failedKeys))
		for _, key := range failedKeys {
			failedSet[key] = struct{}{}
		}
		for _, key := range listed {
			if _, failed := failedSet[key]; !failed {
				owned.Delete(key)
				pending.Delete(key)
			}
		}
		if len(failedKeys) > 0 {
			deps.log(logCtx, "Could not delete unpublished variant keys", failedKeys)
		}
		return failedKeys
	}

	finish := func(status string, attempts int, nextAttemptAt *time.Time, published *[]MediaVariant) (bool, error) {
		state := FinishedState{
			Status:        status,
			Version:       media.MediaOptimizeVersion,
			Reasons:       nonNilStrings(reasons),
			Attempts:      attempts,
			NextAttemptAt: platform.CopyPointer(nextAttemptAt),
			PendingKeys:   pending.Values(),
			FailedKinds:   nonNilVariantKinds(failedKinds),
			LastError:     platform.CopyPointer(lastError),
			UpdatedAt:     nowFn(),
		}
		if published != nil {
			state.PendingKeys = make([]string, 0)
		}
		if state.PendingKeys == nil {
			state.PendingKeys = make([]string, 0)
		}
		return deps.Store.Finish(persistent, job, state, probe, published)
	}

	skip := func(reason string) (bool, error) {
		if reason != "" {
			reasons = []string{reason}
		}
		if err := checkInterruption(jobCtx); err != nil {
			return false, err
		}
		return finish("skipped", job.Optimize.Attempts, nil, nil)
	}

	publish := func() (bool, error) {
		if err := checkInterruption(jobCtx); err != nil {
			return false, err
		}
		published, err := finish("done", job.Optimize.Attempts, nil, &variants)
		if err != nil {
			deps.log(logCtx, "Could not confirm media publication", errorText(err))
			return false, nil
		}
		if !published {
			clean(owned.Values())
		}
		return published, nil
	}

	runTry := func() (bool, error) {
		if exhausted {
			clean(pending.Values())
			lastError = platform.Pointer("Lease expired on the final attempt")
			if _, err := finish("failed", job.Optimize.Attempts, nil, nil); err != nil {
				return false, err
			}
			return false, nil
		}
		if err := checkInterruption(jobCtx); err != nil {
			return false, err
		}
		if failed := clean(pending.Values()); len(failed) > 0 {
			return false, errors.New("Could not clean a previous attempt")
		}
		if err := checkInterruption(jobCtx); err != nil {
			return false, err
		}
		if job.MediaType == "audio" {
			return skip("audio")
		}
		if job.Bytes > maxInputBytes {
			return skip("too_large")
		}
		var err error
		directory, err = createJobDirectory(deps.Directory, random)
		if err != nil {
			return false, err
		}
		input := filepath.Join(directory, "original")
		result, err := deps.Storage.Download(jobCtx, job, input)
		if err != nil {
			return false, err
		}
		if result == DownloadLarge {
			return skip("too_large")
		}
		nextProbe, probeErr := deps.Probe(jobCtx, input, job)
		if probeErr != nil {
			var mediaProbeErr *media.MediaProbeError
			if errors.As(probeErr, &mediaProbeErr) && mediaProbeErr.Code != media.ProbeErrorTimeout {
				probe = nil
				return skip("unsupported")
			}
			return false, probeErr
		}
		probe = nextProbe
		plan := media.ClassifyMedia(probe, media.AssetInfo{MimeType: job.MimeType, MediaType: job.MediaType})
		reasons = make([]string, 0, len(plan.Reasons))
		for _, reason := range plan.Reasons {
			reasons = append(reasons, string(reason))
		}
		if plan.Status == "skipped" {
			return skip("")
		}

		for index, copy := range plan.Copies {
			if err := checkInterruption(jobCtx); err != nil {
				return false, err
			}
			if index > 0 {
				if deps.ReadPressure == nil {
					return false, errors.New("host pressure reader is not configured")
				}
				pressure, err := deps.ReadPressure(jobCtx)
				if err != nil {
					return false, err
				}
				if !media.CanStartEncode(pressure) {
					return false, &jobInterrupted{kind: interruptPressure}
				}
			}
			if err := checkInterruption(jobCtx); err != nil {
				return false, err
			}
			definition, ok := media.VariantFiles[copy.Kind]
			if !ok {
				return false, errors.New("media: unsupported variant kind")
			}
			output := filepath.Join(directory, "variant."+definition.Ext)
			copyErr := func() error {
				defer func() { _ = os.Remove(output) }()
				encoded, err := deps.Encode(jobCtx, input, output, probe, copy)
				if err != nil {
					if interrupted := interruptedError(jobCtx, err); interrupted != nil {
						return interrupted
					}
					failedKinds = append(failedKinds, copy.Kind)
					lastError = platform.Pointer(errorText(err))
					return nil
				}
				if err := checkInterruption(jobCtx); err != nil {
					return err
				}
				if encoded == nil {
					return nil
				}
				s3Key, err := variantKeyWith(job.S3Key, copy.Kind, random)
				if err != nil {
					if interrupted := interruptedError(jobCtx, err); interrupted != nil {
						return interrupted
					}
					failedKinds = append(failedKinds, copy.Kind)
					lastError = platform.Pointer(errorText(err))
					return nil
				}
				tracked, err := deps.Store.TrackUpload(persistent, job, s3Key, nowFn())
				if err != nil {
					if interrupted := interruptedError(jobCtx, err); interrupted != nil {
						return interrupted
					}
					failedKinds = append(failedKinds, copy.Kind)
					lastError = platform.Pointer(errorText(err))
					return nil
				}
				if !tracked {
					return &jobInterrupted{kind: interruptLost}
				}
				// The key is durable before PutObject, even when the request outcome is uncertain.
				pending.Add(s3Key)
				owned.Add(s3Key)
				if err := checkInterruption(jobCtx); err != nil {
					return err
				}
				variant := MediaVariant{
					Kind:      copy.Kind,
					Remux:     copy.Remux,
					S3Key:     s3Key,
					MimeType:  definition.MimeType,
					Bytes:     encoded.Bytes,
					Width:     encoded.Width,
					Height:    encoded.Height,
					Alpha:     encoded.Alpha,
					Version:   media.MediaOptimizeVersion,
					CreatedAt: nowFn(),
				}
				if err := deps.Storage.Upload(jobCtx, s3Key, output, variant); err != nil {
					if interrupted := interruptedError(jobCtx, err); interrupted != nil {
						return interrupted
					}
					failedKinds = append(failedKinds, copy.Kind)
					lastError = platform.Pointer(errorText(err))
					return nil
				}
				variants = append(variants, variant)
				return nil
			}()
			if copyErr != nil {
				return false, copyErr
			}
		}

		if len(variants) == 0 && len(failedKinds) > 0 {
			message := "All copies failed"
			if lastError != nil {
				message = *lastError
			}
			return false, errors.New(message)
		}
		publishedKeys := make(map[string]struct{}, len(variants))
		for _, variant := range variants {
			publishedKeys[variant.S3Key] = struct{}{}
		}
		toClean := make([]string, 0)
		for _, key := range owned.Values() {
			if _, published := publishedKeys[key]; !published {
				toClean = append(toClean, key)
			}
		}
		if failed := clean(toClean); len(failed) > 0 {
			return false, errors.New("Could not clean failed uploads")
		}
		return publish()
	}

	published, err := runTry()
	if err == nil {
		return published, nil
	}
	if exhausted {
		return false, err
	}
	if kind := interruptionKind(jobCtx, err); kind != "" {
		if kind == interruptLost {
			clean(owned.Values())
		} else {
			clean(pending.Values())
		}
		if kind != interruptLost {
			attempts := job.Optimize.Attempts - 1
			if attempts < 0 {
				attempts = 0
			}
			if _, finishErr := finish("pending", attempts, nil, nil); finishErr != nil {
				return false, finishErr
			}
		}
		return false, nil
	}

	lastError = platform.Pointer(errorText(err))
	clean(pending.Values())
	attempts := job.Optimize.Attempts
	var finishErr error
	if attempts >= maxAttempts {
		_, finishErr = finish("failed", attempts, nil, nil)
	} else {
		next := nowFn().Add(retryDelayForAttempt(attempts))
		_, finishErr = finish("pending", attempts, &next, nil)
	}
	if finishErr != nil {
		return false, finishErr
	}
	deps.log(logCtx, "Job failed", map[string]any{
		"id":       job.ID,
		"attempts": attempts,
		"error":    *lastError,
	})
	return false, nil
}

// OptimizePass builds the bounded pass function: host load gate, deletion
// sweep at most every five minutes, expired third-lease cleanup, and
// alternating newest-first fresh/backfill claims with a durable backfill cap.
func OptimizePass(deps *OptimizeDependencies, backfillLimit *int64) func(context.Context) (PassResult, error) {
	var backfilled int64
	preferBackfill := false
	nextDeletionSweep := int64(0)
	return func(ctx context.Context) (PassResult, error) {
		if ctx == nil {
			ctx = context.Background()
		}
		if ctx.Err() != nil {
			return PassResult{}, nil
		}
		if deps == nil || deps.Store == nil || deps.ReadPressure == nil {
			return PassResult{}, errors.New("media optimize dependencies are missing")
		}
		pressure, err := deps.ReadPressure(ctx)
		if err != nil {
			return PassResult{}, err
		}
		if ctx.Err() != nil || !media.CanStartEncode(pressure) {
			return PassResult{}, nil
		}
		nowFn := deps.Now
		if nowFn == nil {
			nowFn = time.Now
		}
		now := nowFn()
		nowMS := now.UnixMilli()
		if ctx.Err() == nil && deps.SweepDeletions != nil && nowMS >= nextDeletionSweep {
			nextDeletionSweep = nowMS + deletionSweepInterval.Milliseconds()
			swept, err := deps.SweepDeletions(ctx, now)
			if err != nil {
				return PassResult{}, err
			}
			if swept.Events != 0 || swept.Failed {
				return PassResult{Events: swept.Events, Failed: swept.Failed}, nil
			}
		}
		claim := func(queue OptimizeQueue) (*ClaimedMedia, error) {
			if ctx.Err() != nil {
				return nil, nil
			}
			token, err := randomHex(deps.random, 16)
			if err != nil {
				return nil, err
			}
			return deps.Store.Claim(ctx, queue, token, nowFn())
		}
		expired, err := claim(QueueExhausted)
		if err != nil {
			return PassResult{}, err
		}
		if expired != nil {
			if _, err := OptimizeJob(ctx, expired, deps, true); err != nil {
				return PassResult{}, err
			}
			return PassResult{Events: 1, Failed: true}, nil
		}
		queues := []OptimizeQueue{QueueFresh, QueueBackfill}
		if preferBackfill {
			queues = []OptimizeQueue{QueueBackfill, QueueFresh}
		}
		for _, queue := range queues {
			if queue == QueueBackfill && backfillLimit != nil && backfilled >= *backfillLimit {
				continue
			}
			job, err := claim(queue)
			if err != nil {
				return PassResult{}, err
			}
			if job == nil {
				continue
			}
			if queue == QueueBackfill {
				backfilled++
			}
			preferBackfill = queue == QueueFresh
			ok, err := OptimizeJob(ctx, job, deps, false)
			if err != nil {
				return PassResult{}, err
			}
			return PassResult{Events: 1, Failed: !ok}, nil
		}
		return PassResult{}, nil
	}
}
