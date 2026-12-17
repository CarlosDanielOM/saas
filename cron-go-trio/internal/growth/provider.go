package growth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dimacron/internal/core"
)

const privateURL = "http://dima-growth:3212"
const envelope = `{"events":[]}`

var bearer = regexp.MustCompile(`^[!-~]{32,512}$`)

func credentials(vars core.Vars, commercial bool) (token, key string, err error) {
	url := vars.Get("GROWTH_URL")
	role, forbidden := "INGEST", "HMAC BUSINESS"
	if commercial {
		role, forbidden = "BUSINESS", "INGEST"
	}
	token = vars.Get("GROWTH_" + role + "_KEY")
	if token == "" && (commercial || url == "") {
		return "", "", nil
	}
	bad := url != privateURL || token == ""
	if commercial {
		key = vars.Get("GROWTH_HMAC_KEY")
		bad = bad || !bearer.MatchString(token) || len(key) < 32 || key == token
	}
	for _, other := range strings.Fields(forbidden + " ADMIN_READ READ ERASE PREFERENCES PRODUCT SIGNALS") {
		if vars.Get("GROWTH_"+other+"_KEY") != "" {
			bad = true
		}
	}
	if bad {
		return "", "", errors.New("invalid growth credentials")
	}
	return token, key, nil
}

func inactive() core.Runtime {
	return core.Runtime{Pass: func(context.Context) (core.Outcome, error) { return core.Outcome{}, nil }, Delay: func(*core.Outcome) time.Duration { return time.Minute }}
}

type reply struct {
	kind, code                   string
	accepted, duplicates, status int
}
type sender func(context.Context, []string) reply

func provider(httpClient core.HTTP, token string, commercial bool) sender {
	path, timeout := "/v1/events", 4*time.Second
	if commercial {
		path, timeout = "/v1/commercial/events", 5*time.Second
	}
	return func(ctx context.Context, bodies []string) reply {
		if len(bodies) == 0 {
			return reply{kind: "ok"}
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, privateURL+path, strings.NewReader(`{"events":[`+strings.Join(bodies, ",")+`]}`))
		if err != nil {
			return reply{kind: "retry", code: "internal"}
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := httpClient.Do(req)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || ctx.Err() == context.DeadlineExceeded {
				return reply{kind: "retry", code: "timeout"}
			}
			return reply{kind: "retry", code: "network"}
		}
		defer res.Body.Close()
		status := res.StatusCode
		code := "http_" + strconv.Itoa(status)
		switch status {
		case 200:
			data, err := io.ReadAll(io.LimitReader(res.Body, 65537))
			var ack map[string]any
			if err == nil && len(data) <= 65536 && json.Unmarshal(data, &ack) == nil {
				a, d := number(ack["accepted"]), number(ack["deduplicated"])
				if a >= 0 && d >= 0 && a+d == float64(len(bodies)) && float64(int(a)) == a && float64(int(d)) == d {
					return reply{kind: "ok", accepted: int(a), duplicates: int(d)}
				}
			}
			return reply{kind: "retry", code: "bad_ack"}
		case 400, 409, 413:
			return reply{kind: "rejected", status: status}
		case 401, 403:
			code = "unauthorized"
		}
		if status == 408 || status == 429 || status >= 500 {
			return reply{kind: "retry", code: code}
		}
		return reply{kind: "halt", code: code}
	}
}

// Limit the exact UTF-8 envelope, including commas and brackets.
func chunks[T any](items []T, body func(T) string) [][]T {
	var out [][]T
	start, n := 0, len(envelope)
	for i, item := range items {
		size := len(body(item))
		if i > start && (i-start >= 100 || n+size+1 > 65536) {
			out = append(out, items[start:i])
			start, n = i, len(envelope)
		}
		if i > start {
			n++
		}
		n += size
	}
	if start < len(items) {
		out = append(out, items[start:])
	}
	return out
}
