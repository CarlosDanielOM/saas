package objectstore

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"dimacron/internal/core"
)

type fakeHTTP func(*http.Request) (*http.Response, error)

func (fn fakeHTTP) Do(r *http.Request) (*http.Response, error) { return fn(r) }

type frozen struct{ core.RealClock }

func (frozen) Now() time.Time { return time.Date(2026, 12, 4, 0, 1, 2, 0, time.UTC) }
func config() core.MapVars {
	return core.MapVars{"S3_BUCKET": "fixtures", "S3_ACCESS_KEY": "fixture", "S3_SECRET_KEY": "example", "S3_REGION": "test", "S3_ENDPOINT": "objects.invalid", "S3_ENDPOINT_URL": "http://store.invalid:9000/base/", "S3_PUBLIC_URL": "https://cdn.invalid"}
}
func client(fn fakeHTTP) *Client { return New(&core.Env{HTTP: fn, Clock: frozen{}, Vars: config()}) }
func response(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}
}

func TestSignedUTF8Upload(t *testing.T) {
	const key = "目录//🌙 +%?#&=~.png"
	const path = "/base/fixtures/%E7%9B%AE%E5%BD%95//%F0%9F%8C%99%20%2B%25%3F%23%26%3D~.png"
	const body = "café"
	c := client(func(r *http.Request) (*http.Response, error) {
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != body || r.ContentLength != int64(len(body)) || r.Method != "PUT" || r.URL.RequestURI() != path || r.Host != "store.invalid:9000" {
			t.Fatalf("invalid upload %s %s %q %v", r.Method, r.URL, data, err)
		}
		// Derive the expected authorization from a literal canonical request,
		// independent of the client encoder and header selection.
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		const names = "accept-encoding;cache-control;content-type;host;x-amz-acl;x-amz-content-sha256;x-amz-date"
		canonical := "PUT\n" + path + "\n\naccept-encoding:identity\ncache-control:public, max-age=31536000\ncontent-type:image/png\nhost:store.invalid:9000\nx-amz-acl:public-read\nx-amz-content-sha256:" + hash + "\nx-amz-date:20261204T000102Z\n\n" + names + "\n" + hash
		const scope = "20261204/test/s3/aws4_request"
		message := fmt.Sprintf("AWS4-HMAC-SHA256\n20261204T000102Z\n%s\n%x", scope, sha256.Sum256([]byte(canonical)))
		k := []byte("AWS4example")
		for _, part := range append(strings.Split(scope, "/"), message) {
			h := hmac.New(sha256.New, k)
			io.WriteString(h, part)
			k = h.Sum(nil)
		}
		expected := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=fixture/%s, SignedHeaders=%s, Signature=%x", scope, names, k)
		if r.Header.Get("Authorization") != expected || r.Header.Get("X-Amz-Content-Sha256") != hash {
			t.Error("wrong SigV4 authorization or payload hash")
		}
		return response(200, ""), nil
	})
	got, err := c.UploadTrigger(t.Context(), key, "image/png", []byte(body))
	if err != nil || got != "https://cdn.invalid/"+key {
		t.Fatalf("url=%q err=%v", got, err)
	}
}

func TestRegionalFileUploads(t *testing.T) {
	v := config()
	delete(v, "S3_ENDPOINT_URL")
	delete(v, "S3_PUBLIC_URL")
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("video"), 0600); err != nil {
		t.Fatal(err)
	}
	var caches []string
	c := New(&core.Env{Vars: v, Clock: frozen{}, HTTP: fakeHTTP(func(r *http.Request) (*http.Response, error) {
		body, e := io.ReadAll(r.Body)
		if e != nil || string(body) != "video" || r.ContentLength != 5 || r.Header.Get("Content-Type") != "video/mp4" || r.Header.Get("X-Amz-Acl") != "public-read" || r.URL.String() != "https://fixtures.test.objects.invalid/foo" {
			t.Fatal("bad file upload")
		}
		caches = append(caches, r.Header.Get("Cache-Control"))
		return response(200, ""), nil
	})})
	u, err := c.UploadPreview(t.Context(), "foo", path)
	if err != nil || u != "https://fixtures.test.objects.invalid/foo" {
		t.Fatal(u, err)
	}
	if err = c.UploadVariant(t.Context(), "foo", path, "video/mp4", 5, time.Second); err != nil {
		t.Fatal(err)
	}
	if err = c.UploadVariant(t.Context(), "foo", path, "video/mp4", 6, time.Second); err == nil {
		t.Fatal("size mismatch accepted")
	}
	if !slices.Equal(caches, []string{"private, max-age=86400", "public, max-age=31536000, immutable"}) {
		t.Fatal(caches)
	}
}

func TestDownloadGuards(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		length     int64
		want       error
	}{
		{"advertised", "", 4, ErrTooLarge}, {"streamed", "1234", -1, ErrTooLarge}, {"exact", "123", -1, nil}, {"truncated", "12", 3, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := client(func(r *http.Request) (*http.Response, error) {
				if _, ok := r.Context().Deadline(); !ok || r.Method != "GET" {
					t.Fatal("missing deadline or wrong verb")
				}
				res := response(200, tc.data)
				res.ContentLength = tc.length
				return res, nil
			})
			path := filepath.Join(t.TempDir(), "out")
			err := c.Download(t.Context(), "key", path, 3, time.Second)
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
			info, e := os.Stat(path)
			if err != nil {
				if !errors.Is(e, os.ErrNotExist) {
					t.Fatal("partial file left behind")
				}
				return
			}
			if e != nil || info.Mode().Perm() != 0600 || info.Size() != 3 {
				t.Fatal(info, e)
			}
			if err = c.Download(t.Context(), "key", path, 3, time.Second); !errors.Is(err, os.ErrExist) {
				t.Fatal("must not overwrite", err)
			}
		})
	}
	c := client(func(*http.Request) (*http.Response, error) { t.Fatal("sent timed out request"); return nil, nil })
	if err := c.Download(t.Context(), "key", "unused", 1, 0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestConcurrentDeleteSettlesOnceInInputOrder(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	ready := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c := client(func(r *http.Request) (*http.Response, error) {
		key := strings.TrimPrefix(r.URL.Path, "/base/fixtures/")
		mu.Lock()
		calls[key]++
		if len(calls) == 3 && calls[key] == 1 {
			close(ready)
		}
		mu.Unlock()
		select {
		case <-ready:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		if key == "c" {
			return nil, errors.New("transport")
		}
		if key == "🌙" {
			return response(403, ""), nil
		}
		return response(204, ""), nil
	})
	failures := c.DeleteKeys(ctx, []string{"🌙", "b", "", "c", "🌙", "b"})
	if !slices.Equal(failures, []string{"🌙", "c"}) || len(calls) != 3 || calls["🌙"] != 1 || calls["b"] != 1 || calls["c"] != 1 {
		t.Fatal(failures, calls)
	}
}

func TestDeleteObjectsQuietBatchesStopAtPartialFailure(t *testing.T) {
	keys := []string{"café<&>🌙", "café<&>🌙"}
	for i := range 2000 {
		keys = append(keys, fmt.Sprint(i))
	}
	calls := 0
	c := client(func(r *http.Request) (*http.Response, error) {
		calls++
		data, err := io.ReadAll(r.Body)
		digest := md5.Sum(data)
		if err != nil || r.Method != "POST" || r.URL.RequestURI() != "/base/fixtures?delete=" || r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(digest[:]) {
			t.Fatal("invalid batch", err)
		}
		var request deleteRequest
		if err := xml.Unmarshal(data, &request); err != nil || !request.Quiet || len(request.Objects) != 1000 {
			t.Fatal(err, len(request.Objects))
		}
		if calls == 1 {
			if request.Objects[0].Key != keys[0] || request.Objects[1].Key != "0" {
				t.Fatal("bad UTF-8 keys or duplicate")
			}
			return response(200, "<DeleteResult/>"), nil
		}
		return response(200, "<DeleteResult><Error><Code>AccessDenied</Code></Error></DeleteResult>"), nil
	})
	if err := c.DeleteObjects(t.Context(), keys); err == nil || calls != 2 {
		t.Fatal(err, calls)
	}
}

func TestErrorsDoNotExposeCredentialURL(t *testing.T) {
	c := client(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("provider URL with sensitive details")
	})
	if err := c.Delete(t.Context(), "secret"); err == nil || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(err)
	}
	c.env.Args = []string{"--dry-run"}
	if err := c.Delete(t.Context(), "k"); !errors.Is(err, core.ErrDryRun) {
		t.Fatal(err)
	}
}
