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
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	httpx "dimacron/internal/adapters/http"
	"dimacron/internal/platform"
)

const (
	publicReadACL         = "public-read"
	triggerCacheControl   = "public, max-age=31536000"
	variantCacheControl   = "public, max-age=31536000, immutable"
	maxControlBodyBytes   = 1 << 20
	maxResponseDrainBytes = 64 << 10
	maxDeleteWorkers      = 8
)

// DownloadTooLargeError mirrors S3DownloadTooLargeError from utils/s3.ts.
type DownloadTooLargeError struct{}

func (*DownloadTooLargeError) Error() string {
	return "S3 object exceeds its byte limit"
}

// Error is a credential-free S3 response error. It never carries URLs,
// headers, credentials or response bodies.
type Error struct {
	Operation  string
	StatusCode int
}

func (e *Error) Error() string {
	if e == nil {
		return "S3 request failed"
	}
	operation := e.Operation
	if operation == "" {
		operation = "request"
	}
	if e.StatusCode > 0 {
		return "S3 " + operation + " failed with status " + strconv.Itoa(e.StatusCode)
	}
	return "S3 " + operation + " failed"
}

// Client is the native S3-compatible client over a platform.Doer.
type Client struct {
	cfg      Config
	scheme   string
	host     string
	basePath string
	doer     platform.Doer
	now      func() time.Time
}

// NewClient resolves the S3 environment and prepares signed request building
// without making a network request.
func NewClient(vars platform.Vars, doer platform.Doer) (*Client, error) {
	cfg, err := LoadConfig(vars)
	if err != nil {
		return nil, err
	}
	endpoint, err := endpointURLFor(cfg.Region, cfg.EndpointURL, cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	basePath := strings.TrimRight(endpoint.EscapedPath(), "/")
	return &Client{
		cfg:      cfg,
		scheme:   endpoint.Scheme,
		host:     endpoint.Host,
		basePath: basePath,
		doer:     doer,
		now:      time.Now,
	}, nil
}

// Config returns the resolved S3 configuration.
func (c *Client) Config() Config {
	if c == nil {
		return Config{}
	}
	return c.cfg
}

// PublicURL returns the public object URL exactly as getS3PublicObjectUrl does.
func (c *Client) PublicURL(key string) string {
	return c.cfg.PublicURL + "/" + key
}

func (c *Client) nowTime() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	if c == nil || c.doer == nil {
		return nil, errors.New("S3 HTTP client is not configured")
	}
	return c.doer.Do(req)
}

type requestHeaders struct {
	contentType   string
	cacheControl  string
	acl           string
	contentLength int64
	hasLength     bool
}

func (c *Client) newRequest(ctx context.Context, method, key string, body io.Reader, payloadHash string, headers requestHeaders) (*http.Request, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	escapedKey := encodeS3Key(key)
	var requestPath, host string
	if c.cfg.ForcePathStyle {
		requestPath = joinS3Path(c.basePath, encodeS3PathPart(c.cfg.Bucket), escapedKey)
		host = c.host
	} else {
		requestPath = joinS3Path(c.basePath, escapedKey, "")
		host = c.cfg.Bucket + "." + c.host
	}
	if requestPath == "" {
		requestPath = "/"
	}
	rawURL := c.scheme + "://" + host + requestPath
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	// Pin the exact AWS-canonical percent-encoded path so the wire path and the
	// SigV4 canonical URI cannot diverge.
	req.URL.RawPath = requestPath
	if headers.contentType != "" {
		req.Header.Set("Content-Type", headers.contentType)
	}
	if headers.cacheControl != "" {
		req.Header.Set("Cache-Control", headers.cacheControl)
	}
	if headers.acl != "" {
		req.Header.Set("x-amz-acl", headers.acl)
	}
	if headers.hasLength {
		req.ContentLength = headers.contentLength
	}
	signRequest(req, payloadHash, c.cfg.Region, c.cfg.AccessKey, c.cfg.SecretKey, c.nowTime())
	return req, nil
}

func drainAndClose(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, resp.Body, maxResponseDrainBytes)
	_ = resp.Body.Close()
}

func (c *Client) sendControl(req *http.Request, operation string) error {
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	if resp == nil {
		return errors.New("Empty S3 response body")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		drainAndClose(resp)
		return &Error{Operation: operation, StatusCode: resp.StatusCode}
	}
	drainAndClose(resp)
	return nil
}

// UploadTriggerFile ports uploadTriggerFileToS3: public-read upload with a
// one-year mutable cache policy, returning the public object URL. channelID is
// accepted for source parity and is not stored in the request.
func (c *Client) UploadTriggerFile(ctx context.Context, _ string, body []byte, mimeType, key string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])
	callCtx := httpx.WithBodyLimit(ctx, maxControlBodyBytes)
	req, err := c.newRequest(callCtx, http.MethodPut, key, bytes.NewReader(body), payloadHash, requestHeaders{
		contentType:   mimeType,
		cacheControl:  triggerCacheControl,
		acl:           publicReadACL,
		contentLength: int64(len(body)),
		hasLength:     true,
	})
	if err != nil {
		return "", err
	}
	if err := c.sendControl(req, "PutObject"); err != nil {
		return "", err
	}
	return c.PublicURL(key), nil
}

// DeleteTriggerFile ports deleteTriggerFileFromS3's exported operation.
func (c *Client) DeleteTriggerFile(ctx context.Context, _ string, key string) (bool, error) {
	if err := c.DeleteObject(ctx, key); err != nil {
		return false, err
	}
	return true, nil
}

// DeleteObject deletes one key (DeleteObjectCommand). It returns an error for
// transport or non-2xx responses.
func (c *Client) DeleteObject(ctx context.Context, key string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	callCtx := httpx.WithBodyLimit(ctx, maxControlBodyBytes)
	req, err := c.newRequest(callCtx, http.MethodDelete, key, nil, emptyPayloadSHA256, requestHeaders{})
	if err != nil {
		return err
	}
	return c.sendControl(req, "DeleteObject")
}

// DeleteKeys deletes unique non-empty keys concurrently and never returns an
// error: it returns the keys that failed, in their original unique order.
func (c *Client) DeleteKeys(ctx context.Context, keys []string) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	unique := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, key)
	}
	failedKeys := make([]string, 0)
	if len(unique) == 0 {
		return failedKeys
	}
	failed := make([]bool, len(unique))
	workers := maxDeleteWorkers
	if len(unique) < workers {
		workers = len(unique)
	}
	jobs := make(chan int)
	var wait sync.WaitGroup
	wait.Add(workers)
	for worker := 0; worker < workers; worker++ {
		go func() {
			defer wait.Done()
			for index := range jobs {
				if err := c.DeleteObject(ctx, unique[index]); err != nil {
					failed[index] = true
				}
			}
		}()
	}
	for index := range unique {
		jobs <- index
	}
	close(jobs)
	wait.Wait()
	for index, key := range unique {
		if failed[index] {
			failedKeys = append(failedKeys, key)
		}
	}
	return failedKeys
}

// DownloadToFile ports downloadS3ObjectToFile: signed GET streamed to a new
// 0600 file with an advertised and streamed maxBytes cap. Advertised oversize
// objects fail before the destination is created.
func (c *Client) DownloadToFile(ctx context.Context, key, destination string, maxBytes int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	callCtx := httpx.WithStreaming(ctx)
	if maxBytes > 0 {
		callCtx = httpx.WithBodyLimit(callCtx, maxBytes)
	}
	req, err := c.newRequest(callCtx, http.MethodGet, key, nil, emptyPayloadSHA256, requestHeaders{})
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	if resp == nil {
		return errors.New("Empty S3 response body")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		drainAndClose(resp)
		return &Error{Operation: "GetObject", StatusCode: resp.StatusCode}
	}
	if resp.Body == nil {
		return errors.New("Empty S3 response body")
	}
	if resp.ContentLength > maxBytes {
		_ = resp.Body.Close()
		return &DownloadTooLargeError{}
	}
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		_ = resp.Body.Close()
		return err
	}
	buffer := make([]byte, 64*1024)
	var written int64
	for {
		read, readErr := resp.Body.Read(buffer)
		if read > 0 {
			if written+int64(read) > maxBytes {
				_ = file.Close()
				_ = resp.Body.Close()
				return &DownloadTooLargeError{}
			}
			if _, err := file.Write(buffer[:read]); err != nil {
				_ = file.Close()
				_ = resp.Body.Close()
				return err
			}
			written += int64(read)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			_ = file.Close()
			_ = resp.Body.Close()
			if errors.Is(readErr, httpx.ErrBodyTooLarge) {
				return &DownloadTooLargeError{}
			}
			var tooLarge *httpx.BodyTooLargeError
			if errors.As(readErr, &tooLarge) {
				return &DownloadTooLargeError{}
			}
			return readErr
		}
	}
	if err := file.Close(); err != nil {
		_ = resp.Body.Close()
		return err
	}
	return resp.Body.Close()
}

// UploadMediaVariant ports uploadMediaVariantToS3: public-read immutable PUT
// with ContentLength, ContentType and the streaming SHA-256 payload checksum.
func (c *Client) UploadMediaVariant(ctx context.Context, key, path, mimeType string, bytes int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	readBytes, err := io.Copy(hasher, file)
	if err != nil {
		_ = file.Close()
		return err
	}
	if readBytes != bytes {
		_ = file.Close()
		return fmt.Errorf("S3 upload size mismatch: file has %d bytes, expected %d", readBytes, bytes)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return err
	}
	payloadHash := hex.EncodeToString(hasher.Sum(nil))
	callCtx := httpx.WithBodyLimit(ctx, maxControlBodyBytes)
	req, err := c.newRequest(callCtx, http.MethodPut, key, file, payloadHash, requestHeaders{
		contentType:   mimeType,
		cacheControl:  variantCacheControl,
		acl:           publicReadACL,
		contentLength: bytes,
		hasLength:     true,
	})
	if err != nil {
		_ = file.Close()
		return err
	}
	defer file.Close()
	return c.sendControl(req, "PutObject")
}
