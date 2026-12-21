package domain

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Wherever the router gives an answer, Mongo must give the same one.
func TestRouterAgreesWithMongo(t *testing.T) {
	in := func(types ...string) bson.M { return bson.M{"$in": types} }
	filters := []bson.M{
		nil,
		{"source": "a", "type": in("x", "y")},
		{"source": in("a", "b"), "channelID": bson.M{"$exists": true}, "type": bson.M{"$nin": []string{"x"}}},
		{"channelID": bson.M{"$exists": false}},
		{"metadata.durable": true, "$or": bson.A{bson.M{"type": in("x")}, bson.M{"type": "y", "payload.event.kind": in("k", "m")}}},
		{"payload.productId": in("p"), "$and": bson.A{bson.M{"source": "a"}, bson.M{"type": bson.M{"$eq": "x"}}}},
		{"payload.event": "k", "payload.event.kind": bson.M{"$nin": bson.A{"k", 1}}},
		{"payload.count": 1}, {"payload.count": bson.M{"$in": bson.A{int64(1), 2.5, false}}},
	}
	undecidable := []bson.M{{"source": bson.M{"$regex": "^a"}}, {"payload.count": bson.M{"$gt": 1}}, {"source": nil}, {"payload": bson.M{"event": "k"}},
		{"type": in()}, {"type": bson.M{}}, {"$nor": bson.A{bson.M{"source": "a"}}}, {"$or": bson.A{}}, {"$and": bson.A{bson.M{"source": bson.M{"$ne": "a"}}}}, {"payload.count": 1e300}}
	values := map[string][]any{
		"topic": {"domain", "channel", 1}, "schemaVersion": {int32(1), int64(1), 1.0, int32(2), "1"},
		"source": {"a", "b", nil, bson.Symbol("a"), bson.A{"a", "z"}, absent{}}, "type": {"x", "y", "z", absent{}, bson.A{"x"}, int32(3)},
		"channelID": {"42", nil, absent{}, bson.A{}}, "metadata": {bson.M{"durable": true}, bson.M{"durable": false}, bson.M{"durable": int32(1)}, bson.M{}, "text", absent{}, bson.A{bson.M{"durable": true}}},
		"payload": {bson.M{"productId": "p", "count": int32(1)}, bson.M{"event": bson.M{"kind": "k"}, "count": 2.5}, bson.M{"event": "k", "count": bson.A{int32(1)}},
			bson.M{"event": bson.A{bson.M{"kind": "k"}, bson.M{"kind": "q"}}, "count": int64(1<<53 + 1)}, bson.M{"event": bson.M{"kind": nil}, "count": false}, absent{}},
	}
	var defs []Definition
	for _, f := range filters {
		defs = append(defs, Definition{ID: "x", Topic: "domain", Filter: f})
	}
	r := newRouter(defs)
	answers := map[verdict]int{}
	var visit func(keys []string, d bson.M)
	visit = func(keys []string, d bson.M) {
		if len(keys) > 0 {
			for _, v := range values[keys[0]] {
				next := bson.M{}
				for k, x := range d {
					next[k] = x
				}
				if v != any(absent{}) {
					next[keys[0]] = v
				}
				visit(keys[1:], next)
			}
			return
		}
		d["_id"] = bson.NewObjectID()
		full := normal(d)
		// The router only sees the projected header.
		header, err := bson.Marshal(projectDocument(t, full, r.fields))
		if err != nil {
			t.Fatal(err)
		}
		for i, def := range defs {
			filter := def.admission(nil)
			delete(filter, "_id")
			got := r.route(i, header)
			answers[got]++
			if want := decide(matchDocument(full, normal(filter))); got != ask && got != want {
				t.Fatalf("filter %v on %v: %d", def.Filter, full, got)
			}
		}
	}
	// Vary the fields in groups: all at once would be millions of documents.
	for _, keys := range [][]string{{"topic", "schemaVersion", "source", "type"}, {"source", "type", "channelID", "metadata"}, {"source", "type", "metadata", "payload"}} {
		visit(keys, bson.M{"topic": "domain", "schemaVersion": 1})
	}
	if answers[yes] < 500 || answers[no] < 500 || answers[ask] < 100 || answers[ask] > answers[yes]+answers[no] {
		t.Fatal("unbalanced cases", answers)
	}
	for _, f := range undecidable {
		if got := newRouter([]Definition{{ID: "x", Topic: "domain", Filter: f}}).route(0, nil); got != ask {
			t.Errorf("%v decided as %d", f, got)
		}
	}
}
