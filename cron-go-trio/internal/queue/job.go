package queue

import (
	"time"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Job is the CronQueueJob shared by producers, Redis lists and Mongo.
// Empty strings and nil Data mean absent for new jobs. Mongo reads also
// retain the field order and explicit nulls of the stored Mixed payload.
type Job struct {
	ID, Job, RequestedAt                      string
	RequestedBy, UserID, AccountID, ChannelID string
	Data                                      bson.D
	DedupeKey                                 string

	stored bson.D
}

// Clone returns a copy whose Data can be changed without touching j.
func (j Job) Clone() Job {
	j.Data = doc.CloneD(j.Data)
	return j
}

// WithData returns a copy with one data key set, keeping its position like
// {...job, data: {...job.data, key: value}}.
func (j Job) WithData(key string, value any) Job {
	j.Data = doc.With(j.Data, key, value)
	return j
}

// Channel is the channel the job targets: channelID, then accountID, then
// data.channelID, trimmed (the stream-memory and clip workers' rule).
func (j Job) Channel() string {
	if value := doc.TrimSpace(j.ChannelID); value != "" {
		return value
	}
	if value := doc.TrimSpace(j.AccountID); value != "" {
		return value
	}
	return doc.Trimmed(j.Data, "channelID")
}

// NotBeforeUnix is Number(job.data?.notBeforeUnix || 0) in seconds.
func (j Job) NotBeforeUnix() float64 {
	value := doc.Get(j.Data, "notBeforeUnix")
	if !doc.Truthy(value) {
		return 0
	}
	return doc.Number(value)
}

// RequestedTime parses requestedAt like Date.parse; ok is false when it is
// not a valid ISO time (NaN in TypeScript).
func (j Job) RequestedTime() (time.Time, bool) {
	return doc.ParseISO(j.RequestedAt)
}

// Serialize is serializeCronQueueJob: JSON.stringify of the job.
func Serialize(job Job) string {
	text, err := doc.MarshalString(job)
	if err != nil {
		// Data comes from JSON, BSON or producers; an unsupported Go value
		// there is a programming error, like a cyclic object in JSON.stringify.
		panic("queue: cannot serialize job: " + err.Error())
	}
	return text
}

// MarshalJSON lets encoding/json callers get the same wire text.
func (j Job) MarshalJSON() ([]byte, error) {
	return doc.Marshal(j.JSValue())
}

// Parse is parseCronQueueJob. It returns ok=false for invalid JSON, a
// non-object, or a missing job name. Missing id and requestedAt are filled
// with a new UUID and now (via the given generators). String fields are
// trimmed; non-string fields count as absent. Data is kept only when it is
// an object (TypeScript also kept arrays; no producer writes one).
func Parse(payload string, now func() time.Time, uuid func() string) (Job, bool) {
	document, err := doc.ParseObject([]byte(payload))
	if err != nil {
		return Job{}, false
	}
	job, ok := FromDocument(document, now, uuid)
	// JSON.parse produces JS Numbers. All numeric fields used by these
	// producers (attempt, notBeforeUnix, vodDurationMinutes) live in data.
	// Store integral values as Node BSON int32 on legacy adoption.
	for i, field := range job.Data {
		if n, numeric := field.Value.(float64); numeric {
			job.Data[i].Value = doc.NumberValue(n)
		}
	}
	return job, ok
}

// FromDocument normalizes an already decoded payload with Parse's rules.
func FromDocument(document any, now func() time.Time, uuid func() string) (Job, bool) {
	name := doc.Trimmed(document, "job")
	if name == "" {
		return Job{}, false
	}
	job := Job{
		ID:          doc.Trimmed(document, "id"),
		Job:         name,
		RequestedAt: doc.Trimmed(document, "requestedAt"),
		RequestedBy: doc.Trimmed(document, "requestedBy"),
		UserID:      doc.Trimmed(document, "userID"),
		AccountID:   doc.Trimmed(document, "accountID"),
		ChannelID:   doc.Trimmed(document, "channelID"),
		Data:        doc.Document(document, "data"),
		DedupeKey:   doc.Trimmed(document, "dedupeKey"),
	}
	if job.ID == "" {
		job.ID = uuid()
	}
	if job.RequestedAt == "" {
		job.RequestedAt = doc.ISOTime(now())
	}
	return job, true
}
