package httpx

import (
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"dimacron/internal/platform"
)

const (
	// DefaultTimeout is the whole-request timeout used by New(env) when the
	// caller has not set a per-request context deadline. It matches the 30 s
	// default used by the TS retry/fetch helper.
	DefaultTimeout = 30 * time.Second

	// Explicit transport timeouts. They apply even when NewClient(0) leaves
	// the whole-request timeout to each caller's context.
	DefaultDialTimeout           = 10 * time.Second
	DefaultTLSHandshakeTimeout   = 10 * time.Second
	DefaultResponseHeaderTimeout = 60 * time.Second
	DefaultIdleConnTimeout       = 90 * time.Second

	maxRedirects = 10
)

var _ platform.Doer = (*Client)(nil)

// Client is the shared bounded HTTP transport. It implements platform.Doer.
type Client struct {
	httpClient *http.Client
	timeout    time.Duration
	vars       platform.Vars
	metrics    platform.Metrics
	rand       io.Reader
	now        func() time.Time
	newTimer   timerFactory
}

type osVars struct{}

func (osVars) Get(key string) string { return os.Getenv(key) }

func (osVars) Lookup(key string) (string, bool) { return os.LookupEnv(key) }

// New builds the shared client for a worker environment. It copies env.Vars
// and env.Metrics, uses DefaultTimeout, and falls back to the process
// environment for vars when env is nil.
func New(env *platform.Env) *Client {
	client := NewClient(DefaultTimeout)
	if env != nil {
		if env.Vars != nil {
			client.vars = env.Vars
		}
		if env.Metrics != nil {
			client.metrics = env.Metrics
		}
	}
	return client
}

// NewClient builds a bounded stdlib HTTP client with the supplied whole-request
// timeout (zero leaves the timeout to callers' contexts, matching http.Client).
// It reads SECRET_KEY and KOKORO_TTS_URL from the process environment; New
// replaces that source with platform.Env.Vars.
func NewClient(timeout time.Duration) *Client {
	if timeout < 0 {
		timeout = 0
	}
	client := &Client{
		timeout:  timeout,
		vars:     osVars{},
		rand:     rand.Reader,
		now:      time.Now,
		newTimer: realTimerFactory,
	}
	client.httpClient = &http.Client{
		Timeout:       timeout,
		Transport:     newTransport(),
		CheckRedirect: client.checkRedirect,
	}
	return client
}

func newTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   DefaultDialTimeout,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   10,
		IdleConnTimeout:       DefaultIdleConnTimeout,
		TLSHandshakeTimeout:   DefaultTLSHandshakeTimeout,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: DefaultResponseHeaderTimeout,
	}
}

func (c *Client) timerFactory() timerFactory {
	if c.newTimer != nil {
		return c.newTimer
	}
	return realTimerFactory
}

func (c *Client) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// Do sends req, records one provider-labelled http_client observation (unless
// the target is dima-analytics), injects the signed internal trace headers for
// internal-api targets, bounds the response body, and enforces safe redirects.
func (c *Client) Do(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("httpx: nil request")
	}
	ctx := req.Context()
	provider, observe := c.providerForURL(req.URL)
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}

	if !observe {
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return resp, err
		}
		return c.wrapResponse(ctx, resp), nil
	}

	spanCtx, span, parentID := c.beginHTTPClientSpan(ctx)
	outgoing := req.Clone(spanCtx)
	c.attachTraceHeaders(outgoing, provider, span)

	started := c.nowTime()
	resp, err := c.httpClient.Do(outgoing)
	elapsed := c.nowTime().Sub(started)
	outcome := "error"
	if err == nil && resp != nil {
		if resp.StatusCode >= 400 {
			outcome = "error"
		} else {
			outcome = strconv.Itoa(resp.StatusCode)
		}
	}
	c.observeHTTPClient(provider, method, elapsed, outcome, span.Channel)
	c.recordHTTPClientSpan(ctx, parentID, span, started, elapsed, provider, method, outcome)
	if err != nil {
		return resp, err
	}
	return c.wrapResponse(outgoing.Context(), resp), nil
}
