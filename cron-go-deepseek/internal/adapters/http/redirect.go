package httpx

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
)

var crossOriginSafeHeaders = map[string]struct{}{
	"Accept":              {},
	"Accept-Encoding":     {},
	"Accept-Language":     {},
	"Cache-Control":       {},
	"Content-Language":    {},
	"Content-Type":        {},
	"If-Match":            {},
	"If-Modified-Since":   {},
	"If-None-Match":       {},
	"If-Range":            {},
	"If-Unmodified-Since": {},
	"Range":               {},
	"User-Agent":          {},
}

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if requestOptionsFromContext(req.Context()).manualRedirect {
		return http.ErrUseLastResponse
	}
	if len(via) >= maxRedirects {
		return errors.New("httpx: stopped after 10 redirects")
	}
	if len(via) == 0 {
		return nil
	}
	if !sameOrigin(via[0].URL, req.URL) {
		if replaysRequestBody(req, via) {
			return errors.New("httpx: refusing cross-origin redirect that replays request body")
		}
		stripCrossOriginCredentials(req)
	}
	return nil
}

// replaysRequestBody detects 307/308-style redirects that preserve the method
// and resend the original body. Go points a 307/308 redirect at the same
// method with a readable body; 301/302/303 turn POST into a bodyless GET.
func replaysRequestBody(req *http.Request, via []*http.Request) bool {
	if hasRequestBody(req) {
		return true
	}
	if len(via) == 0 {
		return false
	}
	previous := via[len(via)-1]
	if previous == nil || req == nil || req.Method != previous.Method {
		return false
	}
	if req.Response != nil && req.Response.StatusCode != http.StatusTemporaryRedirect &&
		req.Response.StatusCode != http.StatusPermanentRedirect {
		return false
	}
	return hasRequestBody(previous)
}

func hasRequestBody(req *http.Request) bool {
	if req == nil {
		return false
	}
	if req.GetBody != nil {
		return true
	}
	if req.Body != nil && req.Body != http.NoBody {
		return true
	}
	return req.ContentLength != 0
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && canonicalURLHost(a) == canonicalURLHost(b)
}

// stripCrossOriginCredentials removes every header that is not a plain content
// or caching header when a redirect changes scheme or host. This drops
// Authorization, Proxy-Authorization, Cookie, API keys, custom provider
// tokens and the internal trace headers in one allowlist step.
func stripCrossOriginCredentials(req *http.Request) {
	if req == nil {
		return
	}
	if req.URL != nil {
		req.URL.User = nil
	}
	if req.Header == nil {
		return
	}
	for key := range req.Header {
		if _, ok := crossOriginSafeHeaders[http.CanonicalHeaderKey(key)]; !ok {
			delete(req.Header, key)
		}
	}
}
