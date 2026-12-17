package mediaoptimize

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/media"
	"dimacron/internal/objectstore"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type clock struct {
	core.RealClock
	now             time.Time
	beats, pressure chan time.Time
}

func (c *clock) Now() time.Time { return c.now }
func (c *clock) After(d time.Duration) <-chan time.Time {
	if d == 20*time.Second {
		return c.beats
	}
	if d == 5*time.Second {
		return c.pressure
	}
	return nil
}

type silent struct{ core.Logger }

func (silent) Warn(string, core.Fields) {}

type fixture struct {
	t                                            *testing.T
	w                                            *worker
	clock                                        *clock
	job                                          *asset
	stop                                         context.CancelFunc
	calls                                        []string
	tracked, objects                             map[string]bool
	set                                          bson.M
	probe                                        media.Probe
	pressure                                     media.HostPressure
	lostTrack, lostFinish, uncertain, failDelete bool
	downloadErr, probeErr                        error
	onUpload                                     func(string) error
	onEncode                                     func(context.Context, media.Copy) error
	onClaim                                      func(queue) *asset
	onPressure                                   func() (media.HostPressure, error)
}

func setup(t *testing.T) *fixture {
	t.Helper()
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	c := &clock{now: now, beats: make(chan time.Time, 1), pressure: make(chan time.Time, 8)}
	stopping, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	a := &asset{ID: bson.NewObjectID(), Key: "目录/🌙.mov", Original: "🌙.mov", MIME: "video/mp4", Type: media.MediaTypeVideo}
	a.State.Attempts = 1
	a.State.Token = "mine"
	f := &fixture{t: t, clock: c, job: a, stop: stop, objects: map[string]bool{}, tracked: map[string]bool{},
		pressure: media.HostPressure{Load: 1, AvailableMiB: 12000}, probe: media.Probe{FormatName: media.MovFormat, Container: media.ContainerMOV, VCodec: "h264", VProfile: "High", PixFmt: "yuv420p", Width: 640, Height: 480, CodedWidth: 640, CodedHeight: 480, ProbedAt: now}}
	f.w = &worker{env: &core.Env{Clock: c, Log: silent{}}, store: f, tools: f, objects: f, directory: t.TempDir(), stopping: stopping}
	return f
}
func (f *fixture) claim(_ context.Context, q queue, token string, _ time.Time) (*asset, error) {
	if len(token) != 32 {
		f.t.Fatal("bad token")
	}
	if f.onClaim != nil {
		return f.onClaim(q), nil
	}
	return nil, nil
}
func (f *fixture) heartbeat(context.Context, *asset, time.Time) (bool, error) { return false, nil }
func (f *fixture) track(_ context.Context, _ *asset, key string, _ time.Time) (bool, error) {
	f.calls = append(f.calls, "track")
	if f.lostTrack {
		return false, nil
	}
	f.tracked[key] = true
	return true, nil
}
func (f *fixture) finish(_ context.Context, _ *asset, _ time.Time, set bson.M) (bool, error) {
	f.calls = append(f.calls, "finish")
	if f.lostFinish {
		return false, nil
	}
	// Round-trip the actual update so BSON null, number and array types matter.
	data, err := bson.Marshal(set)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := bson.Unmarshal(data, &f.set); err != nil {
		f.t.Fatal(err)
	}
	if f.uncertain {
		return false, errors.New("dropped acknowledgment")
	}
	return true, nil
}
func (f *fixture) Download(_ context.Context, key, path string, limit int64, d time.Duration) error {
	if key != f.job.Key || limit != 210000000 || d != 90*time.Second {
		f.t.Fatal("bad download")
	}
	f.calls = append(f.calls, "download")
	if f.downloadErr != nil {
		return f.downloadErr
	}
	return os.WriteFile(path, []byte("input"), 0600)
}
func (f *fixture) UploadVariant(_ context.Context, key, path, mime string, size int64, d time.Duration) error {
	if !f.tracked[key] || size != 20 || d != 90*time.Second || mime == "" {
		f.t.Fatal("untracked or invalid PUT")
	}
	if _, err := os.Stat(path); err != nil {
		f.t.Fatal(err)
	}
	f.calls = append(f.calls, "upload")
	f.objects[key] = true
	if f.onUpload != nil {
		return f.onUpload(key)
	}
	return nil
}
func (f *fixture) DeleteKeys(ctx context.Context, keys []string) []string {
	if _, ok := ctx.Deadline(); !ok {
		f.t.Fatal("unbounded deletion")
	}
	f.calls = append(f.calls, "delete")
	if f.failDelete {
		return slices.Clone(keys)
	}
	for _, key := range keys {
		delete(f.objects, key)
	}
	return nil
}
func (f *fixture) ReadHostPressure() (media.HostPressure, error) {
	if f.onPressure != nil {
		return f.onPressure()
	}
	return f.pressure, nil
}
func (f *fixture) ProbeWorkerFile(_ context.Context, _ string, opts media.ProbeOptions) (media.Probe, error) {
	if opts.Timeout != 20*time.Second || opts.FileName != f.job.Original || opts.MIMEType != f.job.MIME {
		f.t.Fatal("probe options")
	}
	return f.probe, f.probeErr
}
func (f *fixture) EncodeVariant(ctx context.Context, _, output string, _ media.Probe, spec media.Copy) (*media.EncodedFile, error) {
	if f.onEncode != nil {
		if err := f.onEncode(ctx, spec); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(output, make([]byte, 20), 0600); err != nil {
		return nil, err
	}
	return &media.EncodedFile{Bytes: 20, Width: 640, Height: 480}, nil
}

func (f *fixture) run(want bool, status string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 3*time.Second)
	defer cancel()
	ok, err := f.w.optimize(ctx, f.job, false)
	if err != nil || ok != want || doc.String(f.set, "optimize.status") != status {
		f.t.Fatalf("ok=%v err=%v set=%v calls=%v", ok, err, f.set, f.calls)
	}
	if files, err := os.ReadDir(f.w.directory); err != nil || len(files) != 0 {
		f.t.Fatal("scratch cleanup", files, err)
	}
}

func TestRecoveryThroughPublication(t *testing.T) {
	f := setup(t)
	f.job.State.Pending = []string{"orphan", "orphan"}
	f.objects["orphan"] = true
	f.run(true, "done")
	key := doc.String(f.set, "variants.0.s3Key")
	if !slices.Equal(f.calls, []string{"delete", "download", "track", "upload", "finish"}) || len(f.objects) != 1 || !f.objects[key] || !strings.HasPrefix(key, "目录/opt/") || !strings.HasSuffix(key, "-h264.mp4") {
		t.Fatal(f.calls, f.objects)
	}
	if doc.Get(f.set, "variants.0.bytes") != int32(20) || doc.Get(f.set, "probe.width") != int32(640) || doc.Get(f.set, "probe.hdr") != false || doc.Get(f.set, "optimize.attempts") != int32(1) {
		t.Fatal(f.set)
	}
	for _, k := range []string{"claim", "leaseUntil", "lastError", "nextAttemptAt"} {
		if v, ok := doc.Lookup(f.set, "optimize", k); !ok || v != nil {
			t.Fatal(k, v)
		}
	}
	for _, k := range []string{"pendingKeys", "failedKinds"} {
		if v, ok := doc.Get(f.set, "optimize", k).(bson.A); !ok || len(v) != 0 {
			t.Fatal(k, v)
		}
	}
}
func TestPublicationFencing(t *testing.T) {
	t.Run("lost before upload", func(t *testing.T) {
		f := setup(t)
		f.lostTrack = true
		f.run(false, "")
		if !slices.Equal(f.calls, []string{"download", "track"}) {
			t.Fatal(f.calls)
		}
	})
	t.Run("lost after upload", func(t *testing.T) {
		f := setup(t)
		f.lostFinish = true
		f.objects["winner"] = true
		f.run(false, "")
		if len(f.objects) != 1 || !f.objects["winner"] {
			t.Fatal(f.objects)
		}
	})
	t.Run("commit then lost reply", func(t *testing.T) {
		f := setup(t)
		f.uncertain = true
		f.run(false, "done")
		if !f.objects[doc.String(f.set, "variants.0.s3Key")] || slices.Contains(f.calls, "delete") {
			t.Fatal(f.calls)
		}
	})
}
func TestIndependentFailures(t *testing.T) {
	f := setup(t)
	fps := 60.0
	f.probe.FPS = &fps
	f.onEncode = func(_ context.Context, s media.Copy) error {
		if s.Kind == media.VariantVP9 {
			return errors.New("bad encode")
		}
		return nil
	}
	f.onUpload = func(k string) error {
		if strings.HasSuffix(k, "-hevc.mp4") {
			return context.DeadlineExceeded
		}
		return nil
	}
	f.run(true, "done")
	if doc.String(f.set, "optimize.failedKinds.0") != "vp9" || doc.String(f.set, "optimize.failedKinds.1") != "hevc" || doc.String(f.set, "variants.0.kind") != "h264" || len(f.objects) != 1 || !f.objects[doc.String(f.set, "variants.0.s3Key")] {
		t.Fatal(f.set, f.objects)
	}
}

func TestRetriesAndTerminalFailures(t *testing.T) {
	f := setup(t)
	f.job.State.Pending = []string{"old"}
	f.failDelete = true
	f.run(false, "pending")
	if doc.String(f.set, "optimize.pendingKeys.0") != "old" || slices.Contains(f.calls, "download") || !doc.Time(f.set, "optimize.nextAttemptAt").Equal(f.clock.Now().Add(10*time.Minute)) {
		t.Fatal(f.set, f.calls)
	}
	f = setup(t)
	f.job.State.Attempts = 2
	f.probeErr = &media.ProbeError{Code: media.ProbeErrTimeout, Message: "timeout"}
	f.run(false, "pending")
	if !doc.Time(f.set, "optimize.nextAttemptAt").Equal(f.clock.Now().Add(time.Hour)) {
		t.Fatal(f.set)
	}
	f = setup(t)
	f.job.State.Attempts = 3
	f.onUpload = func(string) error { return errors.New(strings.Repeat("🌙", 2500)) }
	f.run(false, "failed")
	if len(f.objects) > 0 || doc.String(f.set, "optimize.lastError") != strings.Repeat("🌙", 2000) {
		t.Fatal("upload cleanup or error tail")
	}
}

func TestSkips(t *testing.T) {
	for _, reason := range []string{"audio", "too_large", "unsupported"} {
		f := setup(t)
		switch reason {
		case "audio":
			f.job.Type = media.MediaTypeAudio
		case "too_large":
			f.downloadErr = objectstore.ErrTooLarge
		case "unsupported":
			f.probeErr = &media.ProbeError{Code: media.ProbeErrInvalid}
		}
		f.run(true, "skipped")
		if doc.String(f.set, "optimize.reasons.0") != reason || len(f.tracked) != 0 {
			t.Fatal(f.set)
		}
	}
}

func TestStopAndIntermediatePressureRefund(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		f := setup(t)
		fps := 60.0
		f.probe.FPS = &fps
		f.onUpload = func(string) error {
			if shutdown {
				f.stop()
			} else {
				f.pressure.Load = 9
			}
			return nil
		}
		f.run(false, "pending")
		if doc.Get(f.set, "optimize.attempts") != int32(0) || doc.Get(f.set, "optimize.nextAttemptAt") != nil || len(f.objects) != 0 {
			t.Fatal(f.set, f.objects)
		}
	}
}

func TestHeartbeatLossDuringEncode(t *testing.T) {
	f := setup(t)
	f.onEncode = func(ctx context.Context, _ media.Copy) error {
		f.clock.beats <- f.clock.Now()
		<-ctx.Done()
		if !errors.Is(context.Cause(ctx), errLost) {
			t.Fatal("lease loss did not interrupt encode")
		}
		return ctx.Err()
	}
	f.run(false, "")
	if len(f.tracked) != 0 || slices.Contains(f.calls, "finish") {
		t.Fatal(f.calls)
	}
}

func TestSustainedPressureDuringEncode(t *testing.T) {
	f := setup(t)
	loads := []float64{17, 17, 8, 17, 17, 17, 17}
	index := 0
	f.onPressure = func() (media.HostPressure, error) {
		p := f.pressure
		p.Load = loads[index]
		index++
		f.clock.now = f.clock.now.Add(5 * time.Second)
		return p, nil
	}
	f.onEncode = func(ctx context.Context, _ media.Copy) error {
		for range loads {
			f.clock.pressure <- time.Time{}
		}
		<-ctx.Done()
		if !errors.Is(context.Cause(ctx), errPressure) || index != len(loads) {
			t.Fatal("incorrect pressure threshold")
		}
		return ctx.Err()
	}
	f.run(false, "pending")
	if doc.Get(f.set, "optimize.attempts") != int32(0) {
		t.Fatal(f.set)
	}
}
