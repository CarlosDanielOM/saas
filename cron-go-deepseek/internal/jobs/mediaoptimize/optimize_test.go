package mediaoptimize

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/media"
)

type patternReader struct {
	mu   sync.Mutex
	next byte
}

func (r *patternReader) Read(buffer []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := range buffer {
		r.next++
		buffer[index] = r.next
	}
	return len(buffer), nil
}

type fakeTask struct {
	scheduler *fakeScheduler
	interval  time.Duration
	fn        func()
	stopped   bool
}

func (t *fakeTask) Stop() {
	t.scheduler.mu.Lock()
	t.stopped = true
	t.scheduler.mu.Unlock()
}

type fakeScheduler struct {
	mu    sync.Mutex
	tasks []*fakeTask
}

func (s *fakeScheduler) Every(interval time.Duration, fn func()) Ticker {
	task := &fakeTask{scheduler: s, interval: interval, fn: fn}
	s.mu.Lock()
	s.tasks = append(s.tasks, task)
	s.mu.Unlock()
	return task
}

func (s *fakeScheduler) Tick(interval time.Duration) int {
	s.mu.Lock()
	tasks := make([]*fakeTask, 0)
	for _, task := range s.tasks {
		if task.interval == interval && !task.stopped {
			tasks = append(tasks, task)
		}
	}
	s.mu.Unlock()
	for _, task := range tasks {
		task.fn()
	}
	return len(tasks)
}

type finishRecord struct {
	state    FinishedState
	probe    *media.Probe
	variants []MediaVariant
	hasVars  bool
}

type logEntry struct {
	message string
	details any
}

type fixture struct {
	t         *testing.T
	dir       string
	job       *ClaimedMedia
	deps      *OptimizeDependencies
	scheduler *fakeScheduler
	store     *fakeStore
	storage   *fakeStorage

	now          time.Time
	mono         time.Duration
	pressure     media.HostPressure
	owner        string
	deleted      bool
	pending      map[string]bool
	objects      map[string]bool
	variants     []MediaVariant
	finished     *finishRecord
	calls        [][]string
	logs         []logEntry
	encodeCalls  int
	probeCalls   int
	uploadCalls  int
	heartbeatErr error

	downloadFn     func(context.Context, *ClaimedMedia, string) (DownloadResult, error)
	uploadFn       func(context.Context, string, string, MediaVariant) error
	deleteFn       func(context.Context, []string) ([]string, error)
	probeFn        func(context.Context, string, *ClaimedMedia) (*media.Probe, error)
	encodeFn       func(context.Context, string, string, *media.Probe, media.VariantCopy) (*media.EncodedFile, error)
	readPressureFn func(context.Context) (media.HostPressure, error)
	heartbeatFn    func(context.Context, *ClaimedMedia, time.Time) (bool, error)
	trackUploadFn  func(context.Context, *ClaimedMedia, string, time.Time) (bool, error)
	finishFn       func(context.Context, *ClaimedMedia, FinishedState, *media.Probe, *[]MediaVariant) (bool, error)
	claimFn        func(context.Context, OptimizeQueue, string, time.Time) (*ClaimedMedia, error)
}

type fakeStore struct {
	f *fixture
}

type fakeStorage struct {
	f *fixture
}

func floatPtr(value float64) *float64 {
	return &value
}

func probeVideo(fps float64) *media.Probe {
	return &media.Probe{
		FormatName:  media.MOVFormat,
		Container:   "mov",
		VCodec:      "h264",
		VProfile:    "High",
		PixFmt:      "yuv420p",
		Width:       floatPtr(640),
		Height:      floatPtr(480),
		FPS:         floatPtr(fps),
		DurationSec: floatPtr(8),
		ProbedAt:    time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC),
	}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		t:         t,
		dir:       t.TempDir(),
		now:       time.Date(2026, 12, 4, 2, 0, 0, 0, time.UTC),
		pressure:  media.HostPressure{Load: 1, AvailableMiB: 16_000},
		owner:     "existing-token",
		pending:   map[string]bool{},
		objects:   map[string]bool{},
		variants:  make([]MediaVariant, 0),
		scheduler: &fakeScheduler{},
	}
	f.job = &ClaimedMedia{
		ID:        "0123456789abcdef01234567",
		Claim:     "existing-token",
		S3Key:     "files/original.mp4",
		FileName:  "original.mp4",
		MimeType:  "video/mp4",
		MediaType: "video",
		Bytes:     42,
		Optimize: MediaOptimizeState{
			Status:      "running",
			Version:     1,
			Reasons:     make([]string, 0),
			Attempts:    1,
			PendingKeys: make([]string, 0),
			FailedKinds: make([]media.VariantKind, 0),
			UpdatedAt:   f.now,
		},
	}
	f.store = &fakeStore{f: f}
	f.storage = &fakeStorage{f: f}
	f.deps = &OptimizeDependencies{
		Store:     f.store,
		Storage:   f.storage,
		Directory: f.dir,
		ReadPressure: func(ctx context.Context) (media.HostPressure, error) {
			if f.readPressureFn != nil {
				return f.readPressureFn(ctx)
			}
			return f.pressure, nil
		},
		Probe: func(ctx context.Context, path string, job *ClaimedMedia) (*media.Probe, error) {
			f.probeCalls++
			if f.probeFn != nil {
				return f.probeFn(ctx, path, job)
			}
			return probeVideo(25), nil
		},
		Encode: func(ctx context.Context, input, output string, probe *media.Probe, copy media.VariantCopy) (*media.EncodedFile, error) {
			f.encodeCalls++
			if f.encodeFn != nil {
				return f.encodeFn(ctx, input, output, probe, copy)
			}
			return &media.EncodedFile{Bytes: 20, Width: 640, Height: 480, Alpha: false}, nil
		},
		Log: func(_ context.Context, message string, details any) {
			f.logs = append(f.logs, logEntry{message: message, details: details})
		},
		Now:       func() time.Time { return f.now },
		Monotonic: func() time.Duration { return f.mono },
		Scheduler: f.scheduler,
		random:    &patternReader{},
	}
	return f
}

func (f *fixture) record(parts ...string) {
	f.calls = append(f.calls, append([]string(nil), parts...))
}

func (f *fixture) owns(job *ClaimedMedia) bool {
	return job != nil && job.Claim == f.owner && !f.deleted
}

func copyStrings(values []string) []string {
	if values == nil {
		return nil
	}
	out := make([]string, len(values))
	copy(out, values)
	return out
}

func copyKinds(values []media.VariantKind) []media.VariantKind {
	if values == nil {
		return nil
	}
	out := make([]media.VariantKind, len(values))
	copy(out, values)
	return out
}

func copyFinished(state FinishedState) FinishedState {
	out := state
	out.Reasons = copyStrings(state.Reasons)
	out.PendingKeys = copyStrings(state.PendingKeys)
	out.FailedKinds = copyKinds(state.FailedKinds)
	if state.NextAttemptAt != nil {
		next := *state.NextAttemptAt
		out.NextAttemptAt = &next
	}
	if state.LastError != nil {
		text := *state.LastError
		out.LastError = &text
	}
	return out
}

func (f *fixture) commitFinish(job *ClaimedMedia, state FinishedState, probe *media.Probe, variants *[]MediaVariant) bool {
	if !f.owns(job) {
		return false
	}
	record := &finishRecord{state: copyFinished(state), probe: probe}
	if variants != nil {
		record.variants = append([]MediaVariant(nil), (*variants)...)
		record.hasVars = true
		f.variants = append([]MediaVariant(nil), (*variants)...)
	}
	f.finished = record
	f.pending = make(map[string]bool, len(state.PendingKeys))
	for _, key := range state.PendingKeys {
		f.pending[key] = true
	}
	return true
}

func (f *fixture) defaultUpload(key string, variant MediaVariant) error {
	f.uploadCalls++
	f.objects[key] = true
	return nil
}

func (f *fixture) defaultDelete(keys []string) []string {
	for _, key := range keys {
		delete(f.objects, key)
	}
	return make([]string, 0)
}

func (s *fakeStore) Claim(ctx context.Context, queue OptimizeQueue, token string, now time.Time) (*ClaimedMedia, error) {
	if s.f.claimFn != nil {
		return s.f.claimFn(ctx, queue, token, now)
	}
	return nil, nil
}

func (s *fakeStore) Heartbeat(ctx context.Context, job *ClaimedMedia, now time.Time) (bool, error) {
	if s.f.heartbeatErr != nil {
		return false, s.f.heartbeatErr
	}
	if s.f.heartbeatFn != nil {
		return s.f.heartbeatFn(ctx, job, now)
	}
	return s.f.owns(job), nil
}

func (s *fakeStore) TrackUpload(ctx context.Context, job *ClaimedMedia, key string, now time.Time) (bool, error) {
	s.f.record("track", key)
	if s.f.trackUploadFn != nil {
		return s.f.trackUploadFn(ctx, job, key, now)
	}
	if !s.f.owns(job) {
		return false, nil
	}
	s.f.pending[key] = true
	return true, nil
}

func (s *fakeStore) Finish(ctx context.Context, job *ClaimedMedia, state FinishedState, probe *media.Probe, variants *[]MediaVariant) (bool, error) {
	s.f.record("finish", state.Status)
	if s.f.finishFn != nil {
		return s.f.finishFn(ctx, job, state, probe, variants)
	}
	return s.f.commitFinish(job, state, probe, variants), nil
}

func (s *fakeStorage) Download(ctx context.Context, job *ClaimedMedia, path string) (DownloadResult, error) {
	s.f.record("download")
	if s.f.downloadFn != nil {
		return s.f.downloadFn(ctx, job, path)
	}
	return Downloaded, nil
}

func (s *fakeStorage) Upload(ctx context.Context, key, path string, variant MediaVariant) error {
	s.f.record("upload", key)
	if !s.f.pending[key] {
		s.f.t.Errorf("key has to reach Mongo before upload: %s", key)
	}
	if s.f.uploadFn != nil {
		return s.f.uploadFn(ctx, key, path, variant)
	}
	return s.f.defaultUpload(key, variant)
}

func (s *fakeStorage) Delete(ctx context.Context, keys []string) ([]string, error) {
	s.f.record(append([]string{"delete"}, keys...)...)
	if s.f.deleteFn != nil {
		return s.f.deleteFn(ctx, keys)
	}
	return s.f.defaultDelete(keys), nil
}

func TestOptimizeJobPublishesTrackedOutputAndCleansCrashKeysFirst(t *testing.T) {
	f := newFixture(t)
	f.job.Optimize.PendingKeys = []string{"old-output"}
	f.pending["old-output"] = true
	f.objects["old-output"] = true
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if err != nil || !ok {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if len(f.calls) < 2 || !reflect.DeepEqual(f.calls[0], []string{"delete", "old-output"}) ||
		!reflect.DeepEqual(f.calls[1], []string{"download"}) {
		t.Fatalf("initial calls = %#v", f.calls)
	}
	if f.finished == nil || f.finished.state.Status != "done" || len(f.finished.state.PendingKeys) != 0 {
		t.Fatalf("finished = %#v", f.finished)
	}
	if f.finished.probe == nil {
		t.Fatal("done finish must store the probe")
	}
	if len(f.variants) != 1 {
		t.Fatalf("variants = %#v", f.variants)
	}
	variant := f.variants[0]
	if !strings.HasPrefix(variant.S3Key, "files/opt/") || !strings.HasSuffix(variant.S3Key, "-h264.mp4") ||
		len(variant.S3Key) != len("files/opt/")+16+len("-h264.mp4") {
		t.Fatalf("variant key = %q", variant.S3Key)
	}
	if variant.Kind != media.VariantH264 || !variant.Remux || variant.MimeType != "video/mp4" ||
		variant.Bytes != 20 || variant.Width != 640 || variant.Height != 480 || variant.Version != media.MediaOptimizeVersion ||
		!variant.CreatedAt.Equal(f.now) {
		t.Fatalf("variant = %#v", variant)
	}
	if len(f.objects) != 1 || !f.objects[variant.S3Key] {
		t.Fatalf("objects = %#v", f.objects)
	}
	if entries, _ := os.ReadDir(f.dir); len(entries) != 0 {
		t.Fatalf("job directory left files: %#v", entries)
	}
}

func TestOptimizeJobStalePublisherDeletesOnlyOwnKeys(t *testing.T) {
	f := newFixture(t)
	f.uploadFn = func(_ context.Context, key, _ string, variant MediaVariant) error {
		if err := f.defaultUpload(key, variant); err != nil {
			return err
		}
		f.owner = "winner"
		f.pending["winner-s3-key"] = true
		f.objects["winner-s3-key"] = true
		return nil
	}
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if err != nil || ok {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if len(f.objects) != 1 || !f.objects["winner-s3-key"] {
		t.Fatalf("objects = %#v", f.objects)
	}
	if f.finished != nil {
		t.Fatalf("finished = %#v", f.finished)
	}
	if !f.pending["winner-s3-key"] {
		t.Fatalf("winner pending lost: %#v", f.pending)
	}
}

func TestOptimizeJobWinningPublicationSurvivesLostMongoAck(t *testing.T) {
	f := newFixture(t)
	f.finishFn = func(_ context.Context, job *ClaimedMedia, state FinishedState, probe *media.Probe, variants *[]MediaVariant) (bool, error) {
		committed := f.commitFinish(job, state, probe, variants)
		return committed, errors.New("simulated dropped reply")
	}
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if err != nil || ok {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if f.finished == nil || f.finished.state.Status != "done" {
		t.Fatalf("finished = %#v", f.finished)
	}
	if len(f.objects) != 1 || !f.objects[f.variants[0].S3Key] {
		t.Fatalf("objects = %#v", f.objects)
	}
	found := false
	for _, entry := range f.logs {
		if entry.message == "Could not confirm media publication" && entry.details == "simulated dropped reply" {
			found = true
		}
	}
	if !found {
		t.Fatalf("logs = %#v", f.logs)
	}
	for _, call := range f.calls {
		if call[0] == "delete" {
			t.Fatalf("uncertain publish must not delete keys: %#v", f.calls)
		}
	}
}

func TestOptimizeJobDeletionDuringEncodePreventsUpload(t *testing.T) {
	f := newFixture(t)
	f.encodeFn = func(context.Context, string, string, *media.Probe, media.VariantCopy) (*media.EncodedFile, error) {
		f.deleted = true
		f.objects["reupload-original.mp4"] = true
		return &media.EncodedFile{Bytes: 20, Width: 640, Height: 480}, nil
	}
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if err != nil || ok {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if len(f.objects) != 1 || !f.objects["reupload-original.mp4"] {
		t.Fatalf("objects = %#v", f.objects)
	}
	if f.finished != nil {
		t.Fatalf("finished = %#v", f.finished)
	}
	for _, call := range f.calls {
		if call[0] == "upload" {
			t.Fatalf("deleted row must not upload: %#v", f.calls)
		}
	}
}

func TestOptimizePassExhaustedThirdLeaseCleansKeysAndFails(t *testing.T) {
	f := newFixture(t)
	f.job.Optimize.Attempts = 3
	f.job.Optimize.PendingKeys = []string{"third-try"}
	f.pending["third-try"] = true
	f.objects["third-try"] = true
	f.claimFn = func(_ context.Context, queue OptimizeQueue, _ string, _ time.Time) (*ClaimedMedia, error) {
		if queue != QueueExhausted {
			t.Errorf("unexpected %s claim", queue)
			return nil, nil
		}
		return f.job, nil
	}
	result, err := OptimizePass(f.deps, nil)(context.Background())
	if err != nil {
		t.Fatalf("pass: %v", err)
	}
	if result.Events != 1 || !result.Failed {
		t.Fatalf("result = %#v", result)
	}
	if f.finished == nil || f.finished.state.Status != "failed" || f.finished.state.Attempts != 3 {
		t.Fatalf("finished = %#v", f.finished)
	}
	if len(f.objects) != 0 || f.encodeCalls != 0 || f.probeCalls != 0 {
		t.Fatalf("objects=%#v encode=%d probe=%d", f.objects, f.encodeCalls, f.probeCalls)
	}
	want := [][]string{{"delete", "third-try"}, {"finish", "failed"}}
	if !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("calls = %#v, want %#v", f.calls, want)
	}
}

func TestOptimizeJobShutdownAndPressureRefundAttempts(t *testing.T) {
	t.Run("shutdown", func(t *testing.T) {
		f := newFixture(t)
		f.probeFn = func(context.Context, string, *ClaimedMedia) (*media.Probe, error) {
			return probeVideo(60), nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		f.uploadFn = func(_ context.Context, key, _ string, variant MediaVariant) error {
			if err := f.defaultUpload(key, variant); err != nil {
				return err
			}
			cancel()
			return nil
		}
		ok, err := OptimizeJob(ctx, f.job, f.deps, false)
		if err != nil || ok {
			t.Fatalf("OptimizeJob = %v, %v", ok, err)
		}
		if f.finished == nil || f.finished.state.Status != "pending" || f.finished.state.Attempts != 0 ||
			f.finished.state.NextAttemptAt != nil {
			t.Fatalf("finished = %#v", f.finished)
		}
		if len(f.objects) != 0 || f.encodeCalls != 1 {
			t.Fatalf("objects=%#v encodes=%d", f.objects, f.encodeCalls)
		}
	})
	t.Run("host pressure", func(t *testing.T) {
		f := newFixture(t)
		f.probeFn = func(context.Context, string, *ClaimedMedia) (*media.Probe, error) {
			return probeVideo(60), nil
		}
		f.readPressureFn = func(context.Context) (media.HostPressure, error) {
			return media.HostPressure{Load: 9, AvailableMiB: 15_000}, nil
		}
		ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
		if err != nil || ok {
			t.Fatalf("OptimizeJob = %v, %v", ok, err)
		}
		if f.finished == nil || f.finished.state.Status != "pending" || f.finished.state.Attempts != 0 ||
			f.finished.state.NextAttemptAt != nil {
			t.Fatalf("finished = %#v", f.finished)
		}
		if len(f.objects) != 0 || f.encodeCalls != 1 {
			t.Fatalf("objects=%#v encodes=%d", f.objects, f.encodeCalls)
		}
	})
}

func TestOptimizeJobFailedCleanupKeepsPendingKeysWithBackoff(t *testing.T) {
	f := newFixture(t)
	f.job.Optimize.PendingKeys = []string{"old-key"}
	f.pending["old-key"] = true
	f.deleteFn = func(_ context.Context, keys []string) ([]string, error) {
		return append([]string(nil), keys...), nil
	}
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if err != nil || ok {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if f.finished == nil || f.finished.state.Status != "pending" || f.finished.state.Attempts != 1 {
		t.Fatalf("finished = %#v", f.finished)
	}
	if !reflect.DeepEqual(f.finished.state.PendingKeys, []string{"old-key"}) {
		t.Fatalf("pendingKeys = %#v", f.finished.state.PendingKeys)
	}
	if f.finished.state.NextAttemptAt == nil || !f.finished.state.NextAttemptAt.Equal(f.now.Add(10*time.Minute)) {
		t.Fatalf("nextAttemptAt = %#v", f.finished.state.NextAttemptAt)
	}
	if f.finished.state.LastError == nil || !strings.Contains(*f.finished.state.LastError, "Could not clean a previous attempt") {
		t.Fatalf("lastError = %#v", f.finished.state.LastError)
	}
	if f.probeCalls != 0 {
		t.Fatalf("downloaded/probed after failed cleanup: probe=%d", f.probeCalls)
	}
	for _, call := range f.calls {
		if call[0] == "download" {
			t.Fatalf("cleanup failure must stop before download: %#v", f.calls)
		}
	}
}

func TestOptimizeJobIndependentOutputsPublishWhenOthersFail(t *testing.T) {
	f := newFixture(t)
	f.probeFn = func(context.Context, string, *ClaimedMedia) (*media.Probe, error) {
		return probeVideo(60), nil
	}
	f.encodeFn = func(_ context.Context, _, _ string, _ *media.Probe, copy media.VariantCopy) (*media.EncodedFile, error) {
		if copy.Kind == media.VariantVP9 {
			return nil, errors.New("bad encode")
		}
		return &media.EncodedFile{Bytes: 20, Width: 640, Height: 480}, nil
	}
	f.uploadFn = func(_ context.Context, key, _ string, variant MediaVariant) error {
		if err := f.defaultUpload(key, variant); err != nil {
			return err
		}
		if variant.Kind == media.VariantHEVC {
			return errors.New("upload acknowledgment lost")
		}
		return nil
	}
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if err != nil || !ok {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if f.finished == nil || f.finished.state.Status != "done" {
		t.Fatalf("finished = %#v", f.finished)
	}
	if !reflect.DeepEqual(f.finished.state.FailedKinds, []media.VariantKind{media.VariantVP9, media.VariantHEVC}) {
		t.Fatalf("failedKinds = %#v", f.finished.state.FailedKinds)
	}
	if len(f.variants) != 1 || f.variants[0].Kind != media.VariantH264 {
		t.Fatalf("variants = %#v", f.variants)
	}
	if len(f.objects) != 1 || !f.objects[f.variants[0].S3Key] {
		t.Fatalf("objects = %#v", f.objects)
	}
	if len(f.finished.state.PendingKeys) != 0 {
		t.Fatalf("pendingKeys = %#v", f.finished.state.PendingKeys)
	}
	if f.finished.state.LastError == nil || *f.finished.state.LastError != "upload acknowledgment lost" {
		t.Fatalf("lastError = %#v", f.finished.state.LastError)
	}
}

func TestOptimizePassLoadGateQueueAlternationAndBackfillLimit(t *testing.T) {
	f := newFixture(t)
	f.job.MediaType = "audio"
	claimed := make([]OptimizeQueue, 0)
	f.claimFn = func(_ context.Context, queue OptimizeQueue, token string, _ time.Time) (*ClaimedMedia, error) {
		if queue == QueueExhausted {
			return nil, nil
		}
		claimed = append(claimed, queue)
		f.owner = token
		copied := *f.job
		copied.Claim = token
		return &copied, nil
	}
	pass := OptimizePass(f.deps, int64Ptr(2))
	f.readPressureFn = func(context.Context) (media.HostPressure, error) {
		return media.HostPressure{Load: 1, AvailableMiB: 8100}, nil
	}
	result, err := pass(context.Background())
	if err != nil || result.Events != 0 || len(claimed) != 0 {
		t.Fatalf("gated pass = %#v, %v, claims=%#v", result, err, claimed)
	}
	f.readPressureFn = nil
	for index := 0; index < 6; index++ {
		result, err := pass(context.Background())
		if err != nil || result.Events != 1 || result.Failed {
			t.Fatalf("pass %d = %#v, %v", index, result, err)
		}
	}
	want := []OptimizeQueue{QueueFresh, QueueBackfill, QueueFresh, QueueBackfill, QueueFresh, QueueFresh}
	if !reflect.DeepEqual(claimed, want) {
		t.Fatalf("claims = %#v, want %#v", claimed, want)
	}
}

func int64Ptr(value int64) *int64 {
	return &value
}

func TestOptimizeJobSustainedPressureAbortsInFlightEncode(t *testing.T) {
	f := newFixture(t)
	f.probeFn = func(context.Context, string, *ClaimedMedia) (*media.Probe, error) {
		return probeVideo(60), nil
	}
	started := make(chan struct{})
	var encodingCtx context.Context
	aborted := false
	f.encodeFn = func(ctx context.Context, _, _ string, _ *media.Probe, _ media.VariantCopy) (*media.EncodedFile, error) {
		encodingCtx = ctx
		close(started)
		<-ctx.Done()
		aborted = true
		return nil, context.Cause(ctx)
	}
	resultCh := make(chan struct {
		ok  bool
		err error
	}, 1)
	go func() {
		ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
		resultCh <- struct {
			ok  bool
			err error
		}{ok, err}
	}()
	<-started
	sample := func(load float64) {
		f.readPressureFn = func(context.Context) (media.HostPressure, error) {
			return media.HostPressure{Load: load, AvailableMiB: 16_000}, nil
		}
		f.mono += 5 * time.Second
		if ticks := f.scheduler.Tick(pressureInterval); ticks != 1 {
			t.Fatalf("pressure ticks = %d", ticks)
		}
	}
	sample(17)
	if encodingCtx.Err() != nil {
		t.Fatal("aborted too early")
	}
	sample(17)
	sample(8) // healthy sample resets the sustained-pressure window
	for count := 0; count < 3; count++ {
		sample(17)
		if encodingCtx.Err() != nil {
			t.Fatalf("aborted early after %d severe samples", count+1)
		}
	}
	sample(17)
	if encodingCtx.Err() == nil {
		t.Fatal("expected pressure abort on the fourth severe sample")
	}
	result := <-resultCh
	if result.err != nil || result.ok {
		t.Fatalf("OptimizeJob = %v, %v", result.ok, result.err)
	}
	if !aborted {
		t.Fatal("encode was not canceled")
	}
	if f.finished == nil || f.finished.state.Status != "pending" || f.finished.state.Attempts != 0 {
		t.Fatalf("finished = %#v", f.finished)
	}
}

func TestOptimizePassDeletionSweepLoadGateAndFiveMinuteInterval(t *testing.T) {
	f := newFixture(t)
	f.now = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	sweeps := make([]time.Time, 0)
	f.deps.SweepDeletions = func(_ context.Context, now time.Time) (SweepOutcome, error) {
		sweeps = append(sweeps, now)
		return SweepOutcome{}, nil
	}
	pass := OptimizePass(f.deps, nil)
	f.readPressureFn = func(context.Context) (media.HostPressure, error) {
		return media.HostPressure{Load: 9, AvailableMiB: 16_000}, nil
	}
	if _, err := pass(context.Background()); err != nil {
		t.Fatalf("gated pass: %v", err)
	}
	if len(sweeps) != 0 {
		t.Fatalf("sweeps during load gate = %d", len(sweeps))
	}
	f.readPressureFn = nil
	if _, err := pass(context.Background()); err != nil {
		t.Fatalf("first ready pass: %v", err)
	}
	if len(sweeps) != 1 {
		t.Fatalf("sweeps = %d", len(sweeps))
	}
	f.now = f.now.Add(299_999 * time.Millisecond)
	if _, err := pass(context.Background()); err != nil {
		t.Fatalf("before interval: %v", err)
	}
	if len(sweeps) != 1 {
		t.Fatalf("sweep ran before five minutes: %d", len(sweeps))
	}
	f.now = f.now.Add(time.Millisecond)
	if _, err := pass(context.Background()); err != nil {
		t.Fatalf("at interval: %v", err)
	}
	if len(sweeps) != 2 || sweeps[1].Sub(sweeps[0]) != 5*time.Minute {
		t.Fatalf("sweep interval = %#v", sweeps)
	}
}

func TestOptimizeJobHeartbeatLossAndHeartbeatError(t *testing.T) {
	for _, tc := range []struct {
		name      string
		heartbeat error
		owner     string
		wantLog   string
	}{
		{name: "lost ownership", owner: "winner"},
		{name: "heartbeat error", heartbeat: errors.New("mongo heartbeat timeout"), wantLog: "Heartbeat failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.heartbeatErr = tc.heartbeat
			started := make(chan struct{})
			f.encodeFn = func(ctx context.Context, _, _ string, _ *media.Probe, _ media.VariantCopy) (*media.EncodedFile, error) {
				close(started)
				<-ctx.Done()
				return nil, context.Cause(ctx)
			}
			resultCh := make(chan struct {
				ok  bool
				err error
			}, 1)
			go func() {
				ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
				resultCh <- struct {
					ok  bool
					err error
				}{ok, err}
			}()
			<-started
			if tc.owner != "" {
				f.owner = tc.owner
			}
			if ticks := f.scheduler.Tick(heartbeatInterval); ticks != 1 {
				t.Fatalf("heartbeat ticks = %d", ticks)
			}
			result := <-resultCh
			if result.err != nil || result.ok {
				t.Fatalf("OptimizeJob = %v, %v", result.ok, result.err)
			}
			if f.finished != nil {
				t.Fatalf("lost lease must not finish: %#v", f.finished)
			}
			if tc.wantLog != "" {
				found := false
				for _, entry := range f.logs {
					if entry.message == tc.wantLog {
						found = true
					}
				}
				if !found {
					t.Fatalf("logs = %#v", f.logs)
				}
			}
		})
	}
}

func TestOptimizeJobProbeErrorsRetryOrSkip(t *testing.T) {
	t.Run("timeout retries", func(t *testing.T) {
		f := newFixture(t)
		f.probeFn = func(context.Context, string, *ClaimedMedia) (*media.Probe, error) {
			return nil, &media.MediaProbeError{Code: media.ProbeErrorTimeout, Message: "Media probe timed out"}
		}
		ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
		if err != nil || ok {
			t.Fatalf("OptimizeJob = %v, %v", ok, err)
		}
		if f.finished == nil || f.finished.state.Status != "pending" || f.finished.state.Attempts != 1 ||
			f.finished.state.NextAttemptAt == nil || !f.finished.state.NextAttemptAt.Equal(f.now.Add(10*time.Minute)) {
			t.Fatalf("finished = %#v", f.finished)
		}
		if f.finished.state.LastError == nil || *f.finished.state.LastError != "Media probe timed out" {
			t.Fatalf("lastError = %#v", f.finished.state.LastError)
		}
		if f.finished.probe != nil {
			t.Fatalf("failed probe must not be stored: %#v", f.finished.probe)
		}
	})
	for _, code := range []media.ProbeErrorCode{media.ProbeErrorUnsupported, media.ProbeErrorInvalid} {
		t.Run("skip "+string(code), func(t *testing.T) {
			f := newFixture(t)
			f.probeFn = func(context.Context, string, *ClaimedMedia) (*media.Probe, error) {
				return nil, &media.MediaProbeError{Code: code, Message: "bad media"}
			}
			ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
			if err != nil || !ok {
				t.Fatalf("OptimizeJob = %v, %v", ok, err)
			}
			if f.finished == nil || f.finished.state.Status != "skipped" ||
				!reflect.DeepEqual(f.finished.state.Reasons, []string{"unsupported"}) {
				t.Fatalf("finished = %#v", f.finished)
			}
			if f.finished.probe != nil {
				t.Fatalf("unsupported probe = %#v", f.finished.probe)
			}
		})
	}
}

func TestOptimizeJobEarlySkipsAndDownloadTooLarge(t *testing.T) {
	t.Run("audio", func(t *testing.T) {
		f := newFixture(t)
		f.job.MediaType = "audio"
		ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
		if err != nil || !ok {
			t.Fatalf("OptimizeJob = %v, %v", ok, err)
		}
		if f.finished == nil || f.finished.state.Status != "skipped" ||
			!reflect.DeepEqual(f.finished.state.Reasons, []string{"audio"}) {
			t.Fatalf("finished = %#v", f.finished)
		}
		if len(f.calls) != 1 || f.calls[0][0] != "finish" {
			t.Fatalf("calls = %#v", f.calls)
		}
	})
	t.Run("advertised bytes too large", func(t *testing.T) {
		f := newFixture(t)
		f.job.Bytes = maxInputBytes + 1
		ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
		if err != nil || !ok {
			t.Fatalf("OptimizeJob = %v, %v", ok, err)
		}
		if f.finished == nil || !reflect.DeepEqual(f.finished.state.Reasons, []string{"too_large"}) {
			t.Fatalf("finished = %#v", f.finished)
		}
		if len(f.calls) != 1 || f.calls[0][0] != "finish" {
			t.Fatalf("calls = %#v", f.calls)
		}
	})
	t.Run("stream too large", func(t *testing.T) {
		f := newFixture(t)
		f.downloadFn = func(context.Context, *ClaimedMedia, string) (DownloadResult, error) {
			return DownloadLarge, nil
		}
		ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
		if err != nil || !ok {
			t.Fatalf("OptimizeJob = %v, %v", ok, err)
		}
		if f.finished == nil || f.finished.state.Status != "skipped" ||
			!reflect.DeepEqual(f.finished.state.Reasons, []string{"too_large"}) {
			t.Fatalf("finished = %#v", f.finished)
		}
		if f.probeCalls != 0 {
			t.Fatalf("probe calls = %d", f.probeCalls)
		}
	})
}

func TestOptimizeJobAllCopiesFailAndMultibyteErrorBounded(t *testing.T) {
	f := newFixture(t)
	f.probeFn = func(context.Context, string, *ClaimedMedia) (*media.Probe, error) {
		return probeVideo(60), nil
	}
	message := strings.Repeat("编码失败 🎬", 400)
	f.encodeFn = func(context.Context, string, string, *media.Probe, media.VariantCopy) (*media.EncodedFile, error) {
		return nil, errors.New(message)
	}
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if err != nil || ok {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if f.finished == nil || f.finished.state.Status != "pending" || f.finished.state.Attempts != 1 {
		t.Fatalf("finished = %#v", f.finished)
	}
	if !reflect.DeepEqual(f.finished.state.FailedKinds, []media.VariantKind{media.VariantVP9, media.VariantHEVC, media.VariantH264}) {
		t.Fatalf("failedKinds = %#v", f.finished.state.FailedKinds)
	}
	if !reflect.DeepEqual(f.finished.state.Reasons, []string{"fps"}) {
		t.Fatalf("reasons = %#v", f.finished.state.Reasons)
	}
	if f.finished.state.LastError == nil {
		t.Fatal("lastError missing")
	}
	stored := *f.finished.state.LastError
	if len([]rune(stored)) != maxErrorRunes || !strings.Contains(stored, "🎬") {
		t.Fatalf("lastError runes = %d", len([]rune(stored)))
	}
	if f.encodeCalls != 3 || f.uploadCalls != 0 {
		t.Fatalf("encode=%d upload=%d", f.encodeCalls, f.uploadCalls)
	}
	found := false
	for _, entry := range f.logs {
		if entry.message == "Job failed" {
			fields, _ := entry.details.(map[string]any)
			if fields["id"] == f.job.ID && fields["attempts"] == 1 {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("logs = %#v", f.logs)
	}
	if entries, _ := os.ReadDir(f.dir); len(entries) != 0 {
		t.Fatalf("job directory left files: %#v", entries)
	}
}

func TestOptimizeJobFailureFinishErrorPropagatesWithoutLog(t *testing.T) {
	f := newFixture(t)
	f.downloadFn = func(context.Context, *ClaimedMedia, string) (DownloadResult, error) {
		return "", errors.New("download failed")
	}
	f.finishFn = func(context.Context, *ClaimedMedia, FinishedState, *media.Probe, *[]MediaVariant) (bool, error) {
		return false, errors.New("mongo write failed")
	}
	ok, err := OptimizeJob(context.Background(), f.job, f.deps, false)
	if ok || err == nil || err.Error() != "mongo write failed" {
		t.Fatalf("OptimizeJob = %v, %v", ok, err)
	}
	if f.finished != nil {
		t.Fatalf("finished = %#v", f.finished)
	}
	for _, entry := range f.logs {
		if entry.message == "Job failed" {
			t.Fatalf("finish error must propagate before Job failed log: %#v", f.logs)
		}
	}
}
