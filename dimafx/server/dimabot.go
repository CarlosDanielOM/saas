package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// dimabot calls the main API's internal DimaFX routes.
type dimabot struct {
	internal, public, token string
	http                    *http.Client
}

// reply is the API's JSON answer; its values are handed on untouched.
type reply struct {
	status int
	fields object
}

func (r reply) failed() bool { return truthy(r.fields["error"]) }

func (r reply) code() string {
	var code string
	_ = json.Unmarshal(r.fields["code"], &code)
	return code
}

func failure(status int, message string) reply {
	text, _ := json.Marshal(message)
	return reply{status, object{"error": json.RawMessage("true"), "message": text}}
}

func truthy(raw json.RawMessage) bool {
	switch string(raw) {
	case "", "null", "false", "0", `""`:
		return false
	}
	return true
}

// repeatable says whether a call may go out a second time, to the public API, after the internal one failed.
type repeatable bool

const (
	// once: an ambiguous failure may already have taken credits or a saved copy.
	once repeatable = false
	// retryable: reads, and purchases the API recognizes by their Twitch transaction.
	retryable repeatable = true
)

func (d *dimabot) call(method, path string, body any, again repeatable) reply {
	if d.token == "" {
		return failure(http.StatusServiceUnavailable, "DimaFX service token is not configured")
	}
	var content []byte
	if body != nil {
		var err error
		if content, err = json.Marshal(body); err != nil {
			return failure(http.StatusInternalServerError, "Internal server error")
		}
	}
	first := d.send(d.internal, method, path, content)
	if !first.failed() || first.status < 500 || again == once {
		return first
	}
	log.Printf("DimaFX internal API failed (status %d), falling back to the public API: %s", first.status, path)
	return d.send(d.public, method, path, content)
}

// send makes one attempt. Its deadline is its own: a viewer closing the panel must not cancel a purchase.
func (d *dimabot) send(base, method, path string, content []byte) reply {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var body io.Reader
	if content != nil {
		body = bytes.NewReader(content)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return unreachable(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dimafx-Service-Token", d.token)
	req.Header.Set("User-Agent", "dimafx-server")
	res, err := d.http.Do(req)
	if err != nil {
		return unreachable(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return unreachable(err)
	}
	var fields object
	if json.Unmarshal(data, &fields) != nil {
		status := res.StatusCode
		if status < 400 {
			// An unreadable success settles nothing, and the panel drops a paid receipt on anything below 500.
			status = http.StatusBadGateway
		}
		return failure(status, "Invalid API response")
	}
	if fields == nil {
		fields = object{}
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		if !truthy(fields["error"]) {
			fields["error"] = json.RawMessage("true")
		}
	}
	return reply{res.StatusCode, fields}
}

// unreachable logs the cause without the address (it holds viewer IDs) and tells the viewer nothing internal.
func unreachable(err error) reply {
	if wrapped := (*url.Error)(nil); errors.As(err, &wrapped) {
		err = wrapped.Err
	}
	log.Printf("DimaFX API request failed: %v", err)
	return failure(http.StatusServiceUnavailable, "fetch failed")
}

// encodeURIComponent escapes one path segment exactly as the API's other callers do.
func encodeURIComponent(text string) string {
	const hex = "0123456789ABCDEF"
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', strings.IndexByte("-_.!~*'()", c) >= 0:
			out.WriteByte(c)
		default:
			out.Write([]byte{'%', hex[c>>4], hex[c&15]})
		}
	}
	return out.String()
}
