package clips

import (
	"context"
	"math"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/queue"
	"dimacron/internal/shared"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func recoveryFilter(now time.Time) bson.M {
	ready := bson.M{"$in": bson.A{"pending", "failed"}}
	return bson.M{"queueJobID": bson.M{"$type": "string", "$ne": ""}, "$or": bson.A{
		bson.M{"status": "completed", "analysisCompletedAt": bson.M{"$ne": nil}, "$or": bson.A{
			bson.M{"billingStatus": ready, "$or": shared.DueOrUnset("billingNextRetryAt", now)},
			bson.M{"billingStatus": "charged", "notificationStatus": ready, "$or": shared.DueOrUnset("notificationNextRetryAt", now)},
		}},
		bson.M{"status": "failed", "analysisCompletedAt": nil, "billingStatus": bson.M{"$ne": "charged"}, "previewCleanupPending": true, "$or": shared.DueOrUnset("previewCleanupNextRetryAt", now)},
	}}
}

func recoveryJob(rec bson.M, interval time.Duration) (queue.EnqueueInput, string) {
	key := doc.Trimmed(rec, "queueJobID")
	mode, field := "completion", "billingNextRetryAt"
	if rec["status"] == "failed" {
		mode, field = "cleanup", "previewCleanupNextRetryAt"
	} else if rec["billingStatus"] == "charged" {
		field = "notificationNextRetryAt"
	}
	data := bson.D{{Key: "recommendationQueueJobID", Value: key}, {Key: "recoveryMode", Value: mode}}
	for _, name := range []string{"channelID", "channel", "sessionID", "streamID", "vodID", "vodUrl", "vodDurationMinutes"} {
		if v, ok := rec[name]; ok {
			data = append(data, bson.E{Key: name, Value: v})
		}
	}
	data = append(data, bson.E{Key: "source", Value: "recovery"})
	if v, ok := rec["source"]; ok {
		data = append(data, bson.E{Key: "originalSource", Value: v})
	}
	return queue.EnqueueInput{Job: queue.ClipAnalysisJob, QueueKey: queue.ClipQueueKey, RequestedBy: "clip-recommendation-reconciliation",
		ChannelID: doc.String(rec, "channelID"), DedupeToken: "clip-recommendation-recovery:" + key, DedupeSeconds: max(3600, int64(math.Ceil(interval.Seconds()*4))), Data: data}, field
}

// Reconcile rotates even deduplicated jobs out of the scan, but only if
// their retry deadline and phase have not advanced during enqueue.
func (s *Service) Reconcile(ctx context.Context, q *queue.Queue, batch int, interval time.Duration, active func(context.Context) error) (int, error) {
	if err := active(ctx); err != nil {
		return 0, err
	}
	now := doc.JSTime(s.env.Clock.Now())
	records := s.db.Collection("cliprecommendations")
	cursor, err := records.Find(ctx, recoveryFilter(now), options.Find().SetSort(bson.D{{Key: "updated_at", Value: 1}}).SetLimit(int64(min(500, max(1, batch)))).SetProjection(bson.M{"candidates": 0, "notificationPayload": 0}))
	if err != nil {
		return 0, err
	}
	defer cursor.Close(ctx)
	n := 0
	for cursor.Next(ctx) {
		var rec bson.M
		if err = cursor.Decode(&rec); err != nil {
			return n, err
		}
		if doc.Trimmed(rec, "queueJobID") == "" {
			continue
		}
		if err = active(ctx); err != nil {
			return n, err
		}
		input, field := recoveryJob(rec, interval)
		result, err := q.Enqueue(ctx, input)
		if err != nil {
			return n, err
		}
		if result.Enqueued {
			n++
		}
		_, err = records.UpdateOne(ctx, bson.M{"_id": rec["_id"], "status": rec["status"], "billingStatus": rec["billingStatus"], field: rec[field]},
			bson.M{"$set": bson.M{field: now.Add(interval), "updated_at": s.env.Clock.Now()}})
		if err != nil {
			return n, err
		}
	}
	return n, cursor.Err()
}
