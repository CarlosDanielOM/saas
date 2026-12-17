package queue

import (
	"fmt"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func jobToBSON(job Job) bson.M {
	out := bson.M{
		"id":          job.ID,
		"job":         job.Job,
		"requestedAt": job.RequestedAt,
	}
	if job.RequestedBy != "" {
		out["requestedBy"] = job.RequestedBy
	}
	if job.UserID != "" {
		out["userID"] = job.UserID
	}
	if job.AccountID != "" {
		out["accountID"] = job.AccountID
	}
	if job.ChannelID != "" {
		out["channelID"] = job.ChannelID
	}
	if job.Data != nil {
		out["data"] = job.Data
	}
	if job.DedupeKey != "" {
		out["dedupeKey"] = job.DedupeKey
	}
	return out
}

func jobFromBSON(m bson.M) Job {
	if m == nil {
		return Job{}
	}
	job := Job{
		ID:          doc.String(m, "id"),
		Job:         doc.String(m, "job"),
		RequestedAt: doc.String(m, "requestedAt"),
		RequestedBy: doc.String(m, "requestedBy"),
		UserID:      doc.String(m, "userID"),
		AccountID:   doc.String(m, "accountID"),
		ChannelID:   doc.String(m, "channelID"),
		DedupeKey:   doc.String(m, "dedupeKey"),
	}
	if data := doc.Map(m, "data"); data != nil {
		if normalized, ok := normalizeBSONValue(data).(map[string]any); ok {
			job.Data = normalized
		}
	}
	return job
}

func normalizeBSONValue(value any) any {
	switch typed := value.(type) {
	case bson.D:
		out := make(map[string]any, len(typed))
		for _, entry := range typed {
			out[entry.Key] = normalizeBSONValue(entry.Value)
		}
		return out
	case bson.M:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = normalizeBSONValue(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = normalizeBSONValue(item)
		}
		return out
	case bson.A:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = normalizeBSONValue(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = normalizeBSONValue(item)
		}
		return out
	case bson.ObjectID:
		return typed.Hex()
	case bson.DateTime:
		return typed.Time()
	default:
		return value
	}
}

func documentID(m bson.M) any {
	if m == nil {
		return nil
	}
	return m["_id"]
}

func idString(id any) string {
	switch typed := id.(type) {
	case bson.ObjectID:
		return typed.Hex()
	case string:
		return typed
	case nil:
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

func mongoID(id string) any {
	if oid, err := bson.ObjectIDFromHex(id); err == nil {
		return oid
	}
	return id
}

type intentDocument struct {
	ID            any
	JobID         string
	QueueKey      string
	Payload       Job
	Status        string
	AutomaticKey  string
	ActiveKey     string
	DedupeUntil   time.Time
	DueAt         time.Time
	NextPublishAt time.Time
	Owner         string
	Token         string
	LeaseUntil    *time.Time
	Reason        string
}

func decodeIntent(m bson.M) intentDocument {
	out := intentDocument{
		ID:            documentID(m),
		JobID:         doc.String(m, "jobID"),
		QueueKey:      doc.String(m, "queueKey"),
		Status:        doc.String(m, "status"),
		AutomaticKey:  doc.String(m, "automaticKey"),
		ActiveKey:     doc.String(m, "activeKey"),
		DedupeUntil:   doc.Time(m, "dedupeUntil"),
		DueAt:         doc.Time(m, "dueAt"),
		NextPublishAt: doc.Time(m, "nextPublishAt"),
		Owner:         doc.String(m, "owner"),
		Token:         doc.String(m, "token"),
		Reason:        doc.String(m, "reason"),
	}
	if lease := doc.Time(m, "leaseUntil"); !lease.IsZero() {
		out.LeaseUntil = &lease
	}
	if payload := doc.Map(m, "payload"); payload != nil {
		out.Payload = jobFromBSON(payload)
	}
	return out
}
