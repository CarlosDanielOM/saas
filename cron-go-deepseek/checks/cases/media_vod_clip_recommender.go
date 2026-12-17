package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

const (
	mediaClipQueueKey      = "cron:clip-recommendations:queue"
	mediaClipProcessingKey = "cron:clip-recommendations:processing"
	mediaClipDeadLetterKey = "cron:clip-recommendations:dead-letter"
	mediaClipDefaultLock   = "worker:clip-recommendations:lock"
	mediaClipCustomLock    = "media:clip-recommendations:lock"
	mediaClipJobName       = "clip-recommendation-analysis"
	mediaClipRecColl       = "cliprecommendations"
	mediaClipIntentColl    = "cron_job_intents"
)

func init() {
	lab.Register("vod-clip-recommender", mediaVodClipRecommenderCase)
}

func mediaVodClipRecommenderCase(ctx context.Context, s *lab.Suite) error {
	return mediaRunCase(ctx, s, mediaVodClipBody)
}

func mediaClipEnv(extra map[string]string) map[string]string {
	env := map[string]string{
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY":             mediaClipCustomLock,
		"CLIP_RECOMMENDATIONS_QUEUE_BLOCK_TIMEOUT_SECONDS": "1",
	}
	for key, value := range extra {
		env[key] = value
	}
	return env
}

// mediaHoldClipBackground occupies the supervised worker's default lock and
// wakes its blocked queue consumer with an invalid payload. The consumer then
// loses its lock, exits, and its supervisor restart waits on our hold key.
func mediaHoldClipBackground(m *mediaCase) {
	m.noErr(m.s.Redis.Set(m.ctx, mediaClipDefaultLock, "media-background-hold", 10*time.Minute).Err(), "hold background clip lock")
	m.clearRedis(mediaClipQueueKey, mediaClipProcessingKey, mediaClipDeadLetterKey)
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, "{media-poison").Err(), "wake background clip consumer")
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		queueLen, _ := m.s.Redis.LLen(m.ctx, mediaClipQueueKey).Result()
		processingLen, _ := m.s.Redis.LLen(m.ctx, mediaClipProcessingKey).Result()
		if queueLen == 0 && processingLen > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	m.clearRedis(mediaClipQueueKey, mediaClipProcessingKey, mediaClipDeadLetterKey)
	holder, err := m.s.Redis.Get(m.ctx, mediaClipDefaultLock).Result()
	m.noErr(err, "read background clip hold")
	m.require(holder == "media-background-hold", "background clip hold lock changed: %q", holder)
}

func mediaClipTimestamp(at time.Time) string {
	return at.UTC().Truncate(time.Millisecond).Format("2006-01-02T15:04:05.000Z")
}

func mediaClipRawJob(id, channel string, requestedAt time.Time, data map[string]any) string {
	job := map[string]any{
		"id":          id,
		"job":         mediaClipJobName,
		"requestedAt": mediaClipTimestamp(requestedAt),
	}
	if channel != "" {
		job["channelID"] = channel
		job["accountID"] = channel
	}
	if data != nil {
		job["data"] = data
	}
	encoded, err := json.Marshal(job)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

func mediaClipBaseData(channel, vodURL string, duration float64) map[string]any {
	return map[string]any{
		"channel":            "Channel ñandú😀",
		"sessionID":          "session-é",
		"streamID":           "stream-🎬",
		"vodID":              "vod-fixture",
		"vodUrl":             vodURL,
		"source":             "manual",
		"vodDurationMinutes": duration,
		"notBeforeUnix":      0,
	}
}

func mediaClipDeadIDs(m *mediaCase) ([]string, []string) {
	raws, err := m.s.Redis.LRange(m.ctx, mediaClipDeadLetterKey, 0, -1).Result()
	m.noErr(err, "read clip dead letter")
	ids := make([]string, 0, len(raws))
	for _, raw := range raws {
		var job map[string]any
		if err := json.Unmarshal([]byte(raw), &job); err == nil {
			if id := mediaString(job["id"]); id != "" {
				ids = append(ids, id)
			}
		}
	}
	return ids, raws
}

func mediaClipReset(m *mediaCase) {
	m.clearCollections(mediaClipRecColl, mediaClipIntentColl, "users")
	m.clearRedis(mediaClipQueueKey, mediaClipProcessingKey, mediaClipDeadLetterKey)
}

func mediaClipRequireReleased(m *mediaCase, lockKey string) {
	if exists, err := m.s.Redis.Exists(m.ctx, lockKey).Result(); err != nil || exists != 0 {
		m.fail("clip lock %s not released exists=%d err=%v", lockKey, exists, err)
	}
}

func mediaClipRequireEmptyLists(m *mediaCase) {
	for _, key := range []string{mediaClipQueueKey, mediaClipProcessingKey} {
		length, err := m.s.Redis.LLen(m.ctx, key).Result()
		m.noErr(err, "read list %s", key)
		m.require(length == 0, "%s length=%d want 0", key, length)
	}
}

func mediaClipRequireDefaultHold(m *mediaCase) {
	holder, err := m.s.Redis.Get(m.ctx, mediaClipDefaultLock).Result()
	m.noErr(err, "read background hold")
	m.require(holder == "media-background-hold", "background hold lock changed: %q", holder)
}

func mediaClipIntent(m *mediaCase, jobID string) bson.M {
	var doc bson.M
	err := m.s.DB.Collection(mediaClipIntentColl).FindOne(m.ctx, bson.M{"jobID": jobID}).Decode(&doc)
	if err != nil {
		return nil
	}
	return doc
}

func mediaClipRecDoc(id bson.ObjectID, channelID, queueJobID, status, billingStatus, notificationStatus string, analysisCompletedAt any, createdAt time.Time, extra bson.M) bson.M {
	row := bson.M{
		"_id":                   id,
		"channelID":             channelID,
		"channel":               "Channel ñandú😀",
		"sessionID":             "session-é",
		"streamID":              "stream-🎬",
		"vodID":                 "vod-fixture",
		"vodUrl":                "https://fixture.invalid/vod.mp4",
		"source":                "manual",
		"status":                status,
		"queueJobID":            queueJobID,
		"modelID":               "qwen/qwen3.8-omni-flash + meta/muse-ember-1.1",
		"vodDurationMinutes":    6,
		"costCredits":           2750,
		"billingStatus":         billingStatus,
		"notificationStatus":    notificationStatus,
		"analysisCompletedAt":   analysisCompletedAt,
		"candidateCount":        0,
		"approvedCount":         0,
		"candidates":            bson.A{},
		"previewCleanupPending": false,
		"created_at":            createdAt.UTC(),
		"updated_at":            createdAt.UTC(),
	}
	for key, value := range extra {
		row[key] = value
	}
	return row
}

func mediaVodClipBody(m *mediaCase) {
	var err error
	// Default dry-run JSON shape and inertness.
	dry := m.runDryRun(nil)
	var defaultConfig map[string]any
	m.noErr(json.Unmarshal([]byte(dry.Stdout), &defaultConfig), "parse clip dry-run JSON: %s", dry.Stdout)
	m.require(mediaString(defaultConfig["worker"]) == "clip_recommendations", "dry-run worker=%v", defaultConfig["worker"])
	m.require(mediaString(defaultConfig["queueKey"]) == mediaClipQueueKey, "dry-run queueKey=%v", defaultConfig["queueKey"])
	m.require(mediaString(defaultConfig["processingKey"]) == mediaClipProcessingKey, "dry-run processingKey=%v", defaultConfig["processingKey"])
	m.require(mediaString(defaultConfig["deadLetterKey"]) == mediaClipDeadLetterKey, "dry-run deadLetterKey=%v", defaultConfig["deadLetterKey"])
	m.require(mediaString(defaultConfig["lockKey"]) == mediaClipDefaultLock, "dry-run lockKey=%v", defaultConfig["lockKey"])
	m.require(mediaString(defaultConfig["job"]) == mediaClipJobName, "dry-run job=%v", defaultConfig["job"])
	m.require(m.number(defaultConfig["maxJobAgeSeconds"], "maxJobAgeSeconds") == 86400, "dry-run maxJobAgeSeconds=%v", defaultConfig["maxJobAgeSeconds"])
	m.require(m.number(defaultConfig["reconciliationIntervalMs"], "reconciliationIntervalMs") == 900000, "dry-run interval=%v", defaultConfig["reconciliationIntervalMs"])
	m.require(m.number(defaultConfig["reconciliationBatchSize"], "reconciliationBatchSize") == 25, "dry-run batch=%v", defaultConfig["reconciliationBatchSize"])

	overrideDry := m.runDryRun(map[string]string{
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY":            "media:clip:dry-lock",
		"CLIP_RECOMMENDATIONS_JOB_MAX_AGE_SECONDS":        "100",
		"CLIP_RECOMMENDATIONS_RECONCILIATION_INTERVAL_MS": "1000",
		"CLIP_RECOMMENDATIONS_RECONCILIATION_BATCH_SIZE":  "999",
	})
	var overrideConfig map[string]any
	m.noErr(json.Unmarshal([]byte(overrideDry.Stdout), &overrideConfig), "parse override clip dry-run: %s", overrideDry.Stdout)
	m.require(mediaString(overrideConfig["lockKey"]) == "media:clip:dry-lock", "override lockKey=%v", overrideConfig["lockKey"])
	m.require(m.number(overrideConfig["maxJobAgeSeconds"], "override max age") == 300, "override max age=%v", overrideConfig["maxJobAgeSeconds"])
	m.require(m.number(overrideConfig["reconciliationIntervalMs"], "override interval") == 60000, "override interval=%v", overrideConfig["reconciliationIntervalMs"])
	m.require(m.number(overrideConfig["reconciliationBatchSize"], "override batch") == 999, "override batch=%v", overrideConfig["reconciliationBatchSize"])
	if exists, err := m.s.Redis.Exists(m.ctx, mediaClipQueueKey, mediaClipDefaultLock).Result(); err != nil || exists != 0 {
		m.fail("clip dry-run touched redis exists=%d err=%v", exists, err)
	}

	// Invalid numeric configuration fails startup before touching Redis state.
	invalid := m.runFail(map[string]string{"CLIP_RECOMMENDATIONS_WORKER_LOCK_TTL_SECONDS": "abc"})
	m.require(strings.Contains(invalid.Stderr, "CLIP_RECOMMENDATIONS_WORKER_LOCK_TTL_SECONDS"), "invalid env stderr=%s", invalid.Stderr)
	m.require(!strings.Contains(invalid.Stdout, "Worker initialized"), "invalid env printed initialization")
	if exists, err := m.s.Redis.Exists(m.ctx, mediaClipQueueKey, mediaClipDefaultLock).Result(); err != nil || exists != 0 {
		m.fail("invalid env touched redis exists=%d err=%v", exists, err)
	}

	mediaHoldClipBackground(m)
	mediaClipReset(m)

	// Stale job (>24h) is dead-lettered without processing or creating a recommendation.
	now := time.Now().UTC()
	staleRaw := mediaClipRawJob("media-stale-1", "media-ch-stale", now.Add(-25*time.Hour), mediaClipBaseData("media-ch-stale", "https://fixture.invalid/stale.mp4", 61))
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, staleRaw).Err(), "seed stale clip job")
	staleRes := m.runOK(mediaClipEnv(nil))
	mediaRequireLog(m, mediaAllLogs(staleRes), "Stale clip recommendation job moved to dead letter without processing")
	deadIDs, _ := mediaClipDeadIDs(m)
	m.require(mediaEqualStrings(deadIDs, []string{"media-stale-1"}), "stale dead ids=%v", deadIDs)
	mediaClipRequireEmptyLists(m)
	mediaClipRequireReleased(m, mediaClipCustomLock)
	mediaClipRequireDefaultHold(m)
	m.require(m.count(mediaClipRecColl, bson.M{"queueJobID": "media-stale-1"}) == 0, "stale job created a recommendation")
	staleIntent := mediaClipIntent(m, "media-stale-1")
	m.require(staleIntent != nil, "stale durable intent missing")
	m.require(mediaString(staleIntent["status"]) == "dead", "stale intent status=%v want dead", staleIntent["status"])
	m.require(mediaString(staleIntent["reason"]) == "Clip job failed or expired", "stale intent reason=%v", staleIntent["reason"])

	// Missing channel job also dead-letters.
	mediaClipReset(m)
	noChannelData := mediaClipBaseData("", "https://fixture.invalid/nochannel.mp4", 6)
	noChannelRaw := mediaClipRawJob("media-nochannel", "", now, noChannelData)
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, noChannelRaw).Err(), "seed missing-channel job")
	noChannelRes := m.runOK(mediaClipEnv(nil))
	mediaRequireLog(m, mediaAllLogs(noChannelRes), "Job without channel ID moved to dead letter")
	deadIDs, _ = mediaClipDeadIDs(m)
	m.require(mediaEqualStrings(deadIDs, []string{"media-nochannel"}), "no-channel dead ids=%v", deadIDs)
	mediaClipRequireEmptyLists(m)
	mediaClipRequireReleased(m, mediaClipCustomLock)
	noChannelIntent := mediaClipIntent(m, "media-nochannel")
	m.require(noChannelIntent != nil && mediaString(noChannelIntent["status"]) == "dead", "no-channel intent=%+v", noChannelIntent)
	m.require(m.count(mediaClipRecColl, bson.M{"queueJobID": "media-nochannel"}) == 0, "missing channel created a recommendation")

	// Invalid raw payload and unsupported job name are dead-lettered without durable intents.
	mediaClipReset(m)
	invalidRaw := "not-json{media"
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, invalidRaw).Err(), "seed invalid clip payload")
	invalidRes := m.runOK(mediaClipEnv(nil))
	deadIDs, deadRaw := mediaClipDeadIDs(m)
	m.require(len(deadIDs) == 0 && len(deadRaw) == 1 && deadRaw[0] == invalidRaw, "invalid dead raw=%v ids=%v", deadRaw, deadIDs)
	mediaClipRequireEmptyLists(m)
	m.require(m.count(mediaClipIntentColl, bson.M{}) == 0, "invalid payload created a durable intent")
	m.require(m.count(mediaClipRecColl, bson.M{}) == 0, "invalid payload created a recommendation")
	mediaClipRequireReleased(m, mediaClipCustomLock)
	_ = invalidRes

	mediaClipReset(m)
	wrongJob := map[string]any{
		"id":          "media-wrong-job",
		"job":         "other-clip-job",
		"requestedAt": mediaClipTimestamp(now),
		"channelID":   "media-ch-wrong",
		"data":        mediaClipBaseData("media-ch-wrong", "https://fixture.invalid/wrong.mp4", 6),
	}
	wrongRawBytes, err := json.Marshal(wrongJob)
	m.noErr(err, "marshal wrong-job payload")
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, string(wrongRawBytes)).Err(), "seed wrong clip job name")
	m.runOK(mediaClipEnv(nil))
	deadIDs, _ = mediaClipDeadIDs(m)
	m.require(mediaEqualStrings(deadIDs, []string{"media-wrong-job"}), "wrong-job dead ids=%v", deadIDs)
	mediaClipRequireEmptyLists(m)
	m.require(m.count(mediaClipIntentColl, bson.M{}) == 0, "unsupported job created a durable intent")
	m.require(m.count(mediaClipRecColl, bson.M{}) == 0, "unsupported job created a recommendation")

	// Future notBeforeUnix requeues due max(now+requeueDelay, due), and a later
	// recovery/retry records the attempt increment on a fresh canonical payload.
	// A raw Redis-only future job is first adopted by durable prepare at dueAt
	// notBefore and its physical payload is acknowledged without entering
	// processJob, matching bb6f4075 durable_cron_jobs claim semantics. Seed an
	// already-claimable queued intent (due now) with nextPublishAt in the future
	// so startup recovery cannot republish a duplicate and the claim reaches
	// processJob's future retry branch.
	mediaClipReset(m)
	futureBase := time.Now().UTC()
	notBefore := futureBase.Unix() + 3
	futureData := mediaClipBaseData("media-ch-future", "https://fixture.invalid/future.mp4", 61)
	futureData["notBeforeUnix"] = notBefore
	futureRaw := mediaClipRawJob("media-future", "media-ch-future", futureBase, futureData)
	var futureRawMap map[string]any
	m.noErr(json.Unmarshal([]byte(futureRaw), &futureRawMap), "decode future clip job fixture")
	_, err = m.s.DB.Collection(mediaClipIntentColl).InsertOne(m.ctx, bson.M{
		"_id":           bson.NewObjectID(),
		"jobID":         "media-future",
		"queueKey":      mediaClipQueueKey,
		"payload":       futureRawMap,
		"status":        "queued",
		"activeKey":     mediaClipQueueKey + "\x00job:media-future",
		"dedupeUntil":   futureBase.Add(6 * time.Hour),
		"dueAt":         futureBase.Add(-time.Second),
		"nextPublishAt": futureBase.Add(30 * time.Second),
		"createdAt":     futureBase,
		"updatedAt":     futureBase,
	})
	m.noErr(err, "seed claimable future clip intent")
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, futureRaw).Err(), "seed future clip job")
	futureStart := time.Now().UTC()
	futureRes := m.runOK(mediaClipEnv(nil))
	futureEnd := time.Now().UTC()
	_ = futureRes
	deadIDs, _ = mediaClipDeadIDs(m)
	m.require(len(deadIDs) == 0, "future job unexpectedly dead-lettered: %v", deadIDs)
	mediaClipRequireEmptyLists(m)
	mediaClipRequireReleased(m, mediaClipCustomLock)
	futureIntent := mediaClipIntent(m, "media-future")
	m.require(futureIntent != nil, "future intent missing")
	m.require(mediaString(futureIntent["status"]) == "queued", "future intent status=%v want queued", futureIntent["status"])
	futurePayload := mediaAsMap(futureIntent["payload"])
	futurePayloadData := mediaAsMap(futurePayload["data"])
	m.require(int64(m.number(futurePayloadData["notBeforeUnix"], "future notBefore")) == notBefore,
		"future payload notBefore=%v want %d", futurePayloadData["notBeforeUnix"], notBefore)
	futureDue := m.timeValue(futureIntent["dueAt"], "future dueAt")
	futureNext := m.timeValue(futureIntent["nextPublishAt"], "future nextPublishAt")
	m.require(futureDue.After(futureStart.Add(4*time.Second)) && futureDue.Before(futureEnd.Add(6*time.Second)),
		"future clip dueAt=%s nextPublishAt=%s notBeforeUnix=%d want ~claim+5s (window start+4s=%s end+6s=%s)",
		futureDue, futureNext, notBefore, futureStart.Add(4*time.Second).Format(time.RFC3339Nano), futureEnd.Add(6*time.Second).Format(time.RFC3339Nano))
	m.require(futureDue.Equal(futureNext), "future dueAt != nextPublishAt")
	if count := m.count(mediaClipIntentColl, bson.M{"jobID": "media-future", "status": "queued"}); count != 1 {
		m.fail("future intent count=%d want 1", count)
	}
	m.require(!strings.Contains(mediaString(futureIntent["owner"]), "media") && futureIntent["leaseUntil"] == nil,
		"future queued intent still has raw owner/lease: owner=%v lease=%v", futureIntent["owner"], futureIntent["leaseUntil"])
	// Make the durable intent due and let a fresh process recover and process it.
	_, err = m.s.DB.Collection(mediaClipIntentColl).UpdateOne(m.ctx, bson.M{"jobID": "media-future"},
		bson.M{"$set": bson.M{
			"dueAt":                      time.Now().Add(-time.Second).UTC(),
			"nextPublishAt":              time.Now().Add(-time.Second).UTC(),
			"payload.data.notBeforeUnix": 0,
		}})
	m.noErr(err, "make future intent due")
	retryRes := m.runOK(mediaClipEnv(nil))
	retryLogs := mediaAllLogs(retryRes)
	mediaRequireLog(m, retryLogs, "Failed workflow requeued for recovery")
	retriedIntent := mediaClipIntent(m, "media-future")
	m.require(retriedIntent != nil && mediaString(retriedIntent["status"]) == "queued", "retried future intent=%+v", retriedIntent)
	retriedPayload := mediaAsMap(retriedIntent["payload"])
	retriedData := mediaAsMap(retriedPayload["data"])
	m.require(int(m.number(retriedData["attempt"], "retried attempt")) == 2, "retried payload attempt=%v want 2", retriedData["attempt"])
	retriedDue := m.timeValue(retriedIntent["dueAt"], "retried dueAt")
	m.require(retriedDue.After(time.Now().UTC().Add(3*time.Second)), "retried dueAt=%s not future", retriedDue)
	mediaClipRequireEmptyLists(m)
	deadIDs, _ = mediaClipDeadIDs(m)
	m.require(len(deadIDs) == 0, "retryable workflow failure dead-lettered: %v", deadIDs)
	futureRec := m.requireDoc(mediaClipRecColl, bson.M{"queueJobID": "media-future"}, "future failed recommendation")
	m.require(mediaString(futureRec["status"]) == "failed", "future rec status=%v", futureRec["status"])
	m.require(strings.Contains(mediaString(futureRec["errorMessage"]), "User not found for channel"), "future rec error=%q", futureRec["errorMessage"])

	// Price schedule is observable from failed-before-provider recommendations.
	priceCases := []struct {
		minutes float64
		credits float64
	}{
		{1, 2750},
		{60, 2750},
		{61, 2800},
		{61.1, 2850},
	}
	for index, price := range priceCases {
		mediaClipReset(m)
		jobID := fmt.Sprintf("media-price-%d", index)
		channel := fmt.Sprintf("media-price-ch-%d", index)
		raw := mediaClipRawJob(jobID, channel, time.Now().UTC(), mediaClipBaseData(channel, "https://fixture.invalid/price.mp4", price.minutes))
		m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, raw).Err(), "seed pricing job %d", index)
		priceRes := m.runOK(mediaClipEnv(nil))
		mediaRequireLog(m, mediaAllLogs(priceRes), "Failed workflow requeued for recovery")
		rec := m.requireDoc(mediaClipRecColl, bson.M{"queueJobID": jobID}, fmt.Sprintf("pricing recommendation %d", index))
		m.require(m.number(rec["costCredits"], fmt.Sprintf("price %v credits", price.minutes)) == price.credits,
			"price %v credits=%v want %v", price.minutes, rec["costCredits"], price.credits)
		m.require(mediaString(rec["status"]) == "failed", "price rec status=%v", rec["status"])
		m.require(mediaString(rec["errorMessage"]) == "User not found for channel", "price rec error=%q", rec["errorMessage"])
		m.require(mediaString(rec["billingStatus"]) == "pending", "price rec billingStatus=%v", rec["billingStatus"])
		priceIntent := mediaClipIntent(m, jobID)
		m.require(priceIntent != nil && mediaString(priceIntent["status"]) == "queued", "price intent=%+v", priceIntent)
		priceData := mediaAsMap(mediaAsMap(priceIntent["payload"])["data"])
		m.require(int(m.number(priceData["attempt"], "price retry attempt")) == 2, "price attempt=%v want 2", priceData["attempt"])
		mediaClipRequireEmptyLists(m)
		m.require(m.count(mediaClipRecColl, bson.M{"queueJobID": jobID}) == 1, "price created duplicate recommendation")
	}

	// Final attempt failure dead-letters and mirrors the failed payload in Redis.
	mediaClipReset(m)
	finalData := mediaClipBaseData("media-ch-faildead", "https://fixture.invalid/faildead.mp4", 61)
	finalData["attempt"] = 2
	finalRaw := mediaClipRawJob("media-faildead", "media-ch-faildead", time.Now().UTC(), finalData)
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, finalRaw).Err(), "seed final-attempt job")
	finalRes := m.runOK(mediaClipEnv(nil))
	finalLogs := mediaAllLogs(finalRes)
	mediaRequireLog(m, finalLogs, "Non-retryable workflow or exhausted retries moved to dead letter")
	finalRec := m.requireDoc(mediaClipRecColl, bson.M{"queueJobID": "media-faildead"}, "final failed recommendation")
	m.require(mediaString(finalRec["status"]) == "failed" && m.number(finalRec["costCredits"], "final cost") == 2800,
		"final rec status=%v cost=%v", finalRec["status"], finalRec["costCredits"])
	finalIntent := mediaClipIntent(m, "media-faildead")
	m.require(finalIntent != nil && mediaString(finalIntent["status"]) == "dead", "final intent=%+v", finalIntent)
	deadIDs, deadRaw = mediaClipDeadIDs(m)
	m.require(mediaEqualStrings(deadIDs, []string{"media-faildead"}), "final dead ids=%v want media-faildead", deadIDs)
	parsedDead := map[string]any{}
	m.noErr(json.Unmarshal([]byte(deadRaw[0]), &parsedDead), "parse mirrored dead payload")
	parsedDeadData := mediaAsMap(parsedDead["data"])
	m.require(int(m.number(parsedDeadData["attempt"], "dead attempt")) == 2, "dead payload attempt=%v", parsedDeadData["attempt"])
	mediaClipRequireEmptyLists(m)

	// Existing completed recommendation is acknowledged without reanalysis; a
	// duplicate delivery is terminally acknowledged without effects.
	mediaClipReset(m)
	doneID := bson.NewObjectID()
	doneTime := time.Now().UTC()
	doneCandidateID := bson.NewObjectID()
	doneRec := mediaClipRecDoc(doneID, "media-ch-done", "media-done-1", "completed", "charged", "not_required", doneTime, doneTime, bson.M{
		"candidateCount": 1,
		"approvedCount":  1,
		"candidates": bson.A{bson.M{
			"_id":             doneCandidateID,
			"startSeconds":    297.0,
			"endSeconds":      309.0,
			"reason":          "Better title ñandú😀",
			"audioConfidence": 0.9,
			"videoApproved":   true,
			"videoWhy":        "Complete punchline",
			"s3Key":           "clip-recommendations/media-ch-done/" + doneID.Hex() + "/" + doneCandidateID.Hex() + ".mp4",
			"previewUrl":      "https://fixture.invalid/preview.mp4",
			"status":          "approved",
			"twitchClipID":    "",
			"created_at":      doneTime,
		}},
	})
	_, err = m.s.DB.Collection(mediaClipRecColl).InsertOne(m.ctx, doneRec)
	m.noErr(err, "insert completed recommendation")
	doneRaw := mediaClipRawJob("media-done-1", "media-ch-done", time.Now().UTC(), mediaClipBaseData("media-ch-done", "https://fixture.invalid/done.mp4", 6))
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, doneRaw).Err(), "seed completed clip job")
	doneRes := m.runOK(mediaClipEnv(nil))
	mediaRequireLog(m, mediaAllLogs(doneRes), "Processed VOD clip recommendation job")
	doneIntent := mediaClipIntent(m, "media-done-1")
	m.require(doneIntent != nil && mediaString(doneIntent["status"]) == "completed", "completed intent=%+v", doneIntent)
	if count := m.count(mediaClipRecColl, bson.M{"queueJobID": "media-done-1"}); count != 1 {
		m.fail("completed recommendation count=%d want 1", count)
	}
	savedDone := m.requireDoc(mediaClipRecColl, bson.M{"_id": doneID}, "completed recommendation")
	m.require(mediaString(savedDone["status"]) == "completed" && m.number(savedDone["costCredits"], "done cost") == 2750,
		"saved completed rec changed: status=%v cost=%v", savedDone["status"], savedDone["costCredits"])
	savedCandidates := mediaAsArray(savedDone["candidates"])
	m.require(len(savedCandidates) == 1 && mediaString(mediaAsMap(savedCandidates[0])["reason"]) == "Better title ñandú😀",
		"saved completed candidates changed: %+v", savedCandidates)
	mediaClipRequireEmptyLists(m)
	mediaClipRequireReleased(m, mediaClipCustomLock)
	// Duplicate delivery of the same raw payload.
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipQueueKey, doneRaw).Err(), "seed duplicate completed clip job")
	m.runOK(mediaClipEnv(nil))
	doneIntent = mediaClipIntent(m, "media-done-1")
	m.require(doneIntent != nil && mediaString(doneIntent["status"]) == "completed", "duplicate changed completed intent=%+v", doneIntent)
	m.require(m.count(mediaClipRecColl, bson.M{"queueJobID": "media-done-1"}) == 1, "duplicate created another recommendation")
	m.require(m.count(mediaClipIntentColl, bson.M{"jobID": "media-done-1"}) == 1, "duplicate created another intent")
	mediaClipRequireEmptyLists(m)

	// Expired processing claim becomes uncertain and its transport payload is
	// acknowledged without replaying the workflow.
	mediaClipReset(m)
	uncertainNow := time.Now().UTC()
	uncertainData := mediaClipBaseData("media-ch-uncertain", "https://fixture.invalid/uncertain.mp4", 61)
	uncertainRaw := mediaClipRawJob("media-uncertain", "media-ch-uncertain", uncertainNow, uncertainData)
	uncertainIntentPayload := map[string]any{
		"id":          "media-uncertain",
		"job":         mediaClipJobName,
		"requestedAt": mediaClipTimestamp(uncertainNow),
		"channelID":   "media-ch-uncertain",
		"accountID":   "media-ch-uncertain",
		"data":        uncertainData,
	}
	_, err = m.s.DB.Collection(mediaClipIntentColl).InsertOne(m.ctx, bson.M{
		"_id":           bson.NewObjectID(),
		"jobID":         "media-uncertain",
		"queueKey":      mediaClipQueueKey,
		"payload":       uncertainIntentPayload,
		"status":        "processing",
		"owner":         "old-owner",
		"token":         "old-token",
		"leaseUntil":    uncertainNow.Add(-time.Minute),
		"activeKey":     mediaClipQueueKey + "\x00job:media-uncertain",
		"dedupeUntil":   uncertainNow.Add(6 * time.Hour),
		"dueAt":         uncertainNow.Add(-2 * time.Minute),
		"nextPublishAt": uncertainNow.Add(-2 * time.Minute),
		"createdAt":     uncertainNow.Add(-3 * time.Minute),
		"updatedAt":     uncertainNow.Add(-2 * time.Minute),
	})
	m.noErr(err, "seed expired processing intent")
	m.noErr(m.s.Redis.LPush(m.ctx, mediaClipProcessingKey, uncertainRaw).Err(), "seed expired processing payload")
	uncertainRes := m.runOK(mediaClipEnv(nil))
	_ = uncertainRes
	uncertainIntent := mediaClipIntent(m, "media-uncertain")
	m.require(uncertainIntent != nil, "uncertain intent disappeared")
	m.require(mediaString(uncertainIntent["status"]) == "uncertain", "uncertain status=%v want uncertain", uncertainIntent["status"])
	m.require(mediaString(uncertainIntent["reason"]) == "processing lease expired", "uncertain reason=%v", uncertainIntent["reason"])
	if _, hasOwner := uncertainIntent["owner"]; hasOwner && uncertainIntent["owner"] != nil && uncertainIntent["owner"] != "" {
		m.fail("uncertain intent retained owner=%v", uncertainIntent["owner"])
	}
	mediaClipRequireEmptyLists(m)
	deadIDs, _ = mediaClipDeadIDs(m)
	m.require(len(deadIDs) == 0, "uncertain recovery dead-lettered: %v", deadIDs)
	m.require(m.count(mediaClipRecColl, bson.M{"queueJobID": "media-uncertain"}) == 0, "uncertain recovery replayed workflow")
	m.require(m.count(mediaClipIntentColl, bson.M{"jobID": "media-uncertain"}) == 1, "uncertain recovery created duplicate intent")

	// Startup reconciliation enqueues recovery jobs with bounded fields and
	// rotates the retry deadline; the consumed billing retry fails honestly offline.
	mediaClipReset(m)
	reconNow := time.Now().UTC()
	reconRecA := bson.NewObjectID()
	reconRecB := bson.NewObjectID()
	_, err = m.s.DB.Collection(mediaClipRecColl).InsertMany(m.ctx, []any{
		mediaClipRecDoc(reconRecA, "media-recon-a", "media-recon-original-a", "completed", "pending", "not_required", reconNow, reconNow.Add(-2*time.Second), bson.M{
			"vodUrl":             "https://fixture.invalid/recon-a.mp4",
			"billingNextRetryAt": nil,
		}),
		mediaClipRecDoc(reconRecB, "media-recon-b", "media-recon-original-b", "completed", "pending", "not_required", reconNow, reconNow.Add(-1*time.Second), bson.M{
			"vodUrl":             "https://fixture.invalid/recon-b.mp4",
			"billingNextRetryAt": nil,
		}),
	})
	m.noErr(err, "insert reconciliation recommendations")
	reconStart := time.Now().UTC()
	reconRes := m.runOK(mediaClipEnv(nil))
	_ = reconRes
	reconEnd := time.Now().UTC()
	decodedA := m.requireDoc(mediaClipRecColl, bson.M{"_id": reconRecA}, "recon recommendation A")
	decodedB := m.requireDoc(mediaClipRecColl, bson.M{"_id": reconRecB}, "recon recommendation B")
	m.require(mediaString(decodedA["billingStatus"]) == "failed", "recon A billingStatus=%v want failed", decodedA["billingStatus"])
	m.require(strings.Contains(mediaString(decodedA["chargeError"]), "User not found for channel"), "recon A chargeError=%q", decodedA["chargeError"])
	reconRetryA := m.timeValue(decodedA["billingNextRetryAt"], "recon A billingNextRetryAt")
	m.require(reconRetryA.After(reconStart.Add(5*time.Hour)) && reconRetryA.Before(reconEnd.Add(7*time.Hour)),
		"recon A billingNextRetryAt=%s want ~+6h", reconRetryA)
	m.require(mediaString(decodedB["billingStatus"]) == "pending" && mediaString(decodedB["status"]) == "completed",
		"recon B state changed: billing=%v status=%v", decodedB["billingStatus"], decodedB["status"])
	reconRetryB := m.timeValue(decodedB["billingNextRetryAt"], "recon B billingNextRetryAt")
	m.require(reconRetryB.After(reconStart.Add(14*time.Minute)) && reconRetryB.Before(reconEnd.Add(16*time.Minute)),
		"recon B billingNextRetryAt=%s want ~+15m", reconRetryB)
	var reconIntentA bson.M
	err = m.s.DB.Collection(mediaClipIntentColl).FindOne(m.ctx, bson.M{
		"queueKey":                              mediaClipQueueKey,
		"payload.data.recommendationQueueJobID": "media-recon-original-a",
	}).Decode(&reconIntentA)
	m.noErr(err, "find recon intent A")
	m.require(reconIntentA != nil, "recon intent A missing")
	reconQueue, err := m.s.Redis.LRange(m.ctx, mediaClipQueueKey, 0, -1).Result()
	m.noErr(err, "read recon queue")
	m.require(len(reconQueue) == 1, "recon queue length=%d want 1", len(reconQueue))
	var reconQueued map[string]any
	m.noErr(json.Unmarshal([]byte(reconQueue[0]), &reconQueued), "parse recon queued job: %s", reconQueue[0])
	reconQueuedData := mediaAsMap(reconQueued["data"])
	m.require(mediaString(reconQueuedData["recommendationQueueJobID"]) == "media-recon-original-b", "recon queued recommendation id=%v", reconQueuedData["recommendationQueueJobID"])
	m.require(mediaString(reconQueued["requestedBy"]) == "clip-recommendation-reconciliation", "recon queued requestedBy=%v", reconQueued["requestedBy"])
	m.require(mediaString(reconQueuedData["recoveryMode"]) == "completion" &&
		mediaString(reconQueuedData["source"]) == "recovery" &&
		mediaString(reconQueuedData["originalSource"]) == "manual", "recon queued data=%+v", reconQueuedData)
	reconIntentB := mediaClipIntent(m, mediaString(reconQueued["id"]))
	m.require(reconIntentB != nil, "recon intent B missing")
	m.require(mediaString(reconIntentB["status"]) == "queued", "recon intent B status=%v", reconIntentB["status"])
	reconPayloadB := mediaAsMap(reconIntentB["payload"])
	reconDataB := mediaAsMap(reconPayloadB["data"])
	m.require(mediaString(reconPayloadB["requestedBy"]) == "clip-recommendation-reconciliation", "recon intent B requestedBy=%v", reconPayloadB["requestedBy"])
	m.require(mediaString(reconPayloadB["dedupeKey"]) == "cron:jobs:dedupe:clip-recommendation-recovery:media-recon-original-b", "recon intent B dedupeKey=%v", reconPayloadB["dedupeKey"])
	m.require(mediaString(reconDataB["recommendationQueueJobID"]) == "media-recon-original-b" &&
		mediaString(reconDataB["recoveryMode"]) == "completion" &&
		mediaString(reconDataB["source"]) == "recovery" &&
		mediaString(reconDataB["originalSource"]) == "manual" &&
		mediaString(reconDataB["channelID"]) == "media-recon-b", "recon intent B data=%+v", reconDataB)
	reconIntentAData := mediaAsMap(mediaAsMap(reconIntentA["payload"])["data"])
	reconIntentAJob := mediaAsMap(reconIntentA["payload"])
	m.require(mediaString(reconIntentA["status"]) == "queued", "recon intent A status=%v", reconIntentA["status"])
	m.require(int(m.number(reconIntentAData["attempt"], "recon A attempt")) == 2, "recon A attempt=%v want 2", reconIntentAData["attempt"])
	m.require(mediaString(reconIntentAJob["dedupeKey"]) == "cron:jobs:dedupe:clip-recommendation-recovery:media-recon-original-a", "recon A dedupeKey=%v", reconIntentAJob["dedupeKey"])
	processingLen, err := m.s.Redis.LLen(m.ctx, mediaClipProcessingKey).Result()
	m.noErr(err, "read recon processing length")
	m.require(processingLen == 0, "recon processing length=%d", processingLen)
	deadIDs, _ = mediaClipDeadIDs(m)
	m.require(len(deadIDs) == 0, "recon dead-lettered jobs: %v", deadIDs)

	// Lock contention with a custom key waits past a short other-owner TTL.
	mediaClipReset(m)
	contentionKey := "media:clip:contention"
	m.clearRedis(contentionKey)
	m.noErr(m.s.Redis.Set(m.ctx, contentionKey, "other-owner", 3000*time.Millisecond).Err(), "seed clip contention lock")
	contentionEnv := mediaClipEnv(map[string]string{
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_KEY":      contentionKey,
		"CLIP_RECOMMENDATIONS_WORKER_LOCK_RETRY_MS": "2000",
	})
	contendStart := time.Now()
	contendRes := m.runOKTimeout(contentionEnv, 15*time.Second)
	contendDuration := time.Since(contendStart)
	m.require(contendDuration >= 1500*time.Millisecond, "clip lock contention returned too quickly: %s", contendDuration)
	mediaRequireLog(m, mediaAllLogs(contendRes), "Another worker is active. Waiting for lock.")
	mediaClipRequireReleased(m, contentionKey)
	mediaClipRequireDefaultHold(m)
	mediaClipRequireEmptyLists(m)

	// Supplementary IN-PROCESS injected check (not compiled CLI coverage):
	// real clip recovery billing + Polar immediate event over lab Redis/Mongo
	// with a fake HTTP Doer. The mandatory /app/cron CLI cases above are kept.
	mediaPolarVodClipInjected(m)
}
