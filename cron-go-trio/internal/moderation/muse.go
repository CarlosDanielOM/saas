package moderation

import (
	"context"
	"errors"
	"time"

	"dimacron/internal/doc"
	"go.mongodb.org/mongo-driver/v2/bson"
)

var (
	errInvalidGeneration = errors.New("invalid_generation")
	errUnavailable       = errors.New("generation_unavailable")
	errTimeout           = errors.New("generation_timeout")
	errPlan              = errors.New("plan_required")
)

type generation struct {
	entries []Variation
	model   string
	usage   bson.D
}

func museRequest(terms []string, channel string) bson.M {
	content, _ := doc.MarshalString(bson.M{"terms": terms})
	str := bson.M{"type": "string"}
	entry := bson.M{"type": "object", "additionalProperties": false, "required": []string{"term", "spellings"},
		"properties": bson.M{"term": str, "spellings": bson.M{"type": "array", "items": str}}}
	schema := bson.M{"type": "object", "additionalProperties": false, "required": []string{"entries"},
		"properties": bson.M{"entries": bson.M{"type": "array", "items": entry}}}
	return bson.M{"model": VariationModel, "user": channel,
		"messages":        []bson.M{{"role": "system", "content": museInstructions}, {"role": "user", "content": content}},
		"response_format": bson.M{"type": "json_schema", "json_schema": bson.M{"name": "word_variations", "strict": true, "schema": schema}},
		"reasoning":       bson.M{"effort": "low"}, "max_tokens": 4096, "provider": bson.M{"require_parameters": true}}
}

func stringsOnly(raw any) ([]string, error) {
	values := doc.Array(raw)
	if values == nil {
		return nil, errInvalidGeneration
	}
	result := make([]string, 0, len(values))
	for _, item := range values {
		s, ok := item.(string)
		if !ok {
			return nil, errInvalidGeneration
		}
		result = append(result, s)
	}
	return result, nil
}

// Preserve all reported usage fields, including nested provider breakdowns,
// with the same integer/double split as the Node BSON driver.
func usageNumbers(value any) any {
	switch v := value.(type) {
	case float64:
		return doc.NumberValue(v)
	case bson.D:
		for i := range v {
			v[i].Value = usageNumbers(v[i].Value)
		}
	case []any:
		for i := range v {
			v[i] = usageNumbers(v[i])
		}
	}
	return value
}

func parseGeneration(raw any, terms []string) (generation, error) {
	if doc.String(raw, "choices.0.finish_reason") != "stop" {
		return generation{}, errInvalidGeneration
	}
	output, err := doc.ParseObject([]byte(doc.String(raw, "choices.0.message.content")))
	entries := doc.Array(output, "entries")
	if err != nil || entries == nil || len(entries) != len(terms) {
		return generation{}, errInvalidGeneration
	}
	indexed := make(map[string][]string, len(entries))
	for _, row := range entries {
		term := doc.String(row, "term")
		if _, duplicate := indexed[term]; duplicate {
			return generation{}, errInvalidGeneration
		}
		list, err := stringsOnly(doc.Get(row, "spellings"))
		if err != nil {
			return generation{}, errInvalidGeneration
		}
		indexed[term] = list
	}
	result := generation{model: doc.String(raw, "model")}
	if result.model == "" {
		result.model = VariationModel
	}
	for _, term := range terms {
		list, ok := indexed[term]
		if !ok {
			return generation{}, errInvalidGeneration
		}
		delete(indexed, term)
		entry, err := BuildVariation(term, list)
		if err != nil {
			return generation{}, errInvalidGeneration
		}
		result.entries = append(result.entries, entry)
	}
	if validateVariations(result.entries) != nil {
		return generation{}, errInvalidGeneration
	}
	result.usage = bson.D{{Key: "model", Value: result.model}}
	for _, e := range doc.Document(raw, "usage") {
		result.usage = doc.With(result.usage, e.Key, usageNumbers(e.Value))
	}
	return result, nil
}

func (c *Client) generate(ctx context.Context, terms []string, channel string, remaining time.Duration) (generation, error) {
	if doc.TrimSpace(channel) == "" {
		return generation{}, errInvalidGeneration
	}
	raw, _, err := c.post(ctx, "v1/chat/completions", museRequest(terms, channel), min(time.Minute, remaining))
	if err != nil {
		return generation{}, err
	}
	return parseGeneration(raw, terms)
}
