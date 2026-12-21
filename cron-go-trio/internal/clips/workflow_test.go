package clips

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/media"
	"dimacron/internal/queue"
	"dimacron/internal/shared"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type memoryRepo struct {
	t          *testing.T
	rec, owner bson.M
	updated    int
	ambiguous  bool
}

func (r *memoryRepo) copy(m bson.M) bson.M {
	if m == nil {
		return nil
	}
	b, err := bson.Marshal(m)
	if err != nil {
		r.t.Fatal(err)
	}
	var out bson.M
	if err = bson.Unmarshal(b, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}
func (r *memoryRepo) lookup(_ context.Context, id string) (bson.M, error) {
	if id != "origin" {
		r.t.Fatal("wrong recommendation", id)
	}
	return r.copy(r.rec), nil
}
func (r *memoryRepo) user(context.Context, string) (bson.M, error) { return r.copy(r.owner), nil }
func (r *memoryRepo) insert(_ context.Context, m bson.M) error {
	if r.rec != nil {
		r.t.Fatal("analysis restarted")
	}
	r.rec = r.copy(m)
	return nil
}
func (r *memoryRepo) update(_ context.Context, filter, set bson.M, reset bool) error {
	if filter["_id"] != r.rec["_id"] {
		r.t.Fatal("wrong document")
	}
	if reset {
		delete(r.rec, "notificationPayload")
	}
	for k, v := range set {
		if k == "candidates.0" {
			r.rec["candidates"].(bson.A)[0] = v
			continue
		}
		r.rec[k] = v
	}
	r.rec = r.copy(r.rec)
	if r.ambiguous && set["analysisCompletedAt"] != nil {
		return errors.New("response lost")
	}
	return nil
}
func (r *memoryRepo) fail(_ context.Context, filter, set bson.M) (bson.M, error) {
	if x, ok := filter["analysisCompletedAt"]; !ok || x != nil || doc.Get(filter, "billingStatus.$ne") != "charged" {
		r.t.Fatal("unsafe compensation")
	}
	if r.rec["analysisCompletedAt"] != nil || r.rec["billingStatus"] == "charged" {
		return nil, nil
	}
	maps.Copy(r.rec, set)
	return r.copy(r.rec), nil
}
func (r *memoryRepo) analyzed(context.Context, string, time.Time) error { r.updated++; return nil }

type interceptedRedis struct {
	client  *redis.Client
	calls   []redis.Cmder
	credits string
}

func (i *interceptedRedis) Client(context.Context, string) (*redis.Client, error) {
	return i.client, nil
}
func (*interceptedRedis) DialHook(redis.DialHook) redis.DialHook {
	return func(context.Context, string, string) (net.Conn, error) { panic("network forbidden") }
}
func (*interceptedRedis) ProcessPipelineHook(redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(context.Context, []redis.Cmder) error { panic("unexpected pipeline") }
}
func (i *interceptedRedis) ProcessHook(redis.ProcessHook) redis.ProcessHook {
	return func(_ context.Context, cmd redis.Cmder) error {
		i.calls = append(i.calls, cmd)
		if x, ok := cmd.(*redis.Cmd); ok {
			x.SetVal(int64(1))
		}
		if x, ok := cmd.(*redis.StringCmd); ok && cmd.Name() == "get" && cmd.Args()[1] == "twitch:42:ai:credits" {
			x.SetVal(i.credits)
		}
		return nil
	}
}

func fixture(t *testing.T) (*Service, *memoryRepo, queue.Job) {
	env := core.NewEnv(nil)
	env.Clock = &fakeClock{}
	env.Vars = core.MapVars{"OPENROUTER_API_KEY": "fixture", "RESEND_API_KEY": "fixture", "POLARSH_OAT": "fixture"}
	env.HTTP = transport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected external effect"); return nil, nil })
	s := New(env, nil, nil)
	r := &memoryRepo{t: t, owner: bson.M{"email": "fallback@example.invalid", "language": "es", "polar_sh_customer_id": "customer",
		"accounts": bson.A{bson.M{"type": "twitch", "id": "42", "email": "chosen@example.invalid", "name": "Señora 🦊"}}}}
	s.store = r
	s.cache = &savedResults{}
	job := queue.Job{ID: "origin", Job: queue.ClipAnalysisJob, ChannelID: "42", Data: bson.D{
		{Key: "vodUrl", Value: "https://www.twitch.tv/videos/123"}, {Key: "vodID", Value: "123"}, {Key: "vodDurationMinutes", Value: 60.0},
	}}
	return s, r, job
}

func TestReconciliationPolarRejectionAndFrozenResendReplay(t *testing.T) {
	s, r, j := fixture(t)
	r.rec = bson.M{"_id": bson.NewObjectID(), "queueJobID": "origin", "status": "completed", "analysisCompletedAt": s.env.Clock.Now(),
		"channelID": "42", "vodUrl": doc.String(j.Data, "vodUrl"), "source": "stream_offline", "billingStatus": "pending", "notificationStatus": "pending", "costCredits": 2750, "approvedCount": 1}
	recovery, field := recoveryJob(r.rec, 15*time.Minute)
	if field != "billingNextRetryAt" || recovery.DedupeSeconds != 3600 || doc.String(recovery.Data, "originalSource") != "stream_offline" || doc.String(recovery.Data, "source") != "recovery" {
		t.Fatal(recovery)
	}
	j.ID, j.Data = "new-delivery", recovery.Data
	cache := &interceptedRedis{client: redis.NewClient(&redis.Options{Addr: "offline.invalid:1"})}
	cache.client.AddHook(cache)
	t.Cleanup(func() { cache.client.Close() })
	s.env.Redis = cache
	var charges, sends int
	var frozen string
	s.env.HTTP = transport(func(req *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		body, err := doc.Parse(b)
		if err != nil {
			t.Fatal(err)
		}
		switch req.URL.Path {
		case "/v1/events/ingest":
			charges++
			event := doc.Get(body, "events.0")
			if doc.String(event, "external_id") != "clip-recommendation-charge:origin" || doc.Float(event, "metadata.credits") != 2750 || doc.Float(event, "metadata.cost") != .0275 || doc.Get(event, "metadata._cost") != nil || doc.String(event, "metadata.operation") != "analyze_vod" {
				t.Fatal(event)
			}
			if charges == 1 {
				return response(503, "private"), nil
			}
			return response(200, `{"inserted":0,"duplicates":1}`), nil
		case "/emails":
			sends++
			if req.Header.Get("Idempotency-Key") != "clip-recommendation-complete:origin" || doc.String(body, "to.0") != "chosen@example.invalid" || doc.String(body, "html") != doc.String(r.rec, "notificationPayload.html") || !strings.Contains(doc.String(body, "html"), "Señora 🦊") || r.rec["billingStatus"] != "charged" {
				t.Fatal("notification not frozen before delivery")
			}
			if sends == 1 {
				frozen = string(b)
				return response(503, "private"), nil
			}
			if string(b) != frozen {
				t.Fatal("message changed on retry")
			}
			return response(200, `{"id":"sent"}`), nil
		default:
			t.Fatal(req.URL.Path)
			return nil, nil
		}
	})
	run := func(want Disposition) {
		t.Helper()
		got, err := s.Process(t.Context(), j, active)
		if err != nil || got != want {
			t.Fatalf("workflow %d, %v, record %+v", got, err, r.rec)
		}
	}
	run(Retry)
	if len(cache.calls) != 0 || charges != 1 || sends != 0 || r.rec["billingStatus"] != "failed" || doc.Time(r.rec, "billingNextRetryAt") != s.env.Clock.Now().Add(6*time.Hour) {
		t.Fatal("rejection projected or wrong retry")
	}
	run(Complete)
	if len(cache.calls) != 2 || cache.calls[0].Name() != "eval" || cache.calls[1].Name() != "rpush" || cache.calls[0].Args()[6] != fmt.Sprintf("twitch:42:ai:usage-local:%x", sha256.Sum256([]byte("clip-recommendation-charge:origin"))) {
		t.Fatal("debit and receipt missing")
	}
	if r.rec["notificationStatus"] != "failed" || doc.Time(r.rec, "notificationNextRetryAt") != s.env.Clock.Now().Add(time.Hour) {
		t.Fatal("missing email retry")
	}
	r.owner = bson.M{"email": "changed@example.invalid", "language": "en"}
	s.env.Vars = core.MapVars{"RESEND_API_KEY": "other", "EMAIL_FROM": "different@example.invalid"}
	run(Complete)
	run(Complete)
	if charges != 2 || sends != 2 || r.updated != 1 || r.rec["notificationStatus"] != "sent" || doc.Int(r.rec, "billingAttemptCount") != 2 || len(cache.calls) != 2 {
		t.Fatal("duplicate completion effects")
	}
}

type testBilling struct {
	checks, charges int
	balance         float64
	usages          []billing.Usage
}

func (b *testBilling) GetCredits(context.Context, billing.User, string, bool) (billing.Credits, error) {
	b.checks++
	if b.balance > 0 {
		return billing.Credits{Available: true, Balance: b.balance}, nil
	}
	return billing.Credits{Available: true, Balance: 9000}, nil
}
func (b *testBilling) Ingest(_ context.Context, u billing.Usage) (billing.Result, error) {
	b.charges++
	b.usages = append(b.usages, u)
	return billing.Result{}, nil
}

func TestBrandBannerSnapshotAndBalance(t *testing.T) {
	s, _, j := fixture(t)
	for _, tc := range []struct {
		source   string
		flag     any
		eligible bool
	}{
		{"", true, true}, {"manual", true, true}, {"stream_offline", true, false}, {"", false, false}, {"", "true", false}, {"", nil, false},
	} {
		job := j.WithData("source", tc.source)
		if tc.flag != nil {
			job = job.WithData("brandBannerEligible", tc.flag)
		}
		f := &flow{Service: s, job: job, channel: "42", minutes: 60}
		if got := f.initial()["brandBannerEligible"]; got != tc.eligible {
			t.Fatalf("%+v => %v", tc, got)
		}
	}
	// 2750 list, 2475 with the banner: a 2500 balance only covers the
	// discounted analysis.
	for _, eligible := range []bool{true, false} {
		bill := &testBilling{balance: 2500}
		s.billing = bill
		f := &flow{Service: s, channel: "42", user: bson.M{"polar_sh_customer_id": "customer"}, rec: bson.M{"costCredits": int32(2750), "brandBannerEligible": eligible}}
		err := f.checkCredits(t.Context())
		if eligible && (err != nil || f.chargeCredits() != 2475) {
			t.Fatal("discounted balance check", err, f.chargeCredits())
		}
		if !eligible && (err == nil || err.Error() != "Not enough AI credits. Required 2750, available 2500.") {
			t.Fatal("list balance check", err)
		}
	}
}

type files struct {
	t                *testing.T
	dir              string
	uploads, deletes []string
	repo             *memoryRepo
}

func (m *files) Run(_ context.Context, s media.CommandSpec) (media.CommandResult, error) {
	last := s.Args[len(s.Args)-1]
	if s.Name == "ffprobe" {
		duration := "60"
		if filepath.Base(last) == "preview.mp4" {
			duration = "10"
		}
		return media.CommandResult{Stdout: []byte(duration)}, nil
	}
	if s.Name == "yt-dlp" {
		last = s.Args[len(s.Args)-2]
	} else if s.Name != "ffmpeg" {
		m.t.Fatal("unexpected command", s.Name)
	}
	m.dir = filepath.Dir(last)
	return media.CommandResult{}, os.WriteFile(last, []byte("sample"), 0600)
}
func (m *files) UploadPreview(_ context.Context, key, path string) (string, error) {
	saved := shared.ObjectIDString(doc.Get(m.repo.rec, "candidates.0._id"))
	if saved == "" || !strings.HasSuffix(key, "/"+saved+".mp4") || filepath.Base(path) != "preview.mp4" {
		m.t.Fatal("upload before durable IDs")
	}
	m.uploads = append(m.uploads, key)
	return "https://preview.invalid/" + key, nil
}
func (m *files) DeleteObjects(_ context.Context, keys []string) error {
	m.deletes = append(m.deletes, keys...)
	return nil
}

func TestLostFinalSaveResponsePreservesPreviewsAndRecovers(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s, r, j := fixture(t)
	delete(r.owner, "email")
	delete(r.owner, "accounts")
	r.ambiguous = true
	files := &files{t: t, repo: r}
	bill := &testBilling{}
	s.media = media.New(s.env, media.WithRunner(files))
	s.objects = files
	s.billing = bill
	var models []string
	s.env.HTTP = transport(func(req *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		data, _ := doc.Parse(b)
		model := doc.String(data, "model")
		models = append(models, model)
		if model == audioModel {
			return completion("Alibaba", `{"moments":[{"decision":"keep","start":10,"payoff":15,"end":20,"title":"¡Mirá!","score":93}]}`), nil
		}
		if doc.String(data, "messages.0.content.1.video_url.url") != "data:video/mp4;base64,c2FtcGxl" {
			t.Fatal("missing video")
		}
		return completion("Meta", `{"decision":"keep","start":7,"payoff":14,"end":17,"title":"La sorpresa","reason":"¡Qué reacción!"}`), nil
	})
	if got, err := s.Process(t.Context(), j, active); err != nil || got != Retry {
		t.Fatal(got, err)
	}
	if len(files.uploads) != 1 || len(files.deletes) != 0 || bill.charges != 0 || r.rec["status"] != "completed" || doc.Float(r.rec, "candidates.0.startSeconds") != 9 || doc.String(r.rec, "candidates.0.reason") != "La sorpresa" {
		t.Fatal("compensation overwrote completed analysis", r.rec)
	}
	if _, err := os.Stat(files.dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("scratch survived")
	}
	for range 2 {
		if got, err := s.Process(t.Context(), j, active); err != nil || got != Complete {
			t.Fatal(got, err)
		}
	}
	if !slices.Equal(models, []string{audioModel, videoModel}) || bill.charges != 1 || bill.checks != 1 || r.rec["notificationStatus"] != "not_required" {
		t.Fatal("analysis repeated or effects missing")
	}
}

func TestPreviewScopeAndLease(t *testing.T) {
	s, r, j := fixture(t)
	id, c := bson.NewObjectID(), bson.NewObjectID()
	r.rec = bson.M{"_id": id, "channelID": "42", "queueJobID": "origin", "status": "failed", "billingStatus": "pending", "candidates": bson.A{bson.M{"_id": c}, bson.M{"s3Key": "outside"}}}
	keys, err := previewKeys(r.rec)
	if err == nil || len(keys) != 0 {
		t.Fatal("partial cleanup", keys)
	}
	r.rec["candidates"] = bson.A{bson.M{"_id": c}}
	keys, err = previewKeys(r.rec)
	if err != nil || !slices.Equal(keys, []string{"clip-recommendations/42/" + id.Hex() + "/" + c.Hex() + ".mp4"}) {
		t.Fatal(keys, err)
	}
	calls := 0
	lost := errors.New("lease lost")
	if _, err = s.Process(t.Context(), j, func(context.Context) error {
		calls++
		if calls > 1 {
			return lost
		}
		return nil
	}); !errors.Is(err, lost) {
		t.Fatal(err)
	}
	if r.rec["previewCleanupPending"] != nil {
		t.Fatal("write after lease loss")
	}
}

func TestDiscoveryAndReviewChargeBoundaries(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for _, tc := range []struct {
		name    string
		want    Disposition
		charges int
	}{
		{"empty", Dead, 0}, {"invalid_source", Dead, 0}, {"provider_rejection", Dead, 0}, {"all_rejected", Complete, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, r, j := fixture(t)
			delete(r.owner, "email")
			delete(r.owner, "accounts")
			files := &files{t: t, repo: r}
			bill := &testBilling{}
			s.media = media.New(s.env, media.WithRunner(files))
			s.objects = files
			s.billing = bill
			j = j.WithData("vodDurationMinutes", 60.1)
			if tc.name == "invalid_source" {
				j = j.WithData("vodUrl", "https://www.twitch.tv.invalid/videos/123")
			}
			if tc.name == "all_rejected" {
				j = j.WithData("brandBannerEligible", true)
			}
			requests := 0
			s.env.HTTP = transport(func(req *http.Request) (*http.Response, error) {
				requests++
				switch tc.name {
				case "empty":
					return completion("Alibaba", `{"moments":[]}`), nil
				case "provider_rejection":
					return response(403, "private"), nil
				case "all_rejected":
					if requests == 1 {
						return completion("Alibaba", `{"moments":[{"decision":"keep","start":10,"payoff":15,"end":20,"title":"¡Mirá!","score":93}]}`), nil
					}
					return completion("Meta", `{"decision":"reject","reason":"No se entiende."}`), nil
				default:
					t.Fatal("unexpected download")
					return nil, nil
				}
			})
			if got, err := s.Process(t.Context(), j, active); err != nil || got != tc.want {
				t.Fatal(got, err)
			}
			if bill.charges != tc.charges || len(files.uploads) != 0 || doc.Float(r.rec, "costCredits") != 2800 {
				t.Fatal(bill, r.rec)
			}
			if tc.name == "empty" && r.rec["errorMessage"] != errEmpty.Error() {
				t.Fatal("empty result must be recognizable")
			}
			if tc.name == "invalid_source" && files.dir != "" {
				t.Fatal("untrusted URL reached downloader")
			}
			if tc.name == "all_rejected" && (doc.String(r.rec, "candidates.0.status") != "rejected" || doc.Int(r.rec, "approvedCount") != 0 || r.rec["billingStatus"] != "charged") {
				t.Fatal(r.rec)
			}
			if tc.name == "all_rejected" && (r.rec["brandBannerEligible"] != true || bill.usages[0].Discount != billing.ApplyDiscount(true) || bill.usages[0].Cost != 2.8) {
				t.Fatal("logo banner charge", r.rec, bill.usages)
			}
		})
	}
}
