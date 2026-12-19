package core

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type httpService struct {
	env    *Env
	client *http.Client
}

func httpProvider(v Vars, u *url.URL) string {
	if raw := v.Get("KOKORO_TTS_URL"); raw != "" {
		if kokoro, err := url.Parse(raw); err == nil && kokoro.Host == u.Host {
			return "kokoro"
		}
	}
	switch u.Hostname() {
	case "api.twitch.tv":
		return "twitch"
	case "api.minimax.io":
		return "minimax"
	case "openrouter.ai":
		return "openrouter"
	case "dima-server", "127.0.0.1":
		return "internal-api"
	}
	if strings.Contains(u.Hostname(), "qdrant") {
		return "qdrant"
	}
	return "external"
}

func (h *httpService) Do(req *http.Request) (*http.Response, error) {
	if h.env.HasArg("--dry-run") {
		if req != nil && req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrDryRun
	}
	if req.URL == nil || req.URL.Hostname() == "dima-analytics" {
		return h.client.Do(req)
	}
	provider := httpProvider(h.env.Vars, req.URL)
	start := h.env.Clock.Now()
	tr := childTrace(req.Context())
	if provider == "internal-api" {
		if key := h.env.Vars.Get("SECRET_KEY"); key != "" {
			if tr.id == "" {
				tr = newTrace()
			}
			flag := "00"
			if tr.sampled {
				flag = "01"
			}
			value := "00-" + tr.id + "-" + tr.span + "-" + flag
			mac := hmac.New(sha256.New, []byte(key))
			mac.Write([]byte(value))
			req = req.Clone(req.Context())
			if req.Header == nil {
				req.Header = make(http.Header)
			}
			req.Header.Set("traceparent", value)
			req.Header.Set("x-observability-signature", hex.EncodeToString(mac.Sum(nil)))
		}
	}
	res, err := h.client.Do(req)
	outcome := "error"
	if err == nil && res.StatusCode < 400 {
		outcome = strconv.Itoa(res.StatusCode)
	}
	method := req.Method
	if method == "" {
		method = "GET"
	}
	recordSpan(h.env, "http_client", provider+" "+method, outcome, start, h.env.Clock.Now().Sub(start), tr)
	return res, err
}
