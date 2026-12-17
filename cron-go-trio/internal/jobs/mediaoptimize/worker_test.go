package mediaoptimize

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/doc"
	"dimacron/internal/media"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestDryRunAndLimits(t *testing.T) {
	var buf bytes.Buffer
	env := &core.Env{Args: []string{"--dry-run"}, Stdout: &buf}
	if err := Run(t.Context(), env); err != nil || buf.String() != "media-optimize: check host pressure, then optimize at most one asset per pass\n" {
		t.Fatal(buf.String(), err)
	}
	if n, err := parseLimit(core.MapVars{}); n != -1 || err != nil {
		t.Fatal(n, err)
	}
	for _, value := range []string{"", "9007199254740992", "1.0", "+1", "-1", " 2", "３"} {
		if _, err := parseLimit(core.MapVars{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": value}); err == nil {
			t.Fatal("accepted", value)
		}
	}
	for value, want := range map[string]int64{"0": 0, "00003": 3, "9007199254740991": maxSafeInteger} {
		if n, err := parseLimit(core.MapVars{"MEDIA_OPTIMIZE_BACKFILL_LIMIT": value}); err != nil || n != want {
			t.Fatal(value, n, err)
		}
	}
}

func TestGateSweepAndFairBackfill(t *testing.T) {
	f := setup(t)
	f.job.Type = media.MediaTypeAudio
	f.w.backfillLimit = 2
	var claims []queue
	f.onClaim = func(q queue) *asset {
		if q == exhausted {
			return nil
		}
		claims = append(claims, q)
		return f.job
	}
	sweeps := 0
	f.w.sweep = func(context.Context, time.Time) (core.Outcome, error) { sweeps++; return core.Outcome{}, nil }
	f.pressure.Load = 9
	if result, err := f.w.pass(t.Context()); err != nil || result.Events != 0 || sweeps != 0 || len(claims) != 0 || delay(&result) != 10*time.Second || delay(nil) != 10*time.Second {
		t.Fatal(result, err)
	}
	f.pressure.Load = 1
	for i := range 6 {
		result, err := f.w.pass(t.Context())
		if err != nil || result.Events != 1 || result.Failed || delay(&result) != 0 {
			t.Fatal(result, err)
		}
		if i < 5 && sweeps != 1 {
			t.Fatal(sweeps)
		}
		f.clock.now = f.clock.now.Add(time.Minute)
	}
	if sweeps != 2 || !slices.Equal(claims, []queue{fresh, backfill, fresh, backfill, fresh, fresh}) {
		t.Fatal(sweeps, claims)
	}
}

func TestExhaustedDoesNotEncodeOrIncrement(t *testing.T) {
	f := setup(t)
	f.job.State.Attempts = 3
	f.job.State.Pending = []string{"orphan"}
	f.objects["orphan"] = true
	f.onClaim = func(q queue) *asset {
		if q != exhausted {
			t.Fatal(q)
		}
		return f.job
	}
	result, err := f.w.pass(t.Context())
	if err != nil || result.Events != 1 || !result.Failed || len(f.objects) != 0 || doc.Get(f.set, "optimize.attempts") != int32(3) || doc.String(f.set, "optimize.status") != "failed" || !slices.Equal(f.calls, []string{"delete", "finish"}) {
		t.Fatal(result, err, f.set, f.calls)
	}
}

func TestMongoLeasePredicates(t *testing.T) {
	f := setup(t)
	now := f.clock.Now()
	fence := ownership(f.job, now)
	if fence["_id"] != f.job.ID || fence["s3Key"] != f.job.Key || fence["optimize.claim"] != "mine" || fence["optimize.status"] != "running" || doc.Get(fence["optimize.leaseUntil"], "$gt") != now {
		t.Fatal(fence)
	}
	if deleted, ok := fence["deletedAt"]; !ok || deleted != nil {
		t.Fatal(fence)
	}
	for _, q := range []queue{exhausted, fresh, backfill} {
		filter := queueFilter(q, now)
		if doc.String(filter, "scope.$ne") != "system" || doc.Get(filter, "s3Key.$not") != (bson.Regex{Pattern: "^library/thumbnails/"}) {
			t.Fatal(filter)
		}
		if q == exhausted && (doc.Get(filter["optimize.leaseUntil"], "$lte") != now || doc.Int(filter["optimize.attempts"], "$gte") != 3) {
			t.Fatal(filter)
		}
		if q == backfill {
			if val, ok := filter["optimize"]; !ok || val != nil {
				t.Fatal(filter)
			}
		}
		if q == fresh {
			expired := doc.Map(filter, "$or.1")
			if doc.Get(expired["optimize.leaseUntil"], "$lte") != now || doc.Int(expired["optimize.attempts"], "$lt") != 3 {
				t.Fatal(filter)
			}
		}
		stages := claimUpdate(q, "token", now)
		merge := doc.Array(stages[0], "$set.optimize.$mergeObjects")
		if len(merge) != 3 || merge[1] != "$optimize" || doc.Get(merge[2], "leaseUntil") != now.Add(time.Minute) || doc.String(merge[2], "claim") != "token" {
			t.Fatal(stages)
		}
		increment := doc.Int(merge[2], "attempts.$add.1")
		if q == exhausted && increment != 0 || q != exhausted && increment != 1 {
			t.Fatal(stages)
		}
	}
}
