package clips

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"dimacron/internal/platform"
)

// S3Client is a native SigV4 S3 transport over env.HTTP. It supports the
// preview PutObject and DeleteObjects operations used by the clip worker.
type S3Client struct {
	Doer platform.Doer
	Vars platform.Vars
	Now  func() time.Time
}

// NewS3Client creates an S3 client bound to a worker environment.
func NewS3Client(env *platform.Env) *S3Client {
	var vars platform.Vars = platform.OSVars{}
	var doer platform.Doer
	if env != nil {
		if env.Vars != nil {
			vars = env.Vars
		}
		doer = env.HTTP
	}
	return &S3Client{Doer: doer, Vars: vars, Now: time.Now}
}

func (c *S3Client) vars() platform.Vars {
	if c != nil && c.Vars != nil {
		return c.Vars
	}
	return platform.OSVars{}
}

func (c *S3Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func (c *S3Client) endpoint() (base string, pathStyle bool, err error) {
	vars := c.vars()
	if endpointURL := strings.TrimSpace(vars.Get("S3_ENDPOINT_URL")); endpointURL != "" {
		return strings.TrimRight(endpointURL, "/"), true, nil
	}
	region := strings.TrimSpace(vars.Get("S3_REGION"))
	endpoint := strings.TrimSpace(vars.Get("S3_ENDPOINT"))
	if region == "" || endpoint == "" {
		return "", false, errors.New("S3 region or endpoint is not configured")
	}
	if strings.Contains(endpoint, "://") {
		parsed, parseErr := url.Parse(endpoint)
		if parseErr != nil {
			return "", false, parseErr
		}
		host := region + "." + parsed.Host
		if parsed.Scheme != "" {
			return parsed.Scheme + "://" + host, false, nil
		}
		return "https://" + host, false, nil
	}
	return "https://" + region + "." + endpoint, false, nil
}

func (c *S3Client) objectURL(key string, forDelete bool) (string, error) {
	vars := c.vars()
	bucket := vars.Get("S3_BUCKET")
	if bucket == "" {
		return "", errors.New("S3 bucket is not configured")
	}
	base, pathStyle, err := c.endpoint()
	if err != nil {
		return "", err
	}
	if pathStyle {
		target := base + "/" + awsURIEscape(bucket, false) + "/" + awsURIEscape(key, true)
		if forDelete {
			target += "?delete"
		}
		return target, nil
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	parsed.Host = bucket + "." + parsed.Host
	parsed.Path = "/" + key
	parsed.RawPath = ""
	if forDelete {
		parsed.RawQuery = "delete"
	}
	return parsed.String(), nil
}

func awsURIEscape(value string, keepSlash bool) string {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') ||
			ch == '_' || ch == '-' || ch == '~' || ch == '.' || (keepSlash && ch == '/') {
			out.WriteByte(ch)
			continue
		}
		fmt.Fprintf(&out, "%%%02X", ch)
	}
	return out.String()
}

func canonicalQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		vals := values[key]
		sort.Strings(vals)
		for _, value := range vals {
			parts = append(parts, awsURIEscape(key, false)+"="+awsURIEscape(value, false))
		}
	}
	return strings.Join(parts, "&")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (c *S3Client) sign(req *http.Request, body []byte) error {
	vars := c.vars()
	region := vars.Get("S3_REGION")
	accessKey := vars.Get("S3_ACCESS_KEY")
	secretKey := vars.Get("S3_SECRET_KEY")
	if region == "" || accessKey == "" || secretKey == "" {
		return errors.New("S3 credentials or region are not configured")
	}
	now := c.now()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := sha256Hex(body)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	canonicalHeadersMap := map[string]string{"host": req.URL.Host}
	for name, values := range req.Header {
		lower := strings.ToLower(name)
		if lower == "authorization" || lower == "user-agent" {
			continue
		}
		normalized := make([]string, 0, len(values))
		for _, value := range values {
			normalized = append(normalized, strings.Join(strings.Fields(value), " "))
		}
		canonicalHeadersMap[lower] = strings.Join(normalized, ",")
	}
	names := make([]string, 0, len(canonicalHeadersMap))
	for name := range canonicalHeadersMap {
		names = append(names, name)
	}
	sort.Strings(names)
	var canonicalHeaders strings.Builder
	for _, name := range names {
		canonicalHeaders.WriteString(name)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(canonicalHeadersMap[name])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(names, ";")
	canonicalURI := req.URL.EscapedPath()
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery(req.URL.RawQuery),
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")
	scope := dateStamp + "/" + region + "/s3/aws4_request"
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
	signingKey := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	signingKey = hmacSHA256(signingKey, region)
	signingKey = hmacSHA256(signingKey, "s3")
	signingKey = hmacSHA256(signingKey, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+accessKey+"/"+scope+
		", SignedHeaders="+signedHeaders+", Signature="+signature)
	return nil
}

func (c *S3Client) do(ctx context.Context, req *http.Request, body []byte) (*http.Response, error) {
	if c == nil || c.Doer == nil {
		return nil, errors.New("S3 HTTP client is not configured")
	}
	ctx = ensureContext(ctx)
	req = req.WithContext(ctx)
	if err := c.sign(req, body); err != nil {
		return nil, err
	}
	response, err := c.Doer.Do(req)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("S3 request returned no response")
	}
	return response, nil
}

// PublicObjectURL ports getS3PublicObjectUrl.
func (c *S3Client) PublicObjectURL(key string) string {
	vars := c.vars()
	if publicURL := vars.Get("S3_PUBLIC_URL"); publicURL != "" {
		return publicURL + "/" + key
	}
	bucket := vars.Get("S3_BUCKET")
	region := vars.Get("S3_REGION")
	endpoint := vars.Get("S3_ENDPOINT")
	return "https://" + bucket + "." + region + "." + endpoint + "/" + key
}

// PutObject uploads one object with ACL and cache-control headers.
func (c *S3Client) PutObject(ctx context.Context, key string, body []byte, contentType, acl, cacheControl string) error {
	target, err := c.objectURL(key, false)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPut, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if acl != "" {
		req.Header.Set("X-Amz-Acl", acl)
	}
	if cacheControl != "" {
		req.Header.Set("Cache-Control", cacheControl)
	}
	response, err := c.do(ctx, req, body)
	if err != nil {
		return err
	}
	if response.Body != nil {
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64*1024))
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("S3 PutObject failed: HTTP %d", response.StatusCode)
	}
	return nil
}

type deleteObjectsXML struct {
	XMLName xml.Name          `xml:"Delete"`
	Objects []deleteObjectXML `xml:"Object"`
	Quiet   bool              `xml:"Quiet"`
}

type deleteObjectXML struct {
	Key string `xml:"Key"`
}

type deleteResultXML struct {
	XMLName xml.Name `xml:"DeleteResult"`
	Errors  []struct {
		Key     string `xml:"Key"`
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	} `xml:"Error"`
}

// DeleteObjects deletes one batch of keys and returns any per-key errors.
func (c *S3Client) DeleteObjects(ctx context.Context, keys []string) (*DeleteObjectsResult, error) {
	vars := c.vars()
	bucket := vars.Get("S3_BUCKET")
	if bucket == "" {
		return nil, errors.New("S3 bucket is not configured")
	}
	base, pathStyle, endpointErr := c.endpoint()
	if endpointErr != nil {
		return nil, endpointErr
	}
	var target string
	if pathStyle {
		target = base + "/" + awsURIEscape(bucket, false) + "?delete"
	} else {
		parsed, parseErr := url.Parse(base)
		if parseErr != nil {
			return nil, parseErr
		}
		parsed.Host = bucket + "." + parsed.Host
		parsed.Path = "/"
		parsed.RawQuery = "delete"
		target = parsed.String()
	}
	payload := deleteObjectsXML{Objects: make([]deleteObjectXML, 0, len(keys)), Quiet: true}
	for _, key := range keys {
		payload.Objects = append(payload.Objects, deleteObjectXML{Key: key})
	}
	body, err := xml.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/xml")
	digest := md5.Sum(body)
	req.Header.Set("Content-MD5", base64.StdEncoding.EncodeToString(digest[:]))
	response, err := c.do(ctx, req, body)
	if err != nil {
		return nil, err
	}
	if response.Body == nil {
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return nil, fmt.Errorf("S3 DeleteObjects failed: HTTP %d", response.StatusCode)
		}
		return &DeleteObjectsResult{}, nil
	}
	defer response.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if readErr != nil {
		return nil, readErr
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("S3 DeleteObjects failed: HTTP %d", response.StatusCode)
	}
	result := &DeleteObjectsResult{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return result, nil
	}
	var parsed deleteResultXML
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	for _, item := range parsed.Errors {
		result.Errors = append(result.Errors, map[string]any{
			"Key": item.Key, "Code": item.Code, "Message": item.Message,
		})
	}
	return result, nil
}
