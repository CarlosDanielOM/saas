package commandai

import (
	"cmp"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/qdrant"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func clean(s string, n int) string {
	text := strings.NewReplacer("<", "", ">", "").Replace(s)
	return doc.LimitRunes(strings.Join(strings.FieldsFunc(text, doc.IsJSSpace), " "), n)
}

func violation(policy bson.M, kind, risk, scope string) string {
	if risk != "low" && policy["allowSensitiveMemories"] != true {
		return "Sensitive memories are disabled for this channel"
	}
	if kind == "running_joke" && policy["allowRunningJokes"] == false {
		return "Running joke memories are disabled for this channel"
	}
	if (kind == "known_user_fact" || scope == "user") && policy["allowUserPreferenceMemories"] == false {
		return "User memories are disabled for this channel"
	}
	return ""
}

func (t *turn) recall(args bson.M) bson.M {
	query := doc.LimitRunes(doc.Trimmed(args, "query"), 300)
	username := doc.LimitRunes(strings.TrimPrefix(doc.Trimmed(args, "username"), "@"), 40)
	if args["mode"] == "overview" {
		query = ""
	}
	limit := t.tier(3, 5, 8)
	var ids []bson.ObjectID
	if username == "" && query != "" {
		var ok bool
		ids, ok = t.memoryMatches(query, t.embedding(query), limit*5, true)
		if !ok {
			return failure("Memory search failed")
		}
		if ids == nil {
			ids = []bson.ObjectID{}
		}
	}
	rows, err := t.validated(ids, username, query, limit, false)
	if err != nil {
		return failure("Memory search failed")
	}
	memories := []bson.M{}
	for _, row := range rows {
		info := bson.M{"type": row["type"], "summary": clean(doc.String(row, "summary"), 180), "content": clean(doc.String(row, "content"), 400)}
		if name := doc.String(row, "subject.username"); doc.String(row, "subject.scope") == "user" && name != "" {
			info["subjectUsername"] = clean(name, 40)
		}
		memories = append(memories, info)
	}
	result := bson.M{"memories": memories}
	if len(memories) == 0 {
		result["note"] = "No matching confirmed memories in this channel."
	}
	return success(result)
}

var recallTerms = regexp.MustCompile(`[\p{L}\p{N}_]{4,}`)
var suffix = regexp.MustCompile(`(?:ing|ed|es|s)$`)

func rank(row bson.M, query, user string) float64 {
	score := max(0, min(1, doc.Float(row, "confidence")))
	text := ast.Lower(doc.String(row, "summary") + " " + doc.String(row, "content"))
	for _, term := range recallTerms.FindAllString(ast.Lower(query), -1) {
		if term == ast.Lower(user) {
			continue
		}
		term = suffix.ReplaceAllString(term, "")
		if doc.RuneCount(term) >= 3 && strings.Contains(text, term) {
			score += 10
		}
	}
	return score
}

func (t *turn) settings(db *mongo.Database) (bson.M, error) {
	var p bson.M
	err := db.Collection("channelaipersonalities").FindOne(t.ctx, bson.M{"channelID": t.id}, options.FindOne().SetProjection(bson.M{"learningConfig": 1, "memoryPolicy": 1})).Decode(&p)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return p, err
}

// Search hits never supply the memory text. Recheck ownership, confirmation,
// expiry and channel policy against the authoritative Mongo document.
func (t *turn) validated(ids []bson.ObjectID, user, query string, limit int, background bool) ([]bson.M, error) {
	if ids != nil && len(ids) == 0 {
		return nil, nil
	}
	db, err := t.Env.Mongo.Database(t.ctx, "AI memory")
	if err != nil {
		return nil, err
	}
	p := t.personality
	if !background {
		p, err = t.settings(db)
		if err != nil {
			return nil, err
		}
	}
	policy := doc.Map(p, "memoryPolicy")
	now := t.Env.Clock.Now()
	filter := bson.M{"channelID": t.id, "status": "confirmed", "$or": bson.A{bson.M{"expiresAt": nil}, bson.M{"expiresAt": bson.M{"$gt": now}}}}
	if policy["allowSensitiveMemories"] != true {
		filter["risk"] = "low"
	}
	opts := options.Find().SetSort(bson.D{{Key: "updatedAt", Value: -1}}).SetLimit(100)
	if user != "" {
		escaped := regexp.QuoteMeta(user)
		mention := bson.Regex{Pattern: "(^|[^a-zA-Z0-9_])" + escaped + "($|[^a-zA-Z0-9_])", Options: "i"}
		filter["$and"] = bson.A{bson.M{"$or": bson.A{bson.M{"subject.username": bson.Regex{Pattern: "^" + escaped + "$", Options: "i"}}, bson.M{"content": mention}, bson.M{"summary": mention}}}}
		opts.SetLimit(120)
	} else if ids != nil {
		filter["_id"] = bson.M{"$in": ids}
	}
	coll := db.Collection("channelaimemories")
	cursor, err := coll.Find(t.ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	var rows []bson.M
	if err = cursor.All(t.ctx, &rows); err != nil {
		return nil, err
	}
	if ids != nil {
		slices.SortStableFunc(rows, func(a, b bson.M) int {
			x, _ := a["_id"].(bson.ObjectID)
			y, _ := b["_id"].(bson.ObjectID)
			return cmp.Compare(slices.Index(ids, x), slices.Index(ids, y))
		})
	} else if user != "" && query != "" {
		slices.SortStableFunc(rows, func(a, b bson.M) int { return cmp.Compare(rank(b, query, user), rank(a, query, user)) })
	}
	var selected []bson.M
	var used []any
	for _, row := range rows {
		if row["channelID"] != t.id || row["status"] != "confirmed" || violation(policy, doc.String(row, "type"), doc.String(row, "risk"), doc.String(row, "subject.scope")) != "" {
			continue
		}
		if expiry := doc.Time(row, "expiresAt"); !expiry.IsZero() && !expiry.After(now) {
			continue
		}
		used = append(used, row["_id"])
		selected = append(selected, row)
		if len(selected) == limit {
			break
		}
	}
	if background && len(used) > 0 {
		_, _ = coll.UpdateMany(t.ctx, bson.M{"channelID": t.id, "_id": bson.M{"$in": used}}, bson.M{"$inc": bson.M{"useCount": 1}, "$set": bson.M{"lastUsedAt": now, "updatedAt": now}})
	}
	return selected, nil
}

func memoryFailure(msg string) bson.M {
	return bson.M{"success": false, "confirmed": false, "pending": false, "message": "Failed to save memory", "error": msg}
}
func memoryResult(id string, confirmed bool) bson.M {
	msg := "Memory under pending review 📝"
	if confirmed {
		msg = "Memory Saved successfully ✅"
	}
	return bson.M{"success": true, "confirmed": confirmed, "pending": !confirmed, "message": msg, "memoryId": id}
}

func pointID(channel string, id bson.ObjectID, at time.Time) any {
	hash := md5.Sum([]byte(fmt.Sprintf("%s:%s:%d", channel, id.Hex(), at.Unix())))
	return doc.NumberValue(float64(binary.BigEndian.Uint32(hash[:4])))
}

func (t *turn) clearPoint(pid any, id bson.ObjectID) bool {
	client := qdrant.New(t.Env)
	points, err := client.Retrieve(t.ctx, qdrant.ChannelMemoriesCollection, qdrant.RetrieveRequest{IDs: []any{pid}, WithPayload: true, WithVector: false})
	if err != nil {
		return false
	}
	if len(points) == 0 {
		return true
	}
	p := points[0].Payload
	if doc.String(p, "memory_id") != id.Hex() || doc.String(p, "channel_id") != t.id {
		return false
	}
	return client.Delete(t.ctx, qdrant.ChannelMemoriesCollection, qdrant.DeleteRequest{Points: []any{pid}}, true) == nil
}

func (t *turn) create(args bson.M) bson.M {
	kind, risk := doc.String(args, "type"), cmp.Or(doc.String(args, "risk"), "low")
	if kind == "known_user_fact" || doc.Trimmed(args, "username") != "" {
		result := memoryFailure("A stable Twitch user identity is required for user-scoped memories")
		result["message"] = "Memory requires a verified current-user identity"
		return result
	}
	content := doc.Trimmed(args, "content")
	if content == "" || t.id == "" {
		return memoryFailure("channelID and content are required")
	}
	failed := memoryFailure("Unable to save memory")
	if !slices.Contains([]string{"boundary", "preference", "channel_lore", "running_joke"}, kind) || !slices.Contains([]string{"low", "medium", "high"}, risk) {
		return failed
	}
	db, err := t.Env.Mongo.Database(t.ctx, "create_memory")
	if err != nil {
		return failed
	}
	p, err := t.settings(db)
	if err != nil {
		return failed
	}
	cfg := doc.Map(p, "learningConfig")
	if cfg["enabled"] == false {
		return memoryResult("", false)
	}
	if msg := violation(doc.Map(p, "memoryPolicy"), kind, risk, "channel"); msg != "" {
		return memoryFailure(msg)
	}
	confidence := .72
	if cfg["createMinConfidence"] != nil {
		confidence = max(0, min(1, doc.Float(cfg, "createMinConfidence")))
	}
	summary := cmp.Or(doc.Trimmed(args, "summary"), content)
	if doc.RuneCount(summary) > 180 {
		summary = doc.LimitRunes(summary, 177) + "..."
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(t.id+"|"+kind+"|channel||"+ast.Lower(summary))))
	filter := bson.M{"channelID": t.id, "fingerprint": fingerprint}
	coll := db.Collection("channelaimemories")
	var old bson.M
	err = coll.FindOne(t.ctx, filter).Decode(&old)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return failed
	}
	now := t.Env.Clock.Now()
	id := bson.NewObjectID()
	pid := pointID(t.id, id, now)
	evidence := bson.M{"source": "chat", "username": t.Username, "userID": "", "message": content, "messageId": "", "timestamp": doc.NumberValue(float64(now.Unix()))}
	if old != nil {
		var ok bool
		id, ok = old["_id"].(bson.ObjectID)
		if !ok {
			return failed
		}
		if old["status"] == "confirmed" {
			return memoryResult(id.Hex(), true)
		}
		pid = old["qdrantPointID"]
		if pid == nil {
			created := doc.Time(old, "createdAt")
			if created.IsZero() {
				created = id.Timestamp()
			}
			pid = pointID(t.id, id, created)
		}
		if !t.clearPoint(pid, id) {
			return memoryFailure("Failed to remove memory from Qdrant")
		}
		confidence = max(confidence, doc.Float(old, "confidence"))
	} else {
		limit := int64(250)
		if cfg["maxPendingMemories"] != nil {
			limit = doc.Int(cfg, "maxPendingMemories")
		}
		if limit > 0 {
			n, err := coll.CountDocuments(t.ctx, bson.M{"channelID": t.id, "status": "pending_review"})
			if err != nil {
				return failed
			}
			if n >= limit {
				return memoryFailure("Pending memory limit reached for this channel")
			}
		}
	}
	fields := bson.M{"channelID": t.id, "type": kind, "risk": risk, "confidence": doc.NumberValue(confidence), "subject": bson.M{"scope": "channel", "username": "", "userID": ""}, "content": content, "summary": summary, "fingerprint": fingerprint, "status": "pending_review", "reviewReason": "manual_status_set", "updatedAt": now, "qdrantPointID": pid}
	if old != nil {
		filter["_id"] = id
		filter["status"] = bson.M{"$ne": "confirmed"}
		res, err := coll.UpdateOne(t.ctx, filter, bson.M{"$set": fields, "$push": bson.M{"sourceEvidence": bson.M{"$each": bson.A{evidence}, "$slice": -25}}})
		if err != nil || res.MatchedCount == 0 {
			return failed
		}
	} else {
		fields["_id"] = id
		fields["createdAt"] = now
		fields["channel"] = cmp.Or(t.Account.Name, "Unknown")
		fields["sourceEvidence"] = bson.A{evidence}
		fields["createdBy"] = bson.M{"source": "chat", "username": t.Username, "userID": ""}
		fields["useCount"] = 0
		fields["__v"] = 0
		if _, err = coll.InsertOne(t.ctx, fields); err != nil {
			return failed
		}
	}
	return memoryResult(id.Hex(), false)
}
