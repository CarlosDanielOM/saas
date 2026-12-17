package clips

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

func testS3Vars() platform.MapVars {
	return platform.MapVars{
		"S3_REGION":       "us-east-1",
		"S3_ENDPOINT_URL": "http://127.0.0.1:9000",
		"S3_BUCKET":       "fixtures",
		"S3_ACCESS_KEY":   "access",
		"S3_SECRET_KEY":   "secret",
		"S3_PUBLIC_URL":   "http://127.0.0.1:9000/fixtures",
	}
}

func TestS3PutObjectSignsAndUsesPathStyle(t *testing.T) {
	doer := &stubDoer{responses: []stubResponse{{status: 200, body: ""}}}
	client := &S3Client{Doer: doer, Vars: testS3Vars(), Now: func() time.Time {
		return time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	}}
	body := []byte("preview-bytes-ñ😀")
	if err := client.PutObject(context.Background(), "clip-recommendations/ch/rec/c.mp4", body,
		"video/mp4", "public-read", "private, max-age=86400"); err != nil {
		t.Fatal(err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("requests = %d", len(doer.requests))
	}
	req := doer.requests[0]
	if req.Method != http.MethodPut || req.URL.String() != "http://127.0.0.1:9000/fixtures/clip-recommendations/ch/rec/c.mp4" {
		t.Fatalf("request = %s %s", req.Method, req.URL.String())
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=access/20261217/us-east-1/s3/aws4_request, SignedHeaders=") ||
		!strings.Contains(auth, ", Signature=") {
		t.Fatalf("authorization = %q", auth)
	}
	sum := sha256.Sum256(body)
	if req.Header.Get("X-Amz-Content-Sha256") != hex.EncodeToString(sum[:]) {
		t.Fatalf("payload hash = %q", req.Header.Get("X-Amz-Content-Sha256"))
	}
	if req.Header.Get("X-Amz-Date") != "20261217T010203Z" ||
		req.Header.Get("Content-Type") != "video/mp4" ||
		req.Header.Get("X-Amz-Acl") != "public-read" ||
		req.Header.Get("Cache-Control") != "private, max-age=86400" {
		t.Fatalf("headers = %#v", req.Header)
	}
	if string(doer.bodies[0]) != string(body) {
		t.Fatalf("uploaded body mismatch")
	}
	if got := client.PublicObjectURL("clip-recommendations/ch/rec/c.mp4"); got != "http://127.0.0.1:9000/fixtures/clip-recommendations/ch/rec/c.mp4" {
		t.Fatalf("public url = %q", got)
	}
	// Non-2xx PutObject fails.
	failing := &S3Client{Doer: &stubDoer{responses: []stubResponse{{status: 403, body: "denied"}}}, Vars: testS3Vars()}
	if err := failing.PutObject(context.Background(), "key", []byte("x"), "video/mp4", "public-read", "no-store"); err == nil ||
		!strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("put failure = %v", err)
	}
}

func TestS3DeleteObjectsSignsXmlAndReportsErrors(t *testing.T) {
	doer := &stubDoer{responses: []stubResponse{{status: 200, body: `<DeleteResult><Error><Key>clip-recommendations/ch/rec/c.mp4</Key><Code>AccessDenied</Code><Message>Denied</Message></Error></DeleteResult>`}}}
	client := &S3Client{Doer: doer, Vars: testS3Vars(), Now: func() time.Time {
		return time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	}}
	result, err := client.DeleteObjects(context.Background(), []string{"clip-recommendations/ch/rec/c.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Errors) != 1 {
		t.Fatalf("errors = %#v", result.Errors)
	}
	entry, _ := result.Errors[0].(map[string]any)
	if entry["Key"] != "clip-recommendations/ch/rec/c.mp4" || entry["Code"] != "AccessDenied" || entry["Message"] != "Denied" {
		t.Fatalf("error entry = %#v", entry)
	}
	req := doer.requests[0]
	if req.Method != http.MethodPost || req.URL.Path != "/fixtures" || req.URL.RawQuery != "delete" {
		t.Fatalf("delete request = %s %s?%s", req.Method, req.URL.Path, req.URL.RawQuery)
	}
	if req.Header.Get("Content-Type") != "application/xml" {
		t.Fatalf("content type = %q", req.Header.Get("Content-Type"))
	}
	body := doer.bodies[0]
	if !strings.Contains(string(body), "<Key>clip-recommendations/ch/rec/c.mp4</Key>") || !strings.Contains(string(body), "<Quiet>true</Quiet>") {
		t.Fatalf("delete xml = %s", body)
	}
	digest := md5.Sum(body)
	if req.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(digest[:]) {
		t.Fatalf("content md5 = %q", req.Header.Get("Content-MD5"))
	}
	// Empty / non-error result.
	emptyClient := &S3Client{Doer: &stubDoer{responses: []stubResponse{{status: 200, body: ""}}}, Vars: testS3Vars()}
	emptyResult, err := emptyClient.DeleteObjects(context.Background(), []string{"key"})
	if err != nil || emptyResult == nil || len(emptyResult.Errors) != 0 {
		t.Fatalf("empty delete = %#v, %v", emptyResult, err)
	}
	// Missing credentials fail before calling the transport.
	badClient := &S3Client{Doer: &stubDoer{responses: []stubResponse{{status: 200, body: ""}}}, Vars: platform.MapVars{"S3_BUCKET": "b", "S3_REGION": "r"}}
	if err := badClient.PutObject(context.Background(), "key", []byte("x"), "", "", ""); err == nil {
		t.Fatal("expected missing credentials error")
	}
}
