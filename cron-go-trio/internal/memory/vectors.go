package memory

import (
	"context"
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"dimacron/internal/doc"
	"dimacron/internal/qdrant"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type vectorStore interface {
	windowReader
	Retrieve(context.Context, string, qdrant.RetrieveRequest) ([]qdrant.Point, error)
	Upsert(context.Context, string, []qdrant.Point, bool) error
	Delete(context.Context, string, qdrant.DeleteRequest, bool) error
}

func memoryTime(m bson.M, k string) int64 {
	if t := doc.Time(m, k); !t.IsZero() {
		return t.Unix()
	}
	return m["_id"].(bson.ObjectID).Timestamp().Unix()
}

// Existing numeric IDs survive edits. Legacy rows derive the same 32-bit
// MD5 prefix as the TypeScript writer, even if createdAt is absent.
func pointID(m bson.M) any {
	n := doc.Number(m, "qdrantPointID")
	if m["qdrantPointID"] != nil && n >= 0 && math.Trunc(n) == n {
		return doc.NumberValue(n)
	}
	hash := md5.Sum([]byte(fmt.Sprintf("%s:%s:%d", doc.String(m, "channelID"), m["_id"].(bson.ObjectID).Hex(), memoryTime(m, "createdAt"))))
	return doc.NumberValue(float64(binary.BigEndian.Uint32(hash[:4])))
}

func (c *Client) syncPoint(ctx context.Context, in Input, m bson.M, remove bool) error {
	id := m["_id"].(bson.ObjectID).Hex()
	pid := pointID(m)
	points, err := c.vectors.Retrieve(ctx, qdrant.ChannelMemoriesCollection, qdrant.RetrieveRequest{IDs: []any{pid}, WithPayload: true, WithVector: false})
	if err != nil {
		return err
	}
	if len(points) > 0 {
		p := points[0].Payload
		if doc.String(p, "memory_id") != id || doc.String(p, "channel_id") != in.ChannelID {
			return errors.New("Qdrant point ID collision detected")
		}
	}
	if remove || doc.String(m, "status") != "confirmed" {
		if len(points) == 0 {
			return nil
		}
		if err := in.check(ctx); err != nil {
			return err
		}
		return c.vectors.Delete(ctx, qdrant.ChannelMemoriesCollection, qdrant.DeleteRequest{Points: []any{pid}}, true)
	}
	text := doc.TrimSpace(doc.Trimmed(m, "summary") + "\n" + doc.Trimmed(m, "content"))
	if text == "" {
		return errors.New("Memory content is empty")
	}
	embedding, err := c.embed(ctx, in, text)
	if err != nil {
		return err
	}
	point := qdrant.Point{ID: pid, Vector: embedding, Payload: map[string]any{
		"memory_id": id, "channel_id": in.ChannelID, "memory_type": m["type"], "status": m["status"], "risk": m["risk"], "confidence": m["confidence"],
		"subject_scope": doc.String(m, "subject.scope"), "subject_username": doc.String(m, "subject.username"), "subject_user_id": doc.String(m, "subject.userID"),
		"content": m["content"], "summary": m["summary"], "created_at": memoryTime(m, "createdAt"), "updated_at": memoryTime(m, "updatedAt"),
	}}
	if err := in.check(ctx); err != nil {
		return err
	}
	return c.vectors.Upsert(ctx, qdrant.ChannelMemoriesCollection, []qdrant.Point{point}, true)
}
