package shared

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestDocumentIDs(t *testing.T) {
	id := bson.ObjectID{0xab, 0xcd, 0xef, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	const hex = "abcdef010203040506070809"
	const text = "  Софія_配信🎮  "
	for _, tc := range []struct {
		raw               any
		strict, formatted string
	}{
		{id, hex, hex},
		{&id, "", hex},
		{(*bson.ObjectID)(nil), "", "<nil>"},
		{nil, "", ""},
		{text, text, text},
		{"", "", ""},
		{int64(42), "", "42"},
	} {
		if got := ObjectIDString(tc.raw); got != tc.strict {
			t.Errorf("ObjectIDString(%T) = %q, want %q", tc.raw, got, tc.strict)
		}
		if got := FormatDocumentID(tc.raw); got != tc.formatted {
			t.Errorf("FormatDocumentID(%T) = %q, want %q", tc.raw, got, tc.formatted)
		}
	}
}

func TestNextUTCMidnight(t *testing.T) {
	for _, tc := range []struct{ now, want time.Time }{
		{time.Date(2024, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)},
		{time.Date(2024, 2, 29, 23, 59, 59, 999999999, time.UTC), time.Date(2024, 3, 1, 0, 0, 0, 0, time.UTC)},
		{time.Date(2027, 1, 1, 1, 0, 0, 0, time.FixedZone("東京", 9*3600)), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if got := NextUTCMidnight(tc.now); got != tc.want {
			t.Errorf("NextUTCMidnight(%s) = %s, want %s", tc.now, got, tc.want)
		}
	}
}

func TestDueOrUnset(t *testing.T) {
	const key = "投影.leaseUntil"
	now := time.UnixMilli(123456789).UTC()
	want := bson.A{bson.M{key: nil}, bson.M{key: bson.M{"$lte": now}}}
	got := DueOrUnset(key, now)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("deadline clauses = %#v, want %#v", got, want)
	}
	got[1].(bson.M)[key].(bson.M)["$lte"] = time.Time{}
	if !reflect.DeepEqual(DueOrUnset(key, now), want) {
		t.Fatal("filter state leaked to another call")
	}
}

func TestNoRedirectHTTP(t *testing.T) {
	original := &http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return nil }}
	client := NoRedirectHTTP(original).(*http.Client)
	if client == original || client.Timeout != original.Timeout || original.CheckRedirect(nil, nil) != nil {
		t.Fatal("client options changed or original modified")
	}
	if client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("expected to return the redirect response")
	}
	// A custom transport already owns its redirect policy.
	custom := &struct{ *http.Client }{original}
	if NoRedirectHTTP(custom) != custom || NoRedirectHTTP(nil) != nil {
		t.Fatal("unexpected replacement of injected transport")
	}
}
