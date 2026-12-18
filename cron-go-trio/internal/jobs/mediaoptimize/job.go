package mediaoptimize

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/media"
	"dimacron/internal/objectstore"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type attempt struct {
	*worker
	asset          *asset
	passCtx        context.Context
	dir            string
	probe          *media.Probe
	reasons        []media.OptimizeReason
	pending, owned []string
	variants       []bson.M
	failedKinds    []media.VariantKind
	lastError      *string
}

func errorTail(err error) *string {
	text := []rune(err.Error())
	tail := string(text[max(0, len(text)-2000):])
	return &tail
}

func (j *attempt) clean(keys []string) bool {
	if len(keys) == 0 {
		return true
	}
	failed := j.deleteKeys(j.passCtx, keys)
	removed := make(map[string]bool, len(keys))
	for _, key := range keys {
		removed[key] = true
	}
	for _, key := range failed {
		delete(removed, key)
	}
	deleted := func(key string) bool { return removed[key] }
	j.pending = slices.DeleteFunc(j.pending, deleted)
	j.owned = slices.DeleteFunc(j.owned, deleted)
	if len(failed) > 0 {
		j.env.Log.Warn("media-optimize: Could not delete unpublished variant keys", core.Fields{"count": len(failed)})
	}
	return len(failed) == 0
}

func (j *attempt) finish(status media.OptimizeStatus, attempts int, next *time.Time) (bool, error) {
	now := j.env.Clock.Now()
	pending := j.pending
	set := bson.M{}
	if status == media.StatusDone {
		pending = []string{}
		set["variants"] = j.variants
	}
	if j.probe != nil {
		set["probe"] = probeDocument(*j.probe)
	}
	set["optimize"] = bson.M{"status": string(status), "attempts": attempts, "nextAttemptAt": next, "reasons": j.reasons,
		"failedKinds": j.failedKinds, "lastError": j.lastError, "version": media.MediaOptimizeVersion,
		"pendingKeys": pending, "updatedAt": now, "claim": nil, "leaseUntil": nil}
	return j.store.finish(j.passCtx, j.asset, now, set)
}

func (w *worker) optimize(parent context.Context, a *asset, terminal bool) (success bool, err error) {
	ctx, stop := w.monitor(parent, a)
	j := &attempt{worker: w, asset: a, passCtx: parent, pending: objectstore.UniqueKeys(a.State.Pending),
		reasons: append([]media.OptimizeReason{}, a.State.Reasons...), variants: []bson.M{}, failedKinds: []media.VariantKind{}}
	defer func() {
		stop()
		if j.dir != "" {
			if cleanupErr := media.CleanupWorkDir(j.dir); cleanupErr != nil {
				success = false
				err = errors.Join(err, cleanupErr)
			}
		}
	}()
	attempts := a.State.Attempts
	if terminal {
		j.clean(j.pending)
		j.lastError = errorTail(errors.New("Lease expired on the final attempt"))
		_, err = j.finish(media.StatusFailed, attempts, nil)
		return false, err
	}
	success, err = j.process(ctx)
	if err == nil {
		return success, nil
	}
	if errors.Is(err, errUncertain) {
		// Mongo may already point at the uploaded objects. Only a subsequent
		// lease that still sees pendingKeys may delete them.
		w.env.Log.Warn("media-optimize: Could not confirm media publication", nil)
		return false, nil
	}
	if interrupted := w.interrupted(ctx); interrupted != nil {
		err = interrupted
	}
	if errors.Is(err, errLost) {
		j.clean(j.owned)
		return false, nil
	}
	j.clean(j.pending)
	if errors.Is(err, errPressure) || errors.Is(err, context.Canceled) {
		_, err = j.finish(media.StatusPending, max(0, attempts-1), nil)
		return false, err
	}
	j.lastError = errorTail(err)
	if attempts >= maxAttempts {
		_, err = j.finish(media.StatusFailed, attempts, nil)
	} else {
		delay := 10 * time.Minute
		if attempts == 2 {
			delay = time.Hour
		}
		next := w.env.Clock.Now().Add(delay)
		var stored bool
		stored, err = j.finish(media.StatusPending, attempts, &next)
		if stored && err == nil {
			core.WorkerRetry(w.env)
		}
	}
	w.env.Log.Warn("media-optimize: Job failed", core.Fields{"id": a.ID.Hex(), "attempts": attempts})
	return false, err
}

func (j *attempt) skip(ctx context.Context, reason media.OptimizeReason) (bool, error) {
	if reason != "" {
		j.reasons = []media.OptimizeReason{reason}
	}
	if err := j.interrupted(ctx); err != nil {
		return false, err
	}
	return j.finish(media.StatusSkipped, j.asset.State.Attempts, nil)
}

func (j *attempt) process(ctx context.Context) (bool, error) {
	if err := j.interrupted(ctx); err != nil {
		return false, err
	}
	if !j.clean(j.pending) {
		return false, errors.New("Could not clean a previous attempt")
	}
	if err := j.interrupted(ctx); err != nil {
		return false, err
	}
	a := j.asset
	if a.Type == media.MediaTypeAudio {
		return j.skip(ctx, media.ReasonAudio)
	}
	if a.Bytes > media.MaxInputBytes {
		return j.skip(ctx, media.ReasonTooLarge)
	}
	dir, err := media.CreateJobDir(j.directory)
	if err != nil {
		return false, err
	}
	j.dir = dir
	input := filepath.Join(dir, "original")
	err = j.objects.Download(ctx, a.Key, input, media.MaxInputBytes, transferTimeout)
	if errors.Is(err, objectstore.ErrTooLarge) {
		return j.skip(ctx, media.ReasonTooLarge)
	}
	if err != nil {
		return false, err
	}
	filename := a.Original
	if filename == "" {
		filename = a.File
	}
	probe, err := j.tools.ProbeWorkerFile(ctx, input, media.ProbeOptions{Timeout: 20 * time.Second, MIMEType: a.MIME, FileName: filename})
	if err != nil {
		var probeErr *media.ProbeError
		if errors.As(err, &probeErr) && probeErr.Code != media.ProbeErrTimeout {
			return j.skip(ctx, media.ReasonUnsupported)
		}
		return false, err
	}
	j.probe = &probe
	plan := media.ClassifyMedia(probe, media.AssetInfo{MIMEType: a.MIME, MediaType: a.Type})
	j.reasons = plan.Reasons
	if plan.Status == media.StatusSkipped {
		return j.skip(ctx, "")
	}
	for i, spec := range plan.Copies {
		if err := j.interrupted(ctx); err != nil {
			return false, err
		}
		if i > 0 {
			p, err := j.tools.ReadHostPressure()
			if err != nil {
				return false, err
			}
			if !media.CanStartEncode(p) {
				return false, errPressure
			}
			if err := j.interrupted(ctx); err != nil {
				return false, err
			}
		}
		file, _ := media.VariantFile(spec.Kind)
		output := filepath.Join(dir, "variant."+file.Ext)
		err := j.encode(ctx, input, output, spec, file.MIMEType)
		if e := media.CleanupFile(output); e != nil {
			return false, e
		}
		if err != nil {
			if interrupted := j.interrupted(ctx); interrupted != nil {
				return false, interrupted
			}
			if errors.Is(err, errLost) {
				return false, err
			}
			j.failedKinds = append(j.failedKinds, spec.Kind)
			j.lastError = errorTail(err)
		}
	}
	if len(j.variants) == 0 && len(j.failedKinds) > 0 {
		return false, errors.New(*j.lastError)
	}
	published := map[string]bool{}
	for _, v := range j.variants {
		published[doc.String(v, "s3Key")] = true
	}
	var orphaned []string
	for _, key := range j.owned {
		if !published[key] {
			orphaned = append(orphaned, key)
		}
	}
	if !j.clean(orphaned) {
		return false, errors.New("Could not clean failed uploads")
	}
	if err := j.interrupted(ctx); err != nil {
		return false, err
	}
	publishedOK, err := j.finish(media.StatusDone, a.State.Attempts, nil)
	if err != nil {
		return false, errUncertain
	}
	if !publishedOK {
		j.clean(j.owned)
	}
	return publishedOK, nil
}

func (j *attempt) encode(ctx context.Context, input, output string, spec media.Copy, mime string) error {
	encoded, err := j.tools.EncodeVariant(ctx, input, output, *j.probe, spec)
	if err != nil {
		return err
	}
	if err := j.interrupted(ctx); err != nil {
		return err
	}
	if encoded == nil {
		return nil
	}
	key, err := media.VariantKey(j.asset.Key, spec.Kind)
	if err != nil {
		return err
	}
	owned, err := j.store.track(j.passCtx, j.asset, key, j.env.Clock.Now())
	if err != nil {
		return err
	}
	if !owned {
		return errLost
	}
	// Track before PUT, including when a timeout leaves the upload ambiguous.
	j.pending = append(j.pending, key)
	j.owned = append(j.owned, key)
	if err := j.interrupted(ctx); err != nil {
		return err
	}
	variant := bson.M{"s3Key": key, "mimeType": mime, "version": media.MediaOptimizeVersion, "createdAt": j.env.Clock.Now(),
		"kind": string(spec.Kind), "remux": spec.Remux, "bytes": doc.NumberValue(float64(encoded.Bytes)),
		"width": doc.NumberValue(encoded.Width), "height": doc.NumberValue(encoded.Height), "alpha": encoded.Alpha}
	if err := j.objects.UploadVariant(ctx, key, output, mime, encoded.Bytes, transferTimeout); err != nil {
		return err
	}
	j.variants = append(j.variants, variant)
	return nil
}
