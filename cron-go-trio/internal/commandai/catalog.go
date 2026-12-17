package commandai

import (
	"cmp"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

//go:embed ast-catalog.json
var catalogJSON []byte

type entry struct {
	doc        bson.M
	name, text string
	keywords   []*regexp.Regexp
}
type index struct {
	entries []entry
	names   map[string]bson.M
	key     string
}

var catalog = sync.OnceValue(func() index {
	var raw struct{ Entries []bson.M }
	if err := json.Unmarshal(catalogJSON, &raw); err != nil {
		panic(err)
	}
	cat := index{names: map[string]bson.M{}}
	var texts []string
	for _, row := range raw.Entries {
		e := entry{doc: row, name: doc.String(row, "name")}
		cat.names[e.name] = row
		parts := []string{e.name}
		var aliases, keys []string
		for _, v := range doc.Array(row, "aliases") {
			aliases = append(aliases, doc.String(v))
			cat.names[doc.String(v)] = row
		}
		for _, v := range doc.Array(row, "legacyAliases") {
			cat.names[doc.String(v)] = row
		}
		if len(aliases) > 0 {
			parts = append(parts, "Also known as: "+strings.Join(aliases, ", "))
		}
		parts = append(parts, doc.String(row, "description"), "Syntax: "+doc.String(row, "syntax"))
		for _, v := range doc.Array(row, "keywords") {
			key := doc.String(v)
			if key == "" {
				continue
			}
			keys = append(keys, key)
			e.keywords = append(e.keywords, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(key)+`\b`))
		}
		if len(keys) > 0 {
			parts = append(parts, "Keywords: "+strings.Join(keys, ", "))
		}
		e.text = strings.Join(parts, ". ")
		cat.entries = append(cat.entries, e)
		texts = append(texts, e.text)
	}
	wire, _ := doc.Marshal([]any{embeddingModel, 1024, texts})
	cat.key = "ast_catalog:vectors:v1:" + fmt.Sprintf("%x", sha256.Sum256(wire))[:24]
	return cat
})

func lookup(query string) bson.M {
	query = strings.ToLower(doc.TrimSpace(query))
	if strings.HasPrefix(query, "$(") && strings.HasSuffix(query, ")") {
		query = query[2 : len(query)-1]
	}
	if fields := strings.Fields(query); len(fields) > 0 {
		return catalog().names[fields[0]]
	}
	return nil
}

func (t *turn) catalogVectors(cat index) []byte {
	if t.cache == nil {
		return nil
	}
	if cached, err := t.cache.Get(t.ctx, cat.key).Result(); err == nil {
		if b, err := base64.StdEncoding.DecodeString(cached); err == nil && len(b) == len(cat.entries)*4096 {
			return b
		}
	}
	var buf []byte
	for batch := range slices.Chunk(cat.entries, 32) {
		var texts []string
		for _, e := range batch {
			texts = append(texts, e.text)
		}
		vectors := t.embeddings(texts, "document")
		if len(vectors) != len(batch) {
			return nil
		}
		for _, vec := range vectors {
			for _, f := range vec {
				buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(float32(f)))
			}
		}
	}
	t.cache.Set(t.ctx, cat.key, base64.StdEncoding.EncodeToString(buf), 30*24*time.Hour)
	return buf
}

func (t *turn) docs(args bson.M) bson.M {
	raw := doc.Trimmed(args, "query")
	if raw == "" {
		return failure("query is required")
	}
	query := strings.ToLower(raw)
	limit := 3
	if args["limit"] != nil {
		limit = max(1, min(10, int(doc.Number(args, "limit"))))
	}
	surface := "action"
	if args["surface"] == "authoring" {
		surface = "authoring"
	}
	allowed := func(row bson.M) bool {
		return row != nil && slices.Contains(doc.Array(row, "surfaces"), any(surface)) && doc.Int(row, "minUserLevel") <= int64(max(1, min(10, t.Level)))
	}
	if row := lookup(query); allowed(row) {
		return bson.M{"success": true, "matches": []bson.M{row}, "vectorSearchUsed": false}
	}
	cat := catalog()
	vectors := t.catalogVectors(cat)
	var embedding []float64
	if vectors != nil {
		embedding = t.embedding(raw)
	}
	type match struct {
		entry
		score float64
	}
	var matches []match
	for i, e := range cat.entries {
		if !allowed(e.doc) {
			continue
		}
		score := 0.
		if query == e.name || slices.Contains(doc.Array(e.doc, "aliases"), any(query)) {
			score += 100
		}
		if doc.RuneCount(query) >= 4 && strings.Contains(query, e.name) {
			score += 10
		}
		hits := 0
		for _, re := range e.keywords {
			if re.MatchString(query) {
				hits++
			}
		}
		score += float64(min(4, hits) * 2)
		for j, n := range embedding {
			score += float64(float32(n)) * float64(math.Float32frombits(binary.LittleEndian.Uint32(vectors[i*4096+j*4:])))
		}
		if score > 0 {
			matches = append(matches, match{e, score})
		}
	}
	slices.SortFunc(matches, func(a, b match) int { return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(a.name, b.name)) })
	out := []bson.M{}
	for _, m := range matches[:min(limit, len(matches))] {
		out = append(out, m.doc)
	}
	return bson.M{"success": true, "matches": out, "vectorSearchUsed": embedding != nil}
}
