package clips

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/media"
	"github.com/redis/go-redis/v9"
)

func TestInjectedDownloadStillRequiresMatchingTwitchVOD(t *testing.T) {
	for _, url := range []string{"http://127.0.0.1:8080/vod.mp4", "https://www.twitch.tv/videos/987"} {
		s, repo, job := fixture(t)
		bill := &testBilling{}
		s.billing = bill
		ctx := WithVODDownloader(t.Context(), func(context.Context, string, string, time.Duration) error {
			t.Fatal("invalid source reached injected transport")
			return nil
		})
		got, err := s.Process(ctx, job.WithData("vodUrl", url), active)
		if err != nil || got != Dead || repo.rec["status"] != "failed" || repo.rec["billingStatus"] != "pending" || bill.charges != 0 {
			t.Fatal("untrusted or mismatched VOD was not rejected before download")
		}
	}
}

// Exercise the same source, rejected video, incomplete Polar acknowledgment
// and billing-only retry as the lab, including the Mongo numeric round trip.
func TestInjectedVODBillingRetry(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s, repo, job := fixture(t)
	delete(repo.owner, "accounts")
	delete(repo.owner, "email")
	job = job.WithData("vodDurationMinutes", 60.1)
	cache := &interceptedRedis{
		client:  redis.NewClient(&redis.Options{Addr: "offline.invalid:1"}),
		credits: `{"version":3,"limit":5000,"used":0,"balance":5000,"available":true,"status":"available"}`,
	}
	cache.client.AddHook(cache)
	t.Cleanup(func() { cache.client.Close() })
	s.env.Redis = cache
	s.media = media.New(s.env, media.WithRunner(&files{t: t, repo: repo}))
	var downloads, calls int
	ctx := WithVODDownloader(t.Context(), func(_ context.Context, source, output string, timeout time.Duration) error {
		downloads++
		if downloads != 1 || source != "https://www.twitch.tv/videos/123" || filepath.Base(output) != "vod.mp4" || timeout != 3*time.Hour {
			t.Fatal("wrong download or repeated analysis")
		}
		return os.WriteFile(output, []byte("fixture"), 0600)
	})
	s.env.HTTP = transport(func(req *http.Request) (*http.Response, error) {
		calls++
		switch calls {
		case 1:
			return completion("alibaba", `{"moments":[{"decision":"reject"},{"decision":"keep","start":0,"payoff":4,"end":6,"score":93,"title":"¡Qué salto! 猫"}]}`), nil
		case 2:
			return completion("meta", `{"decision":"reject","reason":"Sin reacción 😴"}`), nil
		}
		raw, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := doc.Parse(raw)
		event := doc.Get(payload, "events.0")
		if err != nil || calls > 4 || req.URL.Path != "/v1/events/ingest" || doc.String(event, "external_id") != "clip-recommendation-charge:origin" ||
			doc.Float(event, "metadata.credits") != 2800 || doc.Float(event, "metadata.cost") != .028 || doc.Get(event, "metadata._cost") != nil ||
			repo.rec["status"] != "completed" || repo.rec["analysisCompletedAt"] == nil {
			t.Fatal("wrong fixed-price charge or analysis state")
		}
		if calls == 3 {
			return response(200, `{"inserted":0,"duplicates":0}`), nil
		}
		return response(200, `{"inserted":0,"duplicates":1}`), nil
	})
	if got, err := s.Process(ctx, job, active); err != nil || got != Retry || downloads != 1 || calls != 3 || len(cache.calls) != 4 ||
		repo.rec["billingStatus"] != "failed" || repo.rec["billingAttemptCount"] != int32(1) || repo.rec["chargedAt"] != nil ||
		doc.Time(repo.rec, "billingNextRetryAt") != s.env.Clock.Now().Add(6*time.Hour) || repo.rec["notificationStatus"] != "pending" ||
		repo.rec["costCredits"] != int32(2800) || repo.rec["vodDurationMinutes"] != int32(61) || doc.String(repo.rec, "candidates.0.videoWhy") != "Sin reacción 😴" {
		t.Fatal("incomplete acknowledgment must retain the analysis without a debit or receipt")
	}
	for range 2 {
		if got, err := s.Process(ctx, job, active); err != nil || got != Complete {
			t.Fatal("billing recovery or replay failed")
		}
	}
	if downloads != 1 || calls != 4 || len(cache.calls) != 6 || cache.calls[4].Name() != "eval" || cache.calls[4].Args()[7] != float64(2800) ||
		cache.calls[5].Name() != "rpush" || repo.updated != 1 || repo.rec["billingStatus"] != "charged" || repo.rec["billingAttemptCount"] != int32(2) ||
		repo.rec["chargedAt"] == nil || repo.rec["billingNextRetryAt"] != nil || repo.rec["notificationStatus"] != "not_required" {
		t.Fatal("billing-only retry must debit once and stop after the duplicate acknowledgment")
	}
}
