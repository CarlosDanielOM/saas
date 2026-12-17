package moderation

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestUnicodeBlacklistAndVariations(t *testing.T) {
	if key := VariationKey("ch", "  CAFE\u0301\u3000🌺  "); key != "706987a5a12df6d81cf3479712df4be7ca29543f7568b5982b263ca4e7533e48" {
		t.Fatal(key)
	}
	matches, err := FindBlacklistMatches("🎉 CAFÉ scam", []string{"cafe"}, nil)
	if err != nil || len(matches) != 1 || matches[0] != (Match{"literal", "CAFÉ", 2, 6}) {
		t.Fatal(matches, err)
	}
	entry, err := BuildVariation("rinn", []string{"rin", "r1n"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := VariationPattern([]Variation{entry}, true, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	matches, err = FindBlacklistMatches("🎉 R ¡ N N!", nil, []Pattern{p})
	if err != nil || len(matches) != 1 || matches[0].Text != "R ¡ N N" || matches[0].Start != 2 || matches[0].End != 9 {
		t.Fatal(matches, err)
	}
	for _, text := range []string{"árinn", "水Rinn", "rinn7", "classic", "r | next", "rinn𐐀"} {
		if found, err := FindBlacklistMatches(text, []string{"ass"}, []Pattern{p}); err != nil || len(found) > 0 {
			t.Fatal(text, found, err)
		}
	}
	punctuation, err := BuildVariation("a.b", []string{"a.*"})
	if err != nil {
		t.Fatal(err)
	}
	if found, err := FindBlacklistMatches("axb anything", nil, []Pattern{punctuation.Pattern}); err != nil || len(found) > 0 {
		t.Fatal(found, err)
	}
	if _, err = VariationPattern([]Variation{entry}, false, true, map[string]string{"rinn": "(?=rinn)rinn"}); err == nil {
		t.Fatal("lookahead accepted")
	}
}

func TestMuseRejectsMalformedResults(t *testing.T) {
	for _, content := range []string{
		"broken", `{"entries":[]}`, `{"entries":[{"term":"foo","spellings":[]},{"term":"foo","spellings":[]}]}`,
		`{"entries":[{"term":"foo","spellings":["unrelated"]},{"term":"xy","spellings":[]}]}`,
		`{"entries":[{"term":"foo","spellings":[23]},{"term":"xy","spellings":[]}]}`,
		`{"entries":[{"term":"foo","spellings":[]},{"term":"xy","spellings":["xz"]}]}`,
		`{"entries":[{"term":"foo","spellings":null},{"term":"xy","spellings":[]}]}`,
		`{"entries":[{"term":"foo","spellings":[]},{"term":"other","spellings":[]}]}`,
	} {
		raw := bson.M{"choices": bson.A{bson.M{"finish_reason": "stop", "message": bson.M{"content": content}}}}
		if _, err := parseGeneration(raw, []string{"foo", "xy"}); !errors.Is(err, errInvalidGeneration) {
			t.Fatalf("accepted %q", content)
		}
	}
	if _, err := BuildVariation("foo", make([]string, 9)); err == nil {
		t.Error("too many spellings")
	}
}

func TestMuseRequestAndUsage(t *testing.T) {
	c := testClient(nil, func(r *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(r.Body)
		req, err := doc.ParseObject(data)
		if err != nil || r.URL.Path != "/api/v1/chat/completions" || doc.String(req, "model") != VariationModel || doc.String(req, "user") != "ch" || !doc.Bool(req, "response_format.json_schema.strict") || doc.String(req, "messages.1.content") != `{"terms":["foo","xy"]}` {
			t.Fatalf("%v %v", req, err)
		}
		if d, ok := r.Context().Deadline(); !ok || time.Until(d) > time.Minute {
			t.Fatal("missing generation limit")
		}
		return response(200, `{"choices":[{"finish_reason":"stop","message":{"content":"{\"entries\":[{\"term\":\"xy\",\"spellings\":[]},{\"term\":\"foo\",\"spellings\":[\"fo\"]}]}"}}],"usage":{"cost":0.001,"prompt_tokens":12}}`), nil
	})
	g, err := c.generate(t.Context(), []string{"foo", "xy"}, "ch", 3*time.Minute)
	if err != nil || len(g.entries) != 2 || g.entries[0].Term != "foo" || doc.Get(g.usage, "prompt_tokens") != int32(12) || doc.Float(g.usage, "cost") != .001 {
		t.Fatal(g, err)
	}
	data, err := bson.Marshal(g.entries[0])
	if err != nil {
		t.Fatal(err)
	}
	var row bson.D
	if err = bson.Unmarshal(data, &row); err != nil || !doc.Bool(row, "pattern.ignoreCase") || doc.String(row, "pattern.boundary") != "whole_word" || doc.Get(row, "allowSpaces") != nil || doc.Get(row, "symbolVersion") != nil {
		t.Fatal(row, err)
	}
	c.env.HTTP = fakeHTTP(func(*http.Request) (*http.Response, error) { return response(503, ""), nil })
	_, err = c.generate(t.Context(), []string{"foo"}, "ch", time.Second)
	if generationCode(err) != "generation_unavailable" {
		t.Fatal(err)
	}
}

func TestReplayGeneratesOnlyUncachedBatches(t *testing.T) {
	terms := []string{"seed"}
	for i := range 23 {
		terms = append(terms, fmt.Sprintf("word%d", i))
	}
	saved := map[string]any{"seed": bson.M{"term": "seed", "legacy": true}}
	var calls []int
	batch := func(group []string) ([]Variation, error) {
		calls = append(calls, len(group))
		if len(calls) == 2 {
			return nil, errUnavailable
		}
		var generated []Variation
		for _, term := range group {
			entry, err := BuildVariation(term, nil)
			if err != nil {
				t.Fatal(err)
			}
			generated = append(generated, entry)
		}
		return generated, nil
	}
	if _, err := fillVariations(terms, saved, batch); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	entries, err := fillVariations(terms, saved, batch)
	if err != nil || !slices.Equal(calls, []int{20, 3, 3}) || !doc.Bool(entries[0], "legacy") || entries[23].(Variation).Term != "word22" {
		t.Fatal(calls, entries, err)
	}
}
