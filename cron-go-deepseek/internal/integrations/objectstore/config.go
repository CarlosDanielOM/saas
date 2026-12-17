// Package objectstore is the native-Go S3-compatible storage client used by
// the cron workers. It ports the exported behavior of
// dimabot/src/utils/s3.ts: SigV4 signed GET/PUT/DELETE requests, path-style
// endpoints for S3-compatible test stores, virtual-hosted endpoints otherwise,
// bounded downloads, immutable public media variants and never-throwing batch
// deletion.
package objectstore

import (
	"errors"
	"net/url"
	"strings"

	"dimacron/internal/platform"
)

// Config is the resolved S3 environment contract from utils/s3.ts.
type Config struct {
	Region         string
	EndpointURL    string
	Endpoint       string
	AccessKey      string
	SecretKey      string
	Bucket         string
	PublicURL      string
	ForcePathStyle bool
}

// LoadConfig validates and resolves the S3 environment variables. S3_ENDPOINT_URL
// is the full URL (with path-style buckets) for S3-compatible stores; without
// it the client uses https://<region>.<endpoint> and virtual-hosted buckets.
func LoadConfig(vars platform.Vars) (Config, error) {
	if vars == nil {
		return Config{}, errors.New("S3 configuration is unavailable")
	}
	region := vars.Get("S3_REGION")
	endpointURL := vars.Get("S3_ENDPOINT_URL")
	endpoint, endpointSet := vars.Lookup("S3_ENDPOINT")
	accessKey := vars.Get("S3_ACCESS_KEY")
	secretKey := vars.Get("S3_SECRET_KEY")
	bucket := vars.Get("S3_BUCKET")
	publicURL := vars.Get("S3_PUBLIC_URL")
	if region == "" || accessKey == "" || secretKey == "" || bucket == "" {
		return Config{}, errors.New("S3_REGION, S3_ACCESS_KEY, S3_SECRET_KEY, and S3_BUCKET must be set")
	}
	if endpointURL == "" && endpoint == "" {
		return Config{}, errors.New("S3_ENDPOINT_URL or S3_ENDPOINT must be set")
	}
	if _, err := endpointURLFor(region, endpointURL, endpoint); err != nil {
		return Config{}, err
	}
	if publicURL == "" {
		// s3.ts builds the public URL from S3_PUBLIC_URL or
		// `https://${BUCKET}.${S3_REGION}.${S3_ENDPOINT}`. JavaScript
		// interpolates an unset S3_ENDPOINT as "undefined"; path-style
		// S3_ENDPOINT_URL deployments (including the media-optimize check)
		// often omit it. Do not reject startup for that case.
		endpointPart := endpoint
		if !endpointSet {
			endpointPart = "undefined"
		}
		publicURL = "https://" + bucket + "." + region + "." + endpointPart
	}
	return Config{
		Region:         region,
		EndpointURL:    endpointURL,
		Endpoint:       endpoint,
		AccessKey:      accessKey,
		SecretKey:      secretKey,
		Bucket:         bucket,
		PublicURL:      publicURL,
		ForcePathStyle: endpointURL != "",
	}, nil
}

func endpointURLFor(region, endpointURL, endpoint string) (*url.URL, error) {
	raw := endpointURL
	if raw == "" {
		raw = "https://" + region + "." + endpoint
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, errors.New("S3 endpoint is not a valid URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("S3 endpoint must use http or https")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("S3 endpoint must not include credentials, a query, or a fragment")
	}
	return parsed, nil
}

func encodeS3PathPart(value string) string {
	// Slashes in a bucket name are never valid; encoding them keeps the
	// path-style bucket segment separate from the object key.
	return awsURIEncode(value, true)
}

func encodeS3Key(key string) string {
	return awsURIEncode(key, false)
}

func joinS3Path(basePath, first, second string) string {
	var builder strings.Builder
	builder.WriteString(basePath)
	if first != "" {
		builder.WriteByte('/')
		builder.WriteString(first)
	}
	if second != "" {
		builder.WriteByte('/')
		builder.WriteString(second)
	}
	return builder.String()
}
