package queue

import (
	"fmt"

	"dimacron/internal/doc"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// enqueueCronJob and parseCronQueueJob construct properties in this order.
var jobKeys = [...]string{"id", "job", "requestedAt", "requestedBy", "userID", "accountID", "channelID", "data", "dedupeKey"}

func (j *Job) stringField(key string) *string {
	switch key {
	case "id":
		return &j.ID
	case "job":
		return &j.Job
	case "requestedAt":
		return &j.RequestedAt
	case "requestedBy":
		return &j.RequestedBy
	case "userID":
		return &j.UserID
	case "accountID":
		return &j.AccountID
	case "channelID":
		return &j.ChannelID
	case "dedupeKey":
		return &j.DedupeKey
	}
	return nil
}

func (j *Job) typedField(key string) (any, bool) {
	if key == "data" {
		if j.Data != nil {
			return j.Data, true
		}
	} else if field := j.stringField(key); field != nil && *field != "" {
		return *field, true
	}
	return nil, false
}

// GetField implements doc.Getter. A stored null is distinct from a missing
// property, even though both have the same zero value in the typed API.
func (j Job) GetField(key string) (any, bool) {
	if value, ok := j.typedField(key); ok {
		return value, true
	}
	return doc.Lookup(j.stored, key)
}

// Mongo lean() returns the stored object directly. JSON.stringify and BSON
// must share its property order: LPOS compares bytes. Spreading a new data
// property onto a job without one appends it even when dedupeKey exists.
func (j Job) document() bson.D {
	out := make(bson.D, 0, len(jobKeys))
	for _, e := range j.stored {
		if value, ok := j.typedField(e.Key); ok {
			e.Value = value
		}
		out = append(out, e)
	}
	for _, key := range jobKeys {
		if _, exists := doc.Lookup(j.stored, key); exists {
			continue
		}
		if value, ok := j.typedField(key); ok {
			out = append(out, bson.E{Key: key, Value: value})
		} else if j.stored == nil && (key == "id" || key == "job" || key == "requestedAt") {
			out = append(out, bson.E{Key: key, Value: ""})
		}
	}
	return out
}

// Legacy adoption and the clip worker's requeueClaim write the result of
// parseCronQueueJob via $set. That literal owns every optional property:
// the Node driver encodes undefined as null inside a Mixed update. A normal
// stream-memory retry instead spreads the lean payload, keeping omissions.
func (j Job) parsedUpdate() bson.D {
	out := make(bson.D, 0, len(jobKeys))
	for _, key := range jobKeys {
		value, _ := j.typedField(key)
		if s, ok := value.(string); ok {
			value = nullable(doc.TrimSpace(s))
		}
		out = append(out, bson.E{Key: key, Value: value})
	}
	return out
}

// JSValue implements doc.Valuer.
func (j Job) JSValue() any { return j.document() }

// MarshalBSON distinguishes a present data:{} from nil (absent). A struct
// tag with omitempty drops both because bson.D is a slice.
func (j Job) MarshalBSON() ([]byte, error) { return bson.Marshal(j.document()) }

// UnmarshalBSON deliberately skips Parse's normalization and ID generation.
func (j *Job) UnmarshalBSON(data []byte) error {
	var next Job
	if err := bson.Unmarshal(data, &next.stored); err != nil {
		return err
	}
	for i, e := range next.stored {
		if e.Value == nil {
			continue
		}
		if e.Key == "data" {
			d, ok := e.Value.(bson.D)
			if !ok {
				return fmt.Errorf("queue: expected document for data, got %T", e.Value)
			}
			next.Data = d
		} else if field := next.stringField(e.Key); field != nil {
			s, ok := e.Value.(string)
			if !ok {
				return fmt.Errorf("queue: expected string for %s, got %T", e.Key, e.Value)
			}
			*field = s
		} else {
			continue
		}
		// Keep only the zero value and position. Never resurrect stale
		// data if a caller changes a field before a retry.
		if e.Value != "" {
			next.stored[i].Value = nil
		}
	}
	*j = next
	return nil
}
