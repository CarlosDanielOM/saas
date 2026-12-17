package commandai

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"dimacron/internal/doc"
	"dimacron/internal/qdrant"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const embeddingModel = "lfm2.5-embedding-350m"

func (t *turn) embeddings(input any, kind string) [][]float64 {
	endpoint := cmp.Or(t.Env.Vars.Get("LFM2_EMBEDDINGS_URL"), "http://lfm2.5-embeddings:8080/v1/embeddings")
	timeout, _ := strconv.Atoi(t.Env.Vars.Get("LFM2_EMBEDDINGS_TIMEOUT_MS"))
	if timeout <= 0 {
		timeout = 10000
	}
	retries, err := strconv.Atoi(t.Env.Vars.Get("LFM2_EMBEDDINGS_RETRIES"))
	if err != nil {
		retries = 2
	}
	data, status := t.request("POST", endpoint, http.Header{"Content-Type": {"application/json"}}, bson.M{"model": embeddingModel, "kind": kind, "input": input}, time.Duration(timeout)*time.Millisecond, max(0, retries))
	if status < 200 || status >= 300 || doc.Truthy(data["error"]) {
		return nil
	}
	var out [][]float64
	for _, row := range doc.Array(data, "data") {
		items := doc.Array(row, "embedding")
		if len(items) != 1024 {
			return nil
		}
		vec := make([]float64, 1024)
		for i, v := range items {
			vec[i] = doc.Float(v)
		}
		out = append(out, vec)
	}
	return out
}
func (t *turn) embedding(s string) []float64 {
	if v := t.embeddings(s, "query"); len(v) > 0 {
		return v[0]
	}
	return nil
}

type candidate struct {
	payload        bson.M
	dense, keyword int
	cosine, fused  float64
}
type batch struct {
	Points []struct {
		ID      any
		Payload bson.M
		Score   float64
	}
}

var searchable = regexp.MustCompile(`[\p{L}\p{N}]`)

// Cosine thresholds apply to all matches, including keyword-only candidates.
// BM25 corpus statistics and every retrieval are scoped to this channel.
func (t *turn) hybrid(collection, query string, vec []float64, limit int, threshold float64) ([]candidate, bool) {
	if len(vec) == 0 || limit <= 0 {
		return nil, false
	}
	channel := bson.M{"key": "channel_id", "match": bson.M{"value": t.id}}
	must := []bson.M{channel}
	fields := []string{"message"}
	if collection == qdrant.ChannelMemoriesCollection {
		fields = []string{"summary", "content"}
		must = append(must, bson.M{"key": "status", "match": bson.M{"value": "confirmed"}})
	}
	filter := bson.M{"must": must}
	dense := bson.M{"query": vec, "filter": filter, "limit": limit, "score_threshold": threshold, "with_payload": true, "with_vector": false}
	searches := []bson.M{dense}
	if searchable.MatchString(query) {
		var prefetch []bson.M
		for _, field := range fields {
			kw := bson.M{"query": bson.M{"text": doc.TrimSpace(query)}, "using": field, "filter": filter, "limit": limit, "params": bson.M{"idf": bson.M{"corpus": bson.M{"must": []bson.M{channel}}}}}
			prefetch = append(prefetch, maps.Clone(kw))
			kw["with_payload"] = true
			kw["with_vector"] = false
			searches = append(searches, kw)
		}
		rerank := maps.Clone(dense)
		rerank["prefetch"] = prefetch
		rerank["limit"] = limit * len(fields)
		rerank["with_payload"] = false
		searches = append(searches, rerank)
	}
	var results []batch
	err := qdrant.New(t.Env).RequestResult(t.ctx, "POST", "/collections/"+collection+"/points/query/batch", bson.M{"searches": searches}, &results)
	if err != nil || len(results) != len(searches) {
		return nil, false
	}
	return merge(results, t.id, threshold), true
}

func merge(results []batch, id string, threshold float64) []candidate {
	byID := map[string]*candidate{}
	var order []*candidate
	for list, rows := range results {
		for i, p := range rows.Points {
			key := fmt.Sprint(p.ID)
			c := byID[key]
			if list > 0 && list == len(results)-1 {
				if c != nil && c.dense == 0 {
					c.cosine = p.Score
				}
				continue
			}
			if c == nil {
				c = &candidate{payload: p.Payload}
				byID[key] = c
				order = append(order, c)
			}
			if list == 0 {
				if c.dense == 0 {
					c.dense = i + 1
					c.cosine = p.Score
				}
			} else if c.keyword == 0 || c.keyword > i+1 {
				c.keyword = i + 1
			}
		}
	}
	var ranked []candidate
	for _, c := range order {
		if c.cosine < threshold || doc.String(c.payload, "channel_id") != id {
			continue
		}
		if c.keyword > 0 {
			c.fused += 1 / float64(60+c.keyword)
		}
		if c.dense > 0 {
			c.fused += 1 / float64(60+c.dense)
		}
		ranked = append(ranked, *c)
	}
	slices.SortStableFunc(ranked, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.fused, a.fused), cmp.Compare(b.cosine, a.cosine), cmp.Compare(doc.Float(b.payload, "timestamp"), doc.Float(a.payload, "timestamp")), cmp.Compare(doc.Float(b.payload, "updated_at"), doc.Float(a.payload, "updated_at")))
	})
	return ranked
}

func (t *turn) background() ([]string, []bson.M) {
	vector := t.embedding(t.Prompt)
	if vector == nil {
		return nil, nil
	}
	config := doc.Map(t.personality, "learningConfig")
	var chat []string
	if config["semanticChatHistoryEnabled"] != false {
		limit := t.tier(3, 6, 15)
		if config["semanticChatHistoryLimit"] != nil {
			limit = min(30, int(doc.Number(config, "semanticChatHistoryLimit")))
		}
		high, low := .75, .69
		if config["semanticChatHistoryPrimaryMinScore"] != nil {
			high = doc.Number(config, "semanticChatHistoryPrimaryMinScore")
		}
		if config["semanticChatHistoryFallbackMinScore"] != nil {
			low = doc.Number(config, "semanticChatHistoryFallbackMinScore")
		}
		matches, _ := t.hybrid(qdrant.ChatLogsCollection, t.Prompt, vector, limit*3, min(high, low))
		var rows []bson.M
		for _, threshold := range []float64{high, low} {
			seen := map[string]bool{}
			for _, m := range matches {
				text := doc.Trimmed(m.payload, "message")
				if m.cosine < threshold || seen[text] || doc.RuneCount(text) < 3 {
					continue
				}
				seen[text] = true
				rows = append(rows, m.payload)
				if len(rows) >= limit {
					break
				}
			}
			if len(rows) > 0 {
				break
			}
		}
		slices.SortStableFunc(rows, func(a, b bson.M) int { return cmp.Compare(doc.Int(a, "timestamp"), doc.Int(b, "timestamp")) })
		for _, row := range rows[max(0, len(rows)-t.tier(15, 35, 100)):] {
			chat = append(chat, quote(bson.D{{Key: "source", Value: "semantic"}, {Key: "timestamp", Value: doc.ISOTime(time.UnixMilli(doc.Int(row, "timestamp")))}, {Key: "username", Value: cmp.Or(doc.String(row, "username"), "unknown")}, {Key: "badges", Value: ""}, {Key: "message", Value: doc.Trimmed(row, "message")}}))
		}
	}
	ids, ok := t.memoryMatches(t.Prompt, vector, t.tier(2, 4, 6), false)
	if !ok || len(ids) == 0 {
		return chat, nil
	}
	memories, _ := t.validated(ids, "", "", t.tier(2, 4, 6), true)
	return chat, memories
}

func (t *turn) memoryMatches(query string, vector []float64, limit int, explicit bool) ([]bson.ObjectID, bool) {
	threshold := .45
	if explicit {
		threshold = .55
	}
	candidates, ok := t.hybrid(qdrant.ChannelMemoriesCollection, query, vector, limit*8, threshold)
	if !ok {
		return nil, false
	}
	var ids []bson.ObjectID
	for _, c := range candidates {
		if c.payload["status"] != "confirmed" || doc.Trimmed(c.payload, "content") == "" || (!explicit && c.cosine < .72 && c.keyword == 0) {
			continue
		}
		if oid, err := bson.ObjectIDFromHex(doc.String(c.payload, "memory_id")); err == nil {
			ids = append(ids, oid)
		}
		if len(ids) >= limit {
			break
		}
	}
	return ids, true
}
