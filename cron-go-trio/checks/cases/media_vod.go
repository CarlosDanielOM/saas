package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/clips"
	"dimacron/internal/media"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func init() { lab.Register("vod-clip-recommender", mediaVOD) }

const (
	mediaClips      = "cliprecommendations"
	mediaReady      = "cron:clip-recommendations:queue"
	mediaProcessing = "cron:clip-recommendations:processing"
	mediaDead       = "cron:clip-recommendations:dead-letter"
	mediaClipLock   = "worker:clip-recommendations:lock"
	mediaClipJob    = "clip-recommendation-analysis"
	mediaCharge     = "clip-recommendation-charge:lab-vod"
	mediaBalance    = "twitch:7921:ai:credits"
	mediaReceipts   = "cron:ai-usage-receipts:queue"
	mediaVODSource  = "https://www.twitch.tv/videos/123"
)

func mediaVOD(ctx context.Context, s *lab.Suite) (failure error) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	vars := map[string]string{"CLIP_RECOMMENDATIONS_QUEUE_BLOCK_TIMEOUT_SECONDS": "1", "OPENROUTER_API_KEY": "ai-lab", "POLARSH_OAT": "billing-lab"}
	// The processing list survives a crash. A stale legacy payload must be
	// adopted and dead-lettered, while an expired durable lease is ambiguous.
	stale := fmt.Sprintf(`{"job":%q,"id":"stale","channelID":"7921","requestedAt":%q,"data":{"channel":"mañana猫"}}`, mediaClipJob, now.Add(-25*time.Hour).Format(time.RFC3339))
	if err := s.Redis.LPush(ctx, mediaProcessing, stale).Err(); err != nil {
		return err
	}
	expired := now.Add(-time.Hour)
	intents := s.DB.Collection(mediaIntents)
	if _, err := intents.InsertOne(ctx, bson.M{"jobID": "lost", "queueKey": mediaReady, "status": "processing", "leaseUntil": expired,
		"owner": "stopped", "token": "old", "dedupeUntil": now.Add(time.Hour), "dueAt": expired, "nextPublishAt": expired, "createdAt": expired, "updatedAt": expired,
		"payload": bson.M{"id": "lost", "job": mediaClipJob, "channelID": "7921", "requestedAt": expired.Format(time.RFC3339)}}); err != nil {
		return err
	}
	if err := s.Once(ctx, vars); err != nil {
		return err
	}
	lost := mediaIntent("lost", "uncertain")
	lost["reason"] = "processing lease expired"
	if err := mediaCount(ctx, s, mediaIntents, lost, 1); err != nil {
		return err
	}
	dead := mediaIntent("stale", "dead")
	dead["payload.data.channel"] = "mañana猫"
	dead["queueKey"] = mediaReady
	if err := mediaCount(ctx, s, mediaIntents, dead, 1); err != nil {
		return err
	}
	if err := mediaIntentIndexes(ctx, s); err != nil {
		return err
	}
	if err := mediaClipIdle(ctx, s); err != nil {
		return err
	}
	// Replayed terminal payloads do not get a second dead-letter entry.
	if err := s.Redis.RPush(ctx, mediaReady, stale).Err(); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, nil); err != nil {
		return err
	}
	if err := mediaClipIdle(ctx, s); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaClips, bson.M{}, 0); err != nil {
		return err
	}

	data, err := mediaMP4(ctx)
	if err != nil {
		return err
	}
	var downloads atomic.Int32
	server := s.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vod.mp4" || (r.Method != "GET" && r.Method != "HEAD") {
			w.WriteHeader(404)
			return
		}
		if r.Method == "GET" {
			downloads.Add(1)
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "vod.mp4", now, bytes.NewReader(data))
	}))
	_, err = s.DB.Collection("users").InsertOne(ctx, bson.M{"accounts": bson.A{bson.M{"type": "twitch", "id": "7921", "name": "mañana猫"}},
		"plan_tier": "premium", "language": "es", "polar_sh_customer_id": "customer-lab"})
	if err != nil {
		return err
	}
	if err := s.Redis.Set(ctx, mediaBalance, `{"version":3,"limit":5000,"used":0,"balance":5000,"available":true,"status":"available"}`, 5*time.Minute).Err(); err != nil {
		return err
	}
	// As in the TypeScript clip-worker fixture, substitute the download only
	// after source validation. Keep the real yt-dlp and ffmpeg pipeline.
	var attempts int
	ctx = clips.WithVODDownloader(ctx, func(ctx context.Context, source, output string, timeout time.Duration) error {
		attempts++
		if source != mediaVODSource || attempts != 1 || timeout != 3*time.Hour {
			return fmt.Errorf("unexpected VOD download")
		}
		return media.New(nil).DownloadVOD(ctx, server.URL+"/vod.mp4", output, timeout)
	})
	job := fmt.Sprintf(`{"id":"lab-vod","job":%q,"requestedAt":%q,"requestedBy":"fixture","channelID":"7921","data":{"source":"stream_offline","sessionID":"s1","channel":"mañana猫","vodID":"123","vodUrl":%q,"vodDurationMinutes":60.1}}`,
		mediaClipJob, now.Format(time.RFC3339), mediaVODSource)
	if err := s.Redis.LPush(ctx, mediaReady, job).Err(); err != nil {
		return err
	}
	fake := &mediaClipProviders{suite: s}
	// The shared runner redacts arbitrary errors. Report only fixed labels,
	// including which provider exchange was missing after an aborted pass.
	stage := "analysis"
	defer func() {
		if failure == nil {
			return
		}
		if stage == "analysis" {
			switch {
			case attempts == 0:
				stage = "before download"
			case downloads.Load() == 0:
				stage = "local download"
			case fake.calls == 0:
				stage = "audio"
			case fake.calls == 1:
				stage = "video"
			case fake.calls == 2:
				stage = "initial ingest"
			}
		}
		fmt.Fprintln(os.Stderr, "VOD fixture failed during", stage)
	}()
	if err := s.Injected(ctx, vars, fake); err != nil {
		return err
	}
	downloaded := downloads.Load()
	if attempts != 1 || downloaded == 0 || fake.invalid || fake.calls != 3 {
		return fmt.Errorf("expected local download, audio, video and incomplete charge")
	}
	stage = "failed billing projection"
	if err := mediaClipIdle(ctx, s); err != nil {
		return err
	}
	if err := mediaClipProjection(ctx, s, false); err != nil {
		return err
	}
	stage = "retry scheduling"
	retry := mediaIntent("lab-vod", "queued")
	retry["payload.data.attempt"] = 2
	retry["automaticKey"] = "cron:jobs:accepted:" + mediaClipJob + ":7921:s1"
	retry["dueAt"] = bson.M{"$gte": now.Add(5*time.Second - time.Second), "$lte": time.Now().Add(6 * time.Second)}
	retry["$expr"] = bson.M{"$eq": bson.A{"$dueAt", "$nextPublishAt"}}
	if err := mediaCount(ctx, s, mediaIntents, retry, 1); err != nil {
		return err
	}
	stage = "checkpoints"
	if err := mediaClipCheckpoints(ctx, s, fake); err != nil {
		return err
	}
	stage = "unconfirmed charge"
	if err := mediaClipCredits(ctx, s, 0); err != nil {
		return err
	}
	// Make only the durable retry due. No transport payload is supplied.
	stage = "billing retry"
	if _, err := intents.UpdateOne(ctx, retry, bson.M{"$set": bson.M{"dueAt": expired, "nextPublishAt": expired}}); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, fake); err != nil {
		return err
	}
	if fake.invalid || fake.calls != 4 || attempts != 1 || downloads.Load() != downloaded {
		return fmt.Errorf("billing retry repeated analysis or used a different identity")
	}
	stage = "charged projection"
	if err := mediaClipProjection(ctx, s, true); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaIntents, mediaIntent("lab-vod", "completed"), 1); err != nil {
		return err
	}
	if got, err := s.Redis.Get(ctx, retry["automaticKey"].(string)).Result(); err != nil || got != "1" {
		return fmt.Errorf("automatic acceptance marker missing")
	}
	if err := mediaCount(ctx, s, "cliprecommendationconfigs", bson.M{"channelID": "7921", "autoAnalyzeEnabled": false, "lastAnalyzedAt": bson.M{"$type": "date"}}, 1); err != nil {
		return err
	}
	stage = "confirmed debit and receipt"
	if err := mediaClipCredits(ctx, s, 2800); err != nil {
		return err
	}
	stage = "terminal replay"
	if err := s.Redis.RPush(ctx, mediaReady, job).Err(); err != nil {
		return err
	}
	if err := s.Injected(ctx, vars, nil); err != nil {
		return err
	}
	if attempts != 1 || downloads.Load() != downloaded {
		return fmt.Errorf("replayed download")
	}
	if err := mediaClipIdle(ctx, s); err != nil {
		return err
	}
	if err := mediaClipCredits(ctx, s, 2800); err != nil {
		return err
	}
	if err := mediaCount(ctx, s, mediaClips, bson.M{}, 1); err != nil {
		return err
	}
	return mediaClipProjection(ctx, s, true)
}

func mediaClipIdle(ctx context.Context, s *lab.Suite) error {
	if n, err := s.Redis.Exists(ctx, mediaReady, mediaProcessing, mediaClipLock).Result(); err != nil || n != 0 {
		return fmt.Errorf("clip transport or lock not released")
	}
	list, err := s.Redis.LRange(ctx, mediaDead, 0, -1).Result()
	var mirror struct{ ID, Job string }
	if err != nil || len(list) != 1 || json.Unmarshal([]byte(list[0]), &mirror) != nil || mirror.ID != "stale" || mirror.Job != mediaClipJob {
		return fmt.Errorf("wrong clip dead-letter mirror")
	}
	return nil
}

func mediaClipProjection(ctx context.Context, s *lab.Suite, charged bool) error {
	date := bson.M{"$type": "date"}
	match := bson.M{"_id": bson.M{"$type": "objectId"}, "queueJobID": "lab-vod", "channelID": "7921", "channel": "mañana猫",
		"vodID": "123", "vodUrl": mediaVODSource, "billingLastAttemptAt": date,
		"status": "completed", "source": "stream_offline", "sessionID": "s1", "vodDurationMinutes": 61, "costCredits": 2800,
		"modelID": "qwen/qwen3.8-omni-flash + meta/muse-ember-1.1", "analysisCompletedAt": date, "completedAt": date, "created_at": date, "updated_at": date,
		"candidateCount": 1, "approvedCount": 0, "candidates": bson.M{"$size": 1}, "candidates.0._id": bson.M{"$type": "objectId"},
		"candidates.0.startSeconds": 0, "candidates.0.endSeconds": 6, "candidates.0.reason": "¡Qué salto! 猫",
		"candidates.0.audioConfidence": 0.93, "candidates.0.status": "rejected", "candidates.0.videoApproved": false, "candidates.0.videoWhy": "Sin reacción 😴"}
	if charged {
		match["billingStatus"], match["billingAttemptCount"], match["chargedAt"], match["billingNextRetryAt"] = "charged", 2, date, nil
		match["notificationStatus"] = "not_required"
	} else {
		match["billingStatus"], match["billingAttemptCount"], match["chargedAt"], match["billingNextRetryAt"] = "failed", 1, nil, date
		match["notificationStatus"] = "pending"
		match["$expr"] = bson.M{"$eq": bson.A{bson.M{"$subtract": bson.A{"$billingNextRetryAt", "$billingLastAttemptAt"}}, (6 * time.Hour).Milliseconds()}}
	}
	return mediaCount(ctx, s, mediaClips, match, 1)
}

func mediaClipCredits(ctx context.Context, s *lab.Suite, used int) error {
	raw, err := s.Redis.Get(ctx, mediaBalance).Result()
	var c struct{ Used, Balance int }
	if err != nil || json.Unmarshal([]byte(raw), &c) != nil || c.Used != used || c.Balance != 5000-used {
		return fmt.Errorf("wrong clip debit")
	}
	rows, err := s.Redis.LRange(ctx, mediaReceipts, 0, -1).Result()
	if err != nil {
		return err
	}
	marker := fmt.Sprintf("twitch:7921:ai:usage-local:%x", sha256.Sum256([]byte(mediaCharge)))
	if used == 0 {
		if n, err := s.Redis.Exists(ctx, marker).Result(); err != nil || n != 0 || len(rows) != 0 {
			return fmt.Errorf("projected an incomplete ingest")
		}
		return nil
	}
	var receipt struct {
		ID, ChannelID, Category, Operation string
		Credits                            int
		CostUSD                            *float64
	}
	if len(rows) != 1 || json.Unmarshal([]byte(rows[0]), &receipt) != nil || receipt.ID != mediaCharge || receipt.ChannelID != "7921" ||
		receipt.Category != "clip_recommendation" || receipt.Operation != "analyze_vod" || receipt.Credits != used || receipt.CostUSD != nil {
		return fmt.Errorf("incorrect clip receipt")
	}
	if err := mediaTTL(ctx, s, marker, 31*24*time.Hour); err != nil {
		return err
	}
	return mediaTTL(ctx, s, mediaBalance, 31*24*time.Hour)
}
