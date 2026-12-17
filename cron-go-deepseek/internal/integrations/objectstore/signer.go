package objectstore

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	emptyPayloadSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	s3Service          = "s3"
	aws4Algorithm      = "AWS4-HMAC-SHA256"
	aws4Terminator     = "aws4_request"
)

const hexDigits = "0123456789ABCDEF"

// awsURIEncode encodes a UTF-8 string with the AWS RFC 3986 rules. It always
// operates on UTF-8 bytes (never UTF-16 code units) and leaves unreserved
// characters untouched; slash is kept only when encodeSlash is false.
func awsURIEncode(value string, encodeSlash bool) string {
	var builder strings.Builder
	for index := 0; index < len(value); index++ {
		char := value[index]
		if (char >= 'A' && char <= 'Z') || (char >= 'a' && char <= 'z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' || char == '.' || char == '~' {
			builder.WriteByte(char)
			continue
		}
		if char == '/' && !encodeSlash {
			builder.WriteByte(char)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(hexDigits[char>>4])
		builder.WriteByte(hexDigits[char&0x0f])
	}
	return builder.String()
}

func canonicalHeaderValue(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	return strings.Join(strings.Fields(trimmed), " ")
}

func hmacSHA256(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// signRequest adds x-amz-date, x-amz-content-sha256 and the SigV4 Authorization
// header to req. The payload hash is the lowercase hex SHA-256 of the request
// body (emptyPayloadSHA256 for GET/DELETE).
func signRequest(req *http.Request, payloadHash, region, accessKey, secretKey string, now time.Time) {
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	utc := now.UTC()
	amzDate := utc.Format("20060102T150405Z")
	date := utc.Format("20060102")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)

	headers := make(map[string]string, len(req.Header)+1)
	for name, values := range req.Header {
		lower := strings.ToLower(name)
		if lower == "authorization" {
			continue
		}
		normalized := make([]string, 0, len(values))
		for _, value := range values {
			normalized = append(normalized, canonicalHeaderValue(value))
		}
		headers[lower] = strings.Join(normalized, ",")
	}
	host := req.Host
	if host == "" && req.URL != nil {
		host = req.URL.Host
	}
	headers["host"] = canonicalHeaderValue(host)

	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)

	var canonicalHeaders strings.Builder
	for _, name := range names {
		canonicalHeaders.WriteString(name)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(headers[name])
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(names, ";")

	canonicalURI := "/"
	query := ""
	if req.URL != nil {
		if escaped := req.URL.EscapedPath(); escaped != "" {
			canonicalURI = escaped
		}
		query = req.URL.RawQuery
	}
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	canonicalRequest := method + "\n" + canonicalURI + "\n" + query + "\n" +
		canonicalHeaders.String() + "\n" + signedHeaders + "\n" + payloadHash
	scope := date + "/" + region + "/" + s3Service + "/" + aws4Terminator
	stringToSign := aws4Algorithm + "\n" + amzDate + "\n" + scope + "\n" + sha256Hex(canonicalRequest)

	signingKey := hmacSHA256([]byte("AWS4"+secretKey), date)
	signingKey = hmacSHA256(signingKey, region)
	signingKey = hmacSHA256(signingKey, s3Service)
	signingKey = hmacSHA256(signingKey, aws4Terminator)
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	req.Header.Set("Authorization", aws4Algorithm+" Credential="+accessKey+"/"+scope+
		", SignedHeaders="+signedHeaders+", Signature="+signature)
}
