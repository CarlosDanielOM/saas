package objectstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"dimacron/internal/core"
)

type Client struct {
	env                                    *core.Env
	endpoint                               *url.URL
	bucket, public, region, access, secret string
}

var (
	ErrTooLarge = errors.New("S3 object exceeds its byte limit")
	errConfig   = errors.New("invalid S3 configuration")
)

func New(env *core.Env) *Client {
	get := env.Vars.Get
	c := &Client{env: env, region: get("S3_REGION"), bucket: get("S3_BUCKET"), access: get("S3_ACCESS_KEY"), secret: get("S3_SECRET_KEY"), public: get("S3_PUBLIC_URL")}
	regional := "https://" + c.bucket + "." + c.region + "." + get("S3_ENDPOINT")
	if c.public == "" {
		c.public = regional
	}
	endpoint := get("S3_ENDPOINT_URL")
	pathStyle := endpoint != ""
	if !pathStyle {
		if get("S3_ENDPOINT") == "" {
			return c
		}
		endpoint = regional
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return c
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	if pathStyle {
		u.Path += "/" + c.bucket
	}
	c.endpoint = u
	return c
}

func (c *Client) PublicURL(key string) string { return c.public + "/" + key }

func (c *Client) request(ctx context.Context, method, key string, headers http.Header, body io.Reader, size int64, hash string) (*http.Response, error) {
	if c.env.HasArg("--dry-run") {
		return nil, core.ErrDryRun
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.endpoint == nil || c.region == "" || c.access == "" || c.secret == "" || c.bucket == "" {
		return nil, errConfig
	}
	u := *c.endpoint
	if method == http.MethodPost {
		u.RawQuery = "delete="
	} else {
		if key == "" {
			return nil, errors.New("empty S3 key")
		}
		u.Path += "/" + key
	}
	if u.Path == "" {
		u.Path = "/"
	}
	u.RawPath = escapePath(u.Path)
	if size == 0 {
		body = nil
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, errConfig
	}
	req.ContentLength = size
	for name, values := range headers {
		req.Header[name] = values
	}
	// Keep the original media bytes even for objects with Content-Encoding.
	req.Header.Set("Accept-Encoding", "identity")
	c.sign(req, hash, c.env.Clock.Now())
	resp, err := c.env.HTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("S3 transport failed")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.Body != nil {
			resp.Body.Close()
		}
		return nil, fmt.Errorf("S3 %s returned HTTP %d", method, resp.StatusCode)
	}
	if resp.Body == nil {
		return nil, errors.New("empty S3 response body")
	}
	return resp, nil
}

func (c *Client) Download(ctx context.Context, key, destination string, maxBytes int64, timeout time.Duration) (err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	resp, err := c.request(ctx, http.MethodGet, key, nil, nil, 0, shaHex(nil))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if maxBytes < 0 || resp.ContentLength > maxBytes {
		return ErrTooLarge
	}
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(destination)
		}
	}()
	reader := contextReader{ctx, resp.Body}
	n, err := io.Copy(file, io.LimitReader(reader, maxBytes))
	if err != nil {
		return err
	}
	if n == maxBytes {
		var extra [1]byte
		if count, e := io.ReadFull(reader, extra[:]); count > 0 {
			return ErrTooLarge
		} else if e != io.EOF {
			return e
		}
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return io.ErrUnexpectedEOF
	}
	return ctx.Err()
}

type contextReader struct {
	ctx context.Context
	src io.Reader
}

func (r contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(b)
}

func (c *Client) put(ctx context.Context, key, mime, cache string, body io.Reader, size int64, hash string) error {
	headers := make(http.Header)
	headers.Set("Content-Type", mime)
	headers.Set("Cache-Control", cache)
	headers.Set("X-Amz-Acl", "public-read")
	resp, err := c.request(ctx, http.MethodPut, key, headers, body, size, hash)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *Client) UploadTrigger(ctx context.Context, key, mimeType string, body []byte) (string, error) {
	if err := c.put(ctx, key, mimeType, "public, max-age=31536000", bytes.NewReader(body), int64(len(body)), shaHex(body)); err != nil {
		return "", err
	}
	return c.PublicURL(key), nil
}

func (c *Client) UploadPreview(ctx context.Context, key, path string) (string, error) {
	if err := c.UploadFile(ctx, key, path, "video/mp4", "private, max-age=86400"); err != nil {
		return "", err
	}
	return c.PublicURL(key), nil
}

func (c *Client) UploadVariant(ctx context.Context, key, path, mimeType string, size int64, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if size < 0 {
		return errors.New("invalid variant size")
	}
	return c.uploadFile(ctx, key, path, mimeType, "public, max-age=31536000, immutable", size)
}

func (c *Client) UploadFile(ctx context.Context, key, path, mimeType, cacheControl string) error {
	return c.uploadFile(ctx, key, path, mimeType, cacheControl, -1)
}

// Hash and transmit the same open file without buffering the video in RAM.
func (c *Client) uploadFile(ctx context.Context, key, path, mimeType, cache string, expected int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || (expected >= 0 && info.Size() != expected) {
		return errors.New("invalid S3 upload file or size")
	}
	h := sha256.New()
	size, err := io.Copy(h, contextReader{ctx, f})
	if err != nil {
		return err
	}
	if size != info.Size() {
		return errors.New("S3 upload file changed")
	}
	return c.put(ctx, key, mimeType, cache, io.NewSectionReader(f, 0, size), size, hex.EncodeToString(h.Sum(nil)))
}
