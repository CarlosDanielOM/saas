package objectstore

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type capturedRequest struct {
	method        string
	url           string
	host          string
	escapedPath   string
	rawQuery      string
	headers       http.Header
	contentLength int64
	body          []byte
}

type stubDoer struct {
	mu       sync.Mutex
	requests []capturedRequest
	respond  func(req *http.Request, body []byte) (*http.Response, error)
}

func (s *stubDoer) Do(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}
	escapedPath := ""
	if req.URL != nil {
		escapedPath = req.URL.EscapedPath()
	}
	captured := capturedRequest{
		method:        req.Method,
		url:           req.URL.String(),
		host:          req.URL.Host,
		escapedPath:   escapedPath,
		rawQuery:      req.URL.RawQuery,
		headers:       req.Header.Clone(),
		contentLength: req.ContentLength,
		body:          append([]byte(nil), body...),
	}
	s.mu.Lock()
	s.requests = append(s.requests, captured)
	s.mu.Unlock()
	if s.respond != nil {
		return s.respond(req, body)
	}
	return testResponse(http.StatusOK, "", 0), nil
}

type trackingBody struct {
	reader io.Reader
	closed *bool
}

func (b *trackingBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *trackingBody) Close() error {
	*b.closed = true
	return nil
}

func testResponse(status int, body string, contentLength int64) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        make(http.Header),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: contentLength,
	}
}

func testVars() platform.MapVars {
	return platform.MapVars{
		"S3_REGION":       "us-east-1",
		"S3_ENDPOINT_URL": "http://127.0.0.1:9000",
		"S3_ACCESS_KEY":   "AKIDEXAMPLE",
		"S3_SECRET_KEY":   "secretEXAMPLE",
		"S3_BUCKET":       "bucket",
		"S3_PUBLIC_URL":   "https://cdn.example/bucket",
	}
}

func newTestClient(t *testing.T, vars platform.Vars, doer platform.Doer, at time.Time) *Client {
	t.Helper()
	client, err := NewClient(vars, doer)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	client.now = func() time.Time { return at }
	return client
}

func TestLoadConfigPathStyleAndVirtualHosted(t *testing.T) {
	cfg, err := LoadConfig(testVars())
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.ForcePathStyle || cfg.PublicURL != "https://cdn.example/bucket" || cfg.Bucket != "bucket" || cfg.Region != "us-east-1" {
		t.Fatalf("config = %+v", cfg)
	}
	virtual, err := LoadConfig(platform.MapVars{
		"S3_REGION":     "eu-west-1",
		"S3_ENDPOINT":   "s3.amazonaws.com",
		"S3_ACCESS_KEY": "ak",
		"S3_SECRET_KEY": "sk",
		"S3_BUCKET":     "examplebucket",
	})
	if err != nil {
		t.Fatalf("LoadConfig virtual: %v", err)
	}
	if virtual.ForcePathStyle {
		t.Fatalf("virtual hosted config must not force path style")
	}
	if virtual.PublicURL != "https://examplebucket.eu-west-1.s3.amazonaws.com" {
		t.Fatalf("virtual public URL = %q", virtual.PublicURL)
	}
	for _, vars := range []platform.MapVars{
		{},
		{"S3_REGION": "us-east-1", "S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "s", "S3_BUCKET": "b"},
		{"S3_REGION": "us-east-1", "S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "s", "S3_BUCKET": "b", "S3_ENDPOINT_URL": "ftp://host"},
		{"S3_REGION": "us-east-1", "S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "s", "S3_BUCKET": "b", "S3_ENDPOINT_URL": "http://user:pass@host"},
		{"S3_REGION": "us-east-1", "S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "s", "S3_BUCKET": "b", "S3_ENDPOINT_URL": "http://host?x=1"},
		{"S3_REGION": "us-east-1", "S3_ACCESS_KEY": "a", "S3_SECRET_KEY": "s", "S3_BUCKET": "b", "S3_ENDPOINT_URL": "http://host#frag"},
	} {
		if _, err := LoadConfig(vars); err == nil {
			t.Fatalf("LoadConfig(%v) expected error", vars)
		}
	}
	if _, err := LoadConfig(nil); err == nil {
		t.Fatal("nil vars must fail")
	}
}

func TestPathStyleWorkerEnvWithoutPublicURLMatchesTSBaseline(t *testing.T) {
	// Exact shape used by ops/checks/media-optimize-worker.mjs and
	// dimabot/src/media_optimize/worker.integration.test.ts at bb6f4075:
	// S3_ENDPOINT_URL makes requests path-style and S3_PUBLIC_URL/S3_ENDPOINT
	// are unset. The TS public-URL expression interpolates undefined, which is
	// harmless because the media-optimize worker never retrieves a public URL.
	vars := platform.MapVars{
		"S3_REGION":       "test",
		"S3_ENDPOINT_URL": "http://127.0.0.1:9000",
		"S3_ACCESS_KEY":   "test",
		"S3_SECRET_KEY":   "test",
		"S3_BUCKET":       "fixtures",
	}
	cfg, err := LoadConfig(vars)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !cfg.ForcePathStyle || cfg.EndpointURL != "http://127.0.0.1:9000" || cfg.Endpoint != "" ||
		cfg.PublicURL != "https://fixtures.test.undefined" {
		t.Fatalf("config = %+v", cfg)
	}
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return testResponse(http.StatusOK, "", 0), nil
	}}
	client := newTestClient(t, vars, doer, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	key := "c/ñandú🎬.png"
	publicURL, err := client.UploadTriggerFile(context.Background(), "channel", []byte("x"), "image/png", key)
	if err != nil {
		t.Fatalf("UploadTriggerFile: %v", err)
	}
	if publicURL != "https://fixtures.test.undefined/"+key {
		t.Fatalf("publicURL = %q", publicURL)
	}
	req := doer.requests[0]
	if req.method != http.MethodPut || req.host != "127.0.0.1:9000" ||
		req.escapedPath != "/fixtures/c/%C3%B1and%C3%BA%F0%9F%8E%AC.png" {
		t.Fatalf("request = %+v", req)
	}
}

func TestLoadConfigRejectsUnsafePublicURL(t *testing.T) {
	base := platform.MapVars{
		"S3_REGION":       "us-east-1",
		"S3_ENDPOINT_URL": "http://127.0.0.1:9000",
		"S3_ACCESS_KEY":   "a",
		"S3_SECRET_KEY":   "s",
		"S3_BUCKET":       "bucket",
	}
	for _, bad := range []string{
		"not-a-url",
		"//cdn.example/bucket",
		"javascript:alert(1)",
		"ftp://cdn.example/bucket",
		"https://user:pass@cdn.example/bucket",
		"https://cdn.example/bucket?x=1",
		"https://cdn.example/bucket?",
		"https://cdn.example/bucket#frag",
	} {
		vars := platform.MapVars{}
		for key, value := range base {
			vars[key] = value
		}
		vars["S3_PUBLIC_URL"] = bad
		if _, err := LoadConfig(vars); err == nil {
			t.Fatalf("LoadConfig with S3_PUBLIC_URL=%q expected error", bad)
		}
	}
	for _, good := range []string{"https://cdn.example/bucket", "http://127.0.0.1:9000/bucket"} {
		vars := platform.MapVars{}
		for key, value := range base {
			vars[key] = value
		}
		vars["S3_PUBLIC_URL"] = good
		cfg, err := LoadConfig(vars)
		if err != nil {
			t.Fatalf("LoadConfig with S3_PUBLIC_URL=%q: %v", good, err)
		}
		if cfg.PublicURL != good {
			t.Fatalf("publicURL = %q, want %q", cfg.PublicURL, good)
		}
	}
}

func TestVirtualHostedGetRequestShape(t *testing.T) {
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return testResponse(http.StatusOK, "data", 4), nil
	}}
	client := newTestClient(t, platform.MapVars{
		"S3_REGION":     "us-east-1",
		"S3_ENDPOINT":   "s3.amazonaws.com",
		"S3_ACCESS_KEY": "AK",
		"S3_SECRET_KEY": "SK",
		"S3_BUCKET":     "examplebucket",
	}, doer, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	destination := filepath.Join(t.TempDir(), "object")
	if err := client.DownloadToFile(context.Background(), "files/a.mp4", destination, 100); err != nil {
		t.Fatalf("DownloadToFile: %v", err)
	}
	req := doer.requests[0]
	if req.method != http.MethodGet || req.host != "examplebucket.us-east-1.s3.amazonaws.com" || req.escapedPath != "/files/a.mp4" {
		t.Fatalf("request = %+v", req)
	}
	if req.headers.Get("x-amz-content-sha256") != emptyPayloadSHA256 {
		t.Fatalf("payload hash = %q", req.headers.Get("x-amz-content-sha256"))
	}
	if !strings.HasPrefix(req.headers.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/20261204/us-east-1/s3/aws4_request") {
		t.Fatalf("authorization = %q", req.headers.Get("Authorization"))
	}
}

func TestUploadMediaVariantSigningChecksumAndUTF8Path(t *testing.T) {
	directory := t.TempDir()
	content := []byte("hello 🎬\n")
	path := filepath.Join(directory, "variant.mp4")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return testResponse(http.StatusOK, "", 0), nil
	}}
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	client := newTestClient(t, testVars(), doer, at)
	key := "private/opt/café 🎬.mp4"
	if err := client.UploadMediaVariant(context.Background(), key, path, "video/mp4", int64(len(content))); err != nil {
		t.Fatalf("UploadMediaVariant: %v", err)
	}
	if len(doer.requests) != 1 {
		t.Fatalf("requests = %d", len(doer.requests))
	}
	req := doer.requests[0]
	digest := sha256.Sum256(content)
	payloadHash := hex.EncodeToString(digest[:])
	encodedPath := "/bucket/private/opt/caf%C3%A9%20%F0%9F%8E%AC.mp4"
	if req.method != http.MethodPut || req.host != "127.0.0.1:9000" || req.escapedPath != encodedPath {
		t.Fatalf("request = %+v", req)
	}
	if req.headers.Get("x-amz-content-sha256") != payloadHash {
		t.Fatalf("checksum = %q, want %q", req.headers.Get("x-amz-content-sha256"), payloadHash)
	}
	if req.headers.Get("Content-Type") != "video/mp4" ||
		req.headers.Get("x-amz-acl") != "public-read" ||
		req.headers.Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("headers = %#v", req.headers)
	}
	if req.contentLength != int64(len(content)) || string(req.body) != string(content) {
		t.Fatalf("content length %d body %q", req.contentLength, req.body)
	}

	canonicalURI := encodedPath
	signedHeaders := "cache-control;content-type;host;x-amz-acl;x-amz-content-sha256;x-amz-date"
	canonicalHeaders := "cache-control:public, max-age=31536000, immutable\n" +
		"content-type:video/mp4\n" +
		"host:127.0.0.1:9000\n" +
		"x-amz-acl:public-read\n" +
		"x-amz-content-sha256:" + payloadHash + "\n" +
		"x-amz-date:20261204T000000Z\n"
	canonicalRequest := "PUT\n" + canonicalURI + "\n\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + payloadHash
	scope := "20261204/us-east-1/s3/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n20261204T000000Z\n" + scope + "\n" + testSHA256Hex(canonicalRequest)
	signingKey := testHMAC([]byte("AWS4secretEXAMPLE"), "20261204")
	signingKey = testHMAC(signingKey, "us-east-1")
	signingKey = testHMAC(signingKey, "s3")
	signingKey = testHMAC(signingKey, "aws4_request")
	expectedSignature := hex.EncodeToString(testHMAC(signingKey, stringToSign))
	expectedAuth := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/" + scope + ", SignedHeaders=" + signedHeaders + ", Signature=" + expectedSignature
	if got := req.headers.Get("Authorization"); got != expectedAuth {
		t.Fatalf("Authorization = %q\nwant %q", got, expectedAuth)
	}
}

func TestUploadMediaVariantRejectsSizeMismatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "variant.bin")
	if err := os.WriteFile(path, []byte("abc"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	doer := &stubDoer{}
	client := newTestClient(t, testVars(), doer, time.Now())
	if err := client.UploadMediaVariant(context.Background(), "private/a", path, "video/mp4", 4); err == nil || !strings.Contains(err.Error(), "size mismatch") {
		t.Fatalf("error = %v", err)
	}
	if len(doer.requests) != 0 {
		t.Fatalf("requests = %d", len(doer.requests))
	}
}

func TestUploadTriggerFilePolicyAndPublicURL(t *testing.T) {
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return testResponse(http.StatusOK, "", 0), nil
	}}
	client := newTestClient(t, testVars(), doer, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	body := []byte("trigger")
	publicURL, err := client.UploadTriggerFile(context.Background(), "channel", body, "image/gif", "channel/trigger.gif")
	if err != nil {
		t.Fatalf("UploadTriggerFile: %v", err)
	}
	if publicURL != "https://cdn.example/bucket/channel/trigger.gif" {
		t.Fatalf("publicURL = %q", publicURL)
	}
	req := doer.requests[0]
	if req.headers.Get("Cache-Control") != "public, max-age=31536000" ||
		req.headers.Get("x-amz-acl") != "public-read" ||
		req.headers.Get("Content-Type") != "image/gif" {
		t.Fatalf("headers = %#v", req.headers)
	}
	digest := sha256.Sum256(body)
	if req.headers.Get("x-amz-content-sha256") != hex.EncodeToString(digest[:]) {
		t.Fatalf("payload hash = %q", req.headers.Get("x-amz-content-sha256"))
	}
}

func TestDeleteKeysDedupesAndReportsFailuresInInputOrder(t *testing.T) {
	doer := &stubDoer{respond: func(req *http.Request, _ []byte) (*http.Response, error) {
		if strings.Contains(req.URL.EscapedPath(), "bad") {
			return testResponse(http.StatusInternalServerError, "boom", 4), nil
		}
		return testResponse(http.StatusNoContent, "", 0), nil
	}}
	client := newTestClient(t, testVars(), doer, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	failed := client.DeleteKeys(context.Background(), []string{"b", "", "a", "b", "bad", "c"})
	if len(failed) != 1 || failed[0] != "bad" {
		t.Fatalf("failed = %#v", failed)
	}
	if len(doer.requests) != 4 {
		t.Fatalf("requests = %d", len(doer.requests))
	}
	seen := map[string]bool{}
	for _, req := range doer.requests {
		if req.method != http.MethodDelete {
			t.Fatalf("method = %s", req.method)
		}
		seen[req.escapedPath] = true
	}
	for _, path := range []string{"/bucket/b", "/bucket/a", "/bucket/bad", "/bucket/c"} {
		if !seen[path] {
			t.Fatalf("missing delete path %s in %#v", path, seen)
		}
	}
	if failed := client.DeleteKeys(context.Background(), nil); len(failed) != 0 {
		t.Fatalf("empty delete failed = %#v", failed)
	}
}

func TestDeleteObjectProviderErrorIsCredentialFree(t *testing.T) {
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return testResponse(http.StatusForbidden, "access denied for secretEXAMPLE", 29), nil
	}}
	client := newTestClient(t, testVars(), doer, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	err := client.DeleteObject(context.Background(), "private/file.mp4")
	var s3Err *Error
	if !errors.As(err, &s3Err) || s3Err.StatusCode != http.StatusForbidden {
		t.Fatalf("error = %v", err)
	}
	if strings.Contains(err.Error(), "secretEXAMPLE") || strings.Contains(err.Error(), "access denied") {
		t.Fatalf("error leaked details: %q", err.Error())
	}
	transportErr := errors.New("dial failed")
	failing := &stubDoer{respond: func(*http.Request, []byte) (*http.Response, error) { return nil, transportErr }}
	client = newTestClient(t, testVars(), failing, time.Now())
	if err := client.DeleteObject(context.Background(), "private/file.mp4"); !errors.Is(err, transportErr) {
		t.Fatalf("transport error = %v", err)
	}
}

func TestDownloadSuccessWritesPrivateFileAndClosesBody(t *testing.T) {
	content := "héllo 🎬 bytes"
	closed := false
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        make(http.Header),
			Body:          &trackingBody{reader: strings.NewReader(content), closed: &closed},
			ContentLength: int64(len(content)),
		}, nil
	}}
	client := newTestClient(t, testVars(), doer, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	destination := filepath.Join(t.TempDir(), "original")
	if err := client.DownloadToFile(context.Background(), "private/日本語.mp4", destination, 1000); err != nil {
		t.Fatalf("DownloadToFile: %v", err)
	}
	data, err := os.ReadFile(destination)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != content {
		t.Fatalf("content = %q", data)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	if !closed {
		t.Fatal("response body was not closed")
	}
	req := doer.requests[0]
	if req.method != http.MethodGet || req.escapedPath != "/bucket/private/%E6%97%A5%E6%9C%AC%E8%AA%9E.mp4" {
		t.Fatalf("request = %+v", req)
	}
	if len(req.body) != 0 || req.headers.Get("x-amz-content-sha256") != emptyPayloadSHA256 {
		t.Fatalf("GET body/hash = %q / %q", req.body, req.headers.Get("x-amz-content-sha256"))
	}
}

func TestDownloadAdvertisedTooLargeDoesNotCreateDestination(t *testing.T) {
	closed := false
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        make(http.Header),
			Body:          &trackingBody{reader: strings.NewReader("12345678901"), closed: &closed},
			ContentLength: 11,
		}, nil
	}}
	client := newTestClient(t, testVars(), doer, time.Now())
	destination := filepath.Join(t.TempDir(), "original")
	err := client.DownloadToFile(context.Background(), "private/big.mp4", destination, 10)
	var tooLarge *DownloadTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("error = %v", err)
	}
	if !closed {
		t.Fatal("body must be closed")
	}
	if _, statErr := os.Stat(destination); !os.IsNotExist(statErr) {
		t.Fatalf("destination should not exist, stat error = %v", statErr)
	}
}

func TestDownloadStreamedTooLargeStopsAtLimit(t *testing.T) {
	closed := false
	doer := &stubDoer{respond: func(_ *http.Request, _ []byte) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        make(http.Header),
			Body:          &trackingBody{reader: strings.NewReader("12345678"), closed: &closed},
			ContentLength: -1,
		}, nil
	}}
	client := newTestClient(t, testVars(), doer, time.Now())
	destination := filepath.Join(t.TempDir(), "original")
	err := client.DownloadToFile(context.Background(), "private/big.mp4", destination, 5)
	var tooLarge *DownloadTooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("error = %v", err)
	}
	if !closed {
		t.Fatal("body must be closed")
	}
	info, statErr := os.Stat(destination)
	if statErr != nil {
		t.Fatalf("Stat: %v", statErr)
	}
	if info.Size() > 5 {
		t.Fatalf("wrote %d bytes past cap", info.Size())
	}
}

func TestDownloadErrorsLeaveNoDestination(t *testing.T) {
	for _, tc := range []struct {
		name    string
		respond func(*http.Request, []byte) (*http.Response, error)
		check   func(*testing.T, error)
	}{
		{
			name: "provider status",
			respond: func(*http.Request, []byte) (*http.Response, error) {
				return testResponse(http.StatusNotFound, "missing", 7), nil
			},
			check: func(t *testing.T, err error) {
				var s3Err *Error
				if !errors.As(err, &s3Err) || s3Err.StatusCode != http.StatusNotFound {
					t.Fatalf("error = %v", err)
				}
			},
		},
		{
			name: "empty body",
			respond: func(*http.Request, []byte) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: 0}, nil
			},
			check: func(t *testing.T, err error) {
				if err == nil || err.Error() != "Empty S3 response body" {
					t.Fatalf("error = %v", err)
				}
			},
		},
		{
			name: "transport",
			respond: func(*http.Request, []byte) (*http.Response, error) {
				return nil, errors.New("connection reset")
			},
			check: func(t *testing.T, err error) {
				if err == nil || !strings.Contains(err.Error(), "connection reset") {
					t.Fatalf("error = %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := &stubDoer{respond: tc.respond}
			client := newTestClient(t, testVars(), doer, time.Now())
			destination := filepath.Join(t.TempDir(), "original")
			err := client.DownloadToFile(context.Background(), "private/file.mp4", destination, 10)
			tc.check(t, err)
			if _, statErr := os.Stat(destination); !os.IsNotExist(statErr) {
				t.Fatalf("destination should not exist, stat error = %v", statErr)
			}
		})
	}
}

func TestCanceledContextFailsBeforeRequest(t *testing.T) {
	doer := &stubDoer{}
	client := newTestClient(t, testVars(), doer, time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := client.DeleteObject(ctx, "private/a"); !errors.Is(err, context.Canceled) {
		t.Fatalf("delete error = %v", err)
	}
	failed := client.DeleteKeys(ctx, []string{"a", "b"})
	if len(failed) != 2 || failed[0] != "a" || failed[1] != "b" {
		t.Fatalf("failed = %#v", failed)
	}
	if len(doer.requests) != 0 {
		t.Fatalf("requests = %d", len(doer.requests))
	}
}

func testSHA256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func testHMAC(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}
