package twitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// maxBodyBytes bounds every Twitch response read into memory.
const maxBodyBytes = 16 << 20

// Response is a fully read Twitch response.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// OK is response.ok (2xx).
func (r *Response) OK() bool { return r != nil && r.Status >= 200 && r.Status <= 299 }

// Decode parses the JSON body (response.json()).
func (r *Response) Decode(v any) error {
	if r == nil {
		return errors.New("twitch: no response")
	}
	return json.Unmarshal(r.Body, v)
}

// Problem is Twitch's error body {error, status, message}.
type Problem struct {
	Error   string
	Status  int
	Message string
}

// Problem decodes the error fields; non-string or missing fields stay empty.
// The error is set when the body is not JSON, like response.json() throwing.
func (r *Response) Problem() (Problem, error) {
	var body any
	if err := r.Decode(&body); err != nil {
		return Problem{}, err
	}
	obj, _ := body.(map[string]any)
	var p Problem
	p.Error, _ = stringValue(obj["error"])
	p.Message, _ = stringValue(obj["message"])
	if n, ok := obj["status"].(float64); ok {
		p.Status = int(n)
	}
	return p, nil
}

// do sends one request through env.HTTP and reads the whole body.
func (c *Client) do(ctx context.Context, method, rawURL string, header http.Header, body []byte, timeout time.Duration) (*Response, error) {
	if c.env == nil || c.env.HTTP == nil {
		return nil, errors.New("twitch: HTTP client is not configured")
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, err
	}
	for k, values := range header {
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	res, err := c.env.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", method, err)
	}
	if len(data) > maxBodyBytes {
		return nil, fmt.Errorf("%s response is larger than %d bytes", method, maxBodyBytes)
	}
	return &Response{Status: res.StatusCode, Header: res.Header, Body: data}, nil
}
