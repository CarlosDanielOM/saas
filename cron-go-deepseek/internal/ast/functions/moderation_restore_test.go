package functions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"dimacron/internal/platform"
)

func TestModerationRestoreClaimRestoresFutureRetryWithoutProcessing(t *testing.T) {
	ctx := context.Background()
	now := int64(1_700_000_000_000)
	redisFake := newModerationTestRedis()
	clock := newModerationTestClock(now)
	twitch := &moderationTestTwitch{respond: func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		t.Fatalf("future retry touched Twitch: %+v", call)
		return platform.HelixResponse{}, nil
	}}
	job := moderationRestoreJob{
		JobID: "job-future", ChannelID: "chan", UserID: "u1", UserLogin: "user1",
		Attempts: 1, ExecuteAt: now + 30000,
	}
	encoded, _ := json.Marshal(job)
	redisFake.values[moderationRemodDataKeyPrefix+job.JobID] = string(encoded)
	// Simulate a stale due snapshot claiming a member already retried forward.
	redisFake.zsets[moderationRemodQueueKey] = map[string]float64{job.JobID: float64(now - 1000)}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	if err := ProcessModerationRestoreJobs(ctx, env); err != nil {
		t.Fatalf("process future retry: %v", err)
	}
	score, ok := redisFake.zsets[moderationRemodQueueKey][job.JobID]
	if !ok || score != float64(job.ExecuteAt) {
		t.Fatalf("future retry queue = %#v, want score %d", redisFake.zsets[moderationRemodQueueKey], job.ExecuteAt)
	}
	raw := redisFake.values[moderationRemodDataKeyPrefix+job.JobID]
	var stored moderationRestoreJob
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("unmarshal restored future retry: %v", err)
	}
	if stored.Attempts != 1 || stored.ExecuteAt != job.ExecuteAt {
		t.Fatalf("future retry mutated: %+v", stored)
	}
	if len(redisFake.zsets[moderationRemodQueueKey]) != 1 {
		t.Fatalf("future retry queue members = %#v", redisFake.zsets[moderationRemodQueueKey])
	}
}

func TestModerationRestoreClaimRequeuePreservesRetryOnWriteFailure(t *testing.T) {
	ctx := context.Background()
	now := int64(1_700_000_000_000)
	redisFake := newModerationTestRedis()
	clock := newModerationTestClock(now)
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		switch {
		case call.method == http.MethodGet && call.path == "moderation/moderators":
			return moderationTestResponse(200, `{"data":[]}`), nil
		case call.method == http.MethodPost && call.path == "moderation/moderators":
			return moderationTestResponse(500, `{"error":"server","message":"fail"}`), nil
		default:
			return moderationTestResponse(404, `{"message":"unexpected"}`), nil
		}
	}
	redisFake.setErr = errors.New("set failed")
	job := moderationRestoreJob{
		JobID: "job-write-fail", ChannelID: "chan", UserID: "u1", UserLogin: "user1",
		Attempts: 0, ExecuteAt: now,
	}
	encoded, _ := json.Marshal(job)
	redisFake.values[moderationRemodDataKeyPrefix+job.JobID] = string(encoded)
	redisFake.zsets[moderationRemodQueueKey] = map[string]float64{job.JobID: float64(now)}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	if err := ProcessModerationRestoreJobs(ctx, env); err == nil {
		t.Fatal("process write failure returned nil error")
	}
	if score, ok := redisFake.zsets[moderationRemodQueueKey][job.JobID]; !ok || score != float64(job.ExecuteAt) {
		t.Fatalf("claimed job was not restored to original score: %#v", redisFake.zsets[moderationRemodQueueKey])
	}
	raw := redisFake.values[moderationRemodDataKeyPrefix+job.JobID]
	var stored moderationRestoreJob
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("unmarshal requeued job: %v", err)
	}
	if stored.Attempts != job.Attempts || stored.ExecuteAt != job.ExecuteAt {
		t.Fatalf("requeued job changed before durable retry: %+v", stored)
	}
}

func TestModerationRestoreCancellationRequeuesClaimUnchanged(t *testing.T) {
	now := int64(1_700_000_000_000)
	redisFake := newModerationTestRedis()
	redisFake.sets["twitch:chan:moderators:ids"] = map[string]struct{}{"someone": {}}
	clock := newModerationTestClock(now)
	ctx, cancel := context.WithCancel(context.Background())
	twitch := &moderationTestTwitch{}
	twitch.respond = func(call moderationTestHelixCall) (platform.HelixResponse, error) {
		if call.method == http.MethodPost && call.path == "moderation/moderators" {
			cancel()
			return moderationTestResponse(500, `{"error":"server","message":"fail"}`), nil
		}
		return moderationTestResponse(404, `{"message":"unexpected"}`), nil
	}
	job := moderationRestoreJob{
		JobID: "job-cancel", ChannelID: "chan", UserID: "u1", UserLogin: "user-ñ😀",
		Attempts: 1, ExecuteAt: now,
	}
	encoded, _ := json.Marshal(job)
	redisFake.values[moderationRemodDataKeyPrefix+job.JobID] = string(encoded)
	redisFake.zsets[moderationRemodQueueKey] = map[string]float64{job.JobID: float64(now)}
	env := moderationTestEnv(twitch, &moderationTestCache{client: redisFake}, clock)
	err := ProcessModerationRestoreJobs(ctx, env)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled process error = %v, want context.Canceled", err)
	}
	if score, ok := redisFake.zsets[moderationRemodQueueKey][job.JobID]; !ok || score != float64(job.ExecuteAt) {
		t.Fatalf("canceled claim was not requeued unchanged: %#v", redisFake.zsets[moderationRemodQueueKey])
	}
	raw := redisFake.values[moderationRemodDataKeyPrefix+job.JobID]
	var stored moderationRestoreJob
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("unmarshal canceled claim: %v", err)
	}
	if stored.Attempts != 1 || stored.ExecuteAt != job.ExecuteAt || stored.UserLogin != "user-ñ😀" {
		t.Fatalf("canceled claim mutated retry payload: %+v", stored)
	}
}

func TestActivateModerationRestoreGatesMissingCacheAndDryRun(t *testing.T) {
	if ActivateModerationRestore(nil) {
		t.Fatal("nil env activated restore loop")
	}
	if ActivateModerationRestore(&platform.Env{}) {
		t.Fatal("env without cache activated restore loop")
	}
	redisFake := newModerationTestRedis()
	env := moderationTestEnv(&moderationTestTwitch{}, &moderationTestCache{client: redisFake}, newModerationTestClock(1_700_000_000_000))
	env.Args = []string{"--dry-run"}
	if ActivateModerationRestore(env) {
		t.Fatal("dry-run env activated restore loop")
	}
}
