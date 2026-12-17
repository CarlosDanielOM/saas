package functions

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"dimacron/internal/ast"
	"dimacron/internal/doc"
	"dimacron/internal/twitch"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func (s ttsService) baseURL() string {
	v := s.env.Vars
	if base := v.Get("INTERNAL_API_URL"); base != "" {
		return strings.TrimRight(base, "/")
	}
	if v.Get("NODE_ENV") == "production" {
		return "http://dima-server:3000"
	}
	if v.Get("ENVIRONMENT") == "production" {
		return "https://api.domdimabot.com"
	}
	return "http://localhost:3000"
}

// A lost response may already have queued audio or advanced playback.
// Never replay these requests or follow redirects with the owner's token.
func (s ttsService) request(c *ast.Call, suffix string, token twitch.Secret, payload any) (int, bson.D) {
	ctx, cancel := context.WithTimeout(c.Ctx, 10*time.Second)
	defer cancel()
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		data, err := doc.Marshal(payload)
		if err != nil {
			return 0, nil
		}
		method, body = http.MethodPost, bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL()+"/speech/"+url.PathEscape(c.Exec.BroadcasterID)+suffix, body)
	if err != nil {
		return 0, nil
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Header.Set("Cache-Control", "no-cache")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token.Reveal())
	}
	response, err := s.env.HTTP.Do(req)
	if err != nil {
		return 0, nil
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return response.StatusCode, nil
	}
	result, err := doc.ParseObject(data)
	if err != nil {
		return response.StatusCode, nil
	}
	return response.StatusCode, result
}

func (s ttsService) queue(c *ast.Call, payload any) ttsFailure {
	status, data := s.request(c, "", "", payload)
	msg, code := doc.String(data, "message"), doc.String(data, "code")
	switch {
	case status == 0:
		return ttsFailure{message: "Internal server error"}
	case status < 200 || status > 299:
		if msg == "" {
			msg = "Error al enviar mensaje"
		}
		return ttsFailure{status, code, msg}
	case data == nil:
		return ttsFailure{status: status, message: "Invalid response from speech service"}
	case doc.Truthy(doc.Get(data, "error")):
		if msg == "" {
			msg = "Invalid response from speech service"
		}
		return ttsFailure{int(doc.Int(data, "status")), code, msg}
	}
	return ttsFailure{}
}

func (s ttsService) manage(c *ast.Call, name string) ast.Value {
	fail := func(message string) ast.Value {
		switch name {
		case "tts.connected":
			return false
		case "tts.queue.length":
			return float64(-1)
		}
		return "Error: " + message
	}
	if len(c.Args) > 0 {
		if name == "tts.connected" || name == "tts.queue.length" {
			return fail("")
		}
		return "Usage: $(" + name + ")"
	}
	reading := name == "tts.status" || name == "tts.connected" || name == "tts.queue.length"
	if c.Exec.Platform != "twitch" {
		if reading {
			return fail("TTS status currently requires a Twitch channel")
		}
		return fail("TTS controls currently require a Twitch channel")
	}
	suffix, temporary, fallback := "/status", "TTS status is temporarily unavailable", "Unable to read TTS status"
	var payload any
	if !reading {
		suffix, temporary, fallback = "/control", "TTS controls are temporarily unavailable", "TTS control failed"
		payload = map[string]string{"action": strings.TrimPrefix(name, "tts.")}
	}
	token, err := s.token(c.Ctx, c.Exec.BroadcasterID, "")
	if err != nil || token == "" {
		return fail("Reconnect the channel owner’s account in the dashboard")
	}
	status, body := s.request(c, suffix, token, payload)
	if body == nil {
		return fail(temporary)
	}
	if msg := doc.String(body, "message"); msg != "" {
		fallback = msg
	}
	if status < 200 || status > 299 || doc.Truthy(doc.Get(body, "error")) {
		return fail(fallback)
	}
	if !reading {
		return ""
	}
	data := doc.Get(body, "data")
	connected, ok1 := doc.Get(data, "connected").(bool)
	playing, ok2 := doc.Get(data, "playing").(bool)
	preparing, ok3 := doc.Get(data, "preparing").(bool)
	n, ok4 := doc.Get(data, "queueLength").(float64)
	if !ok1 || !ok2 || !ok3 || !ok4 || n < 0 || n > 9007199254740991 || math.Trunc(n) != n {
		return fail(fallback)
	}
	if name == "tts.connected" {
		return connected
	}
	if name == "tts.queue.length" {
		return n
	}
	state, connection := "idle", "disconnected"
	if connected {
		connection = "connected"
	}
	switch {
	case playing:
		state = "playing"
	case preparing:
		state = "preparing"
	case n > 0:
		state = "waiting"
	}
	return fmt.Sprintf("TTS: %s · %s · %s queued", connection, state, doc.FormatNumber(n))
}
