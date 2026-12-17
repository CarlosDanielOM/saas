package doc

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

type sharedStringer string

func (s sharedStringer) String() string { return string(s) }

func TestSharedIDHelpers(t *testing.T) {
	objectID, err := bson.ObjectIDFromHex("507f1f77bcf86cd799439011")
	if err != nil {
		t.Fatalf("ObjectIDFromHex: %v", err)
	}
	if got := IDString(objectID); got != "507f1f77bcf86cd799439011" {
		t.Fatalf("IDString(ObjectID) = %q", got)
	}
	if got := IDString(&objectID); got != "507f1f77bcf86cd799439011" {
		t.Fatalf("IDString(*ObjectID) = %q", got)
	}
	if got := IDString(sharedStringer("text")); got != "text" {
		t.Fatalf("IDString(Stringer) = %q", got)
	}
	if got := IDString(nil); got != "" {
		t.Fatalf("IDString(nil) = %q", got)
	}
	if got := IDString(42); got != "42" {
		t.Fatalf("IDString(int) = %q", got)
	}
	var nilObjectID *bson.ObjectID
	if IDString(nilObjectID) != "" {
		t.Fatal("IDString(nil *ObjectID) must be empty")
	}

	if got := ObjectIDHex(objectID); got != "507f1f77bcf86cd799439011" {
		t.Fatalf("ObjectIDHex(ObjectID) = %q", got)
	}
	if got := ObjectIDHex("abc"); got != "abc" {
		t.Fatalf("ObjectIDHex(string) = %q", got)
	}
	if got := ObjectIDHex(nil); got != "" {
		t.Fatalf("ObjectIDHex(nil) = %q", got)
	}
	if got := ObjectIDHex(42); got != "" {
		t.Fatalf("ObjectIDHex(int) = %q", got)
	}
	if value, ok := ObjectIDValue(objectID); !ok || value != objectID {
		t.Fatalf("ObjectIDValue(ObjectID) = %v, %v", value, ok)
	}
	if value, ok := ObjectIDValue(&objectID); !ok || value != objectID {
		t.Fatalf("ObjectIDValue(*ObjectID) = %v, %v", value, ok)
	}
	if _, ok := ObjectIDValue(nilObjectID); ok {
		t.Fatal("ObjectIDValue(nil *ObjectID) must fail")
	}
	if _, ok := ObjectIDValue("abc"); ok {
		t.Fatal("ObjectIDValue(string) must fail")
	}
	if value, ok := ObjectIDFromValue("507f1f77bcf86cd799439011"); !ok || value != objectID {
		t.Fatalf("ObjectIDFromValue(hex) = %v, %v", value, ok)
	}
	if _, ok := ObjectIDFromValue("not-hex"); ok {
		t.Fatal("ObjectIDFromValue(invalid string) must fail")
	}
}

func TestSharedStringSlice(t *testing.T) {
	got := StringSlice(bson.A{"a", 1, "ñ😀", nil, "b"})
	if len(got) != 3 || got[0] != "a" || got[1] != "ñ😀" || got[2] != "b" {
		t.Fatalf("StringSlice = %#v", got)
	}
	if got := StringSlice(nil); got != nil {
		t.Fatalf("StringSlice(nil) = %#v", got)
	}
	if got := StringSlice("not-array"); got != nil {
		t.Fatalf("StringSlice(string) = %#v", got)
	}
	if got := StringSlice(bson.A{}); got == nil || len(got) != 0 {
		t.Fatalf("StringSlice(empty) = %#v", got)
	}
}
