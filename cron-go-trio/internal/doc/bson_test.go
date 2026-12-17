package doc

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestBSONContainersAreNotTheirBackingSlices(t *testing.T) {
	ordered := bson.D{{Key: "z", Value: "🎬"}, {Key: "a", Value: nil}}
	encoded, err := bson.Marshal(bson.D{
		{Key: "object", Value: ordered},
		{Key: "array", Value: bson.A{ordered, "漢"}},
		{Key: "empty", Value: bson.D{}},
		{Key: "null", Value: nil},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := bson.Raw(encoded)
	object, array := raw.Lookup("object"), raw.Lookup("array")
	for _, v := range []any{ordered, object, object.Document(), Get(raw, "object")} {
		if Array(v) != nil || Get(v, "0") != nil || Map(v)["z"] != "🎬" {
			t.Errorf("mistyped document %T", v)
		}
		if d := Document(v); len(d) != 2 || d[0].Key != "z" || d[1].Key != "a" {
			t.Errorf("document order %T = %v", v, d)
		}
		if val, ok := Lookup(v, "a"); !ok || val != nil {
			t.Errorf("lost explicit null in %T", v)
		}
	}
	for _, v := range []any{array, array.Array(), Get(raw, "array")} {
		if Map(v) != nil || Document(v) != nil || len(Array(v)) != 2 || String(v, "0.z") != "🎬" || String(v, "1") != "漢" {
			t.Errorf("mistyped array %T", v)
		}
	}
	if Document(raw, "empty") == nil || Array(raw, "empty") != nil || String(&raw, "object.z") != "🎬" {
		t.Fatal("empty or nested raw document lost")
	}
	if val, ok := Lookup(raw, "null"); val != nil || !ok {
		t.Fatal("raw null must be present")
	}
	if _, ok := Lookup(raw, "absent"); ok {
		t.Fatal("missing raw field reported present")
	}
	for _, v := range []any{bson.Raw{1}, bson.RawArray{1}, bson.ObjectID{}, raw.Lookup("null")} {
		if Array(v) != nil || Map(v) != nil || Document(v) != nil {
			t.Errorf("%T is not a valid container", v)
		}
	}
}
