package domain

import (
	"math"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/x/bsonx/bsoncore"
)

// The router applies consumer filters to journal headers in memory, instead
// of one Mongo query per consumer and page. It only answers where it is sure
// to agree with Mongo. Arrays, unusual types and unknown operators have
// subtler rules, so those questions still go to Mongo.
type verdict int8

const (
	no verdict = iota
	yes
	ask
)

type predicate func(header bsoncore.Document) verdict

type router struct {
	rules  []predicate // per definition. Nil always asks Mongo.
	fields bson.M      // projection of the journal header
}

func newRouter(defs []Definition) *router {
	r := &router{rules: make([]predicate, len(defs))}
	paths := []string{"eventKey", "topic", "expiresAt", "dispatchPending"}
	for i, d := range defs {
		filter := d.admission(nil)
		delete(filter, "_id")
		r.rules[i] = compile(filter, &paths)
	}
	// Mongo rejects a projection of both a field and something inside it.
	slices.Sort(paths)
	r.fields = bson.M{}
	for _, path := range paths {
		if !slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(path, p+".") }) {
			r.fields[path] = 1
		}
	}
	return r
}

func (r *router) route(i int, header []byte) verdict {
	if r.rules[i] == nil {
		return ask
	}
	return r.rules[i](header)
}

// compile returns nil for a filter that only Mongo can evaluate.
func compile(filter bson.M, paths *[]string) predicate {
	var parts []predicate
	var used []string
	for key, condition := range filter {
		var p predicate
		switch {
		case key == "$and" || key == "$or":
			var options []predicate
			list, ok := condition.(bson.A)
			if !ok || len(list) == 0 {
				return nil
			}
			for _, x := range list {
				branch, ok := x.(bson.M)
				if !ok {
					return nil
				}
				q := compile(branch, &used)
				if q == nil {
					return nil
				}
				options = append(options, q)
			}
			if p = every(options); key == "$or" {
				p = either(options)
			}
		case strings.HasPrefix(key, "$"):
			return nil
		default:
			used = append(used, key)
			p = compileField(strings.Split(key, "."), condition)
		}
		if p == nil {
			return nil
		}
		parts = append(parts, p)
	}
	*paths = append(*paths, used...)
	return every(parts)
}

func every(parts []predicate) predicate {
	return func(header bsoncore.Document) verdict {
		result := yes
		for _, p := range parts {
			switch p(header) {
			case no:
				return no
			case ask:
				result = ask
			}
		}
		return result
	}
}

func either(parts []predicate) predicate {
	return func(header bsoncore.Document) verdict {
		result := no
		for _, p := range parts {
			switch p(header) {
			case yes:
				return yes
			case ask:
				result = ask
			}
		}
		return result
	}
}

func compileField(path []string, condition any) predicate {
	operators, ok := condition.(bson.M)
	if !ok {
		return among(path, []any{condition}, false)
	}
	if len(operators) == 0 {
		return nil
	}
	var parts []predicate
	for op, arg := range operators {
		var p predicate
		switch op {
		case "$eq":
			p = among(path, []any{arg}, false)
		case "$in", "$nin":
			p = among(path, list(arg), op == "$nin")
		case "$exists":
			if want, ok := arg.(bool); ok {
				p = func(header bsoncore.Document) verdict {
					v, sure := lookup(header, path)
					if !sure {
						return ask
					}
					return decide((v.Type != 0) == want)
				}
			}
		}
		if p == nil {
			return nil
		}
		parts = append(parts, p)
	}
	return every(parts)
}

func list(v any) []any {
	switch x := v.(type) {
	case bson.A:
		return x
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return nil
}

func decide(b bool) verdict {
	if b {
		return yes
	}
	return no
}

// among matches a field against plain values, or against none of them.
func among(path []string, values []any, negate bool) predicate {
	if len(values) == 0 {
		return nil
	}
	for _, v := range values {
		_, isText := v.(string)
		if n, ok := number(v); !isText && !boolean(v) && (!ok || math.Abs(n) > maxSafe) {
			return nil
		}
	}
	return func(header bsoncore.Document) verdict {
		v, sure := lookup(header, path)
		if !sure {
			return ask
		}
		switch v.Type {
		case 0, bsoncore.TypeNull, bsoncore.TypeString, bsoncore.TypeBoolean, bsoncore.TypeInt32, bsoncore.TypeInt64,
			bsoncore.TypeDouble, bsoncore.TypeDateTime, bsoncore.TypeObjectID, bsoncore.TypeEmbeddedDocument:
		default:
			return ask
		}
		return decide(slices.ContainsFunc(values, func(want any) bool { return equalScalar(v, want) }) != negate)
	}
}

func equalScalar(v bsoncore.Value, want any) bool {
	switch x := want.(type) {
	case string:
		s, ok := v.StringValueOK()
		return ok && s == x
	case bool:
		b, ok := v.BooleanOK()
		return ok && b == x
	}
	if v.Type != bsoncore.TypeInt32 && v.Type != bsoncore.TypeInt64 && v.Type != bsoncore.TypeDouble {
		return false
	}
	got, err := decodeValue(v)
	a, ok := number(got)
	b, _ := number(want)
	return err == nil && ok && a == b
}

// lookup follows a dotted path through plain documents. It isn't sure once
// the path crosses an array, where Mongo looks inside every element. A field
// that is itself an array is returned as such.
func lookup(header bsoncore.Document, path []string) (v bsoncore.Value, sure bool) {
	for i, key := range path {
		found, err := header.LookupErr(key)
		if err != nil {
			return bsoncore.Value{}, true
		}
		if i == len(path)-1 {
			return found, true
		}
		switch found.Type {
		case bsoncore.TypeEmbeddedDocument:
			header = found.Data
		case bsoncore.TypeArray:
			return found, false
		default:
			return bsoncore.Value{}, true
		}
	}
	return bsoncore.Value{}, false
}
