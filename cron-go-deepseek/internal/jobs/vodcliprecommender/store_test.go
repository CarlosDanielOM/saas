package vodcliprecommender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"

	"dimacron/internal/clips"
	"dimacron/internal/platform"
)

type capturedEmailRequest struct {
	header http.Header
	body   []byte
}

func TestSendRenderedEmailUsesPersistedPayloadIdempotencyAndUTF8(t *testing.T) {
	requests := make([]capturedEmailRequest, 0, 2)
	env := &platform.Env{
		Vars: platform.MapVars{
			"RESEND_API_KEY":  "re_key",
			"RESEND_BASE_URL": "http://resend.fixture",
			"EMAIL_FROM":      "Default <default@example.test>",
		},
		HTTP: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("read request body: %v", err)
			}
			requests = append(requests, capturedEmailRequest{header: req.Header.Clone(), body: body})
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     http.StatusText(http.StatusOK),
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"id":"email_1"}`)),
			}, nil
		}),
	}
	s := &store{env: env}
	payload := &clips.NotificationPayload{
		From:    "Clips <clips@example.com>",
		To:      []string{"original-ñ😀@example.test"},
		Subject: "Asunto ñ😀",
		HTML:    "<p>HTML guardado ñ😀</p>",
		Text:    "Texto guardado ñ😀\nsegunda línea",
	}
	idempotencyKey := "clip-recommendation-complete:queue-job-123"
	for attempt := 0; attempt < 2; attempt++ {
		result, err := s.sendRenderedEmail(context.Background(), payload, idempotencyKey)
		if err != nil || result.Error || result.Message != "Email sent successfully" {
			t.Fatalf("attempt %d result = %#v, %v", attempt, result, err)
		}
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	for index, request := range requests {
		if request.header.Get("Idempotency-Key") != idempotencyKey {
			t.Fatalf("request %d idempotency header = %q", index, request.header.Get("Idempotency-Key"))
		}
		if request.header.Get("Authorization") != "Bearer re_key" {
			t.Fatalf("request %d authorization = %q", index, request.header.Get("Authorization"))
		}
		if !bytes.Contains(request.body, []byte("Texto guardado ñ😀")) || bytes.Contains(request.body, []byte(`\u`)) {
			t.Fatalf("request %d body lost or escaped UTF-8: %s", index, string(request.body))
		}
		var body struct {
			From    string   `json:"from"`
			To      []string `json:"to"`
			Subject string   `json:"subject"`
			HTML    string   `json:"html"`
			Text    string   `json:"text"`
		}
		if err := json.Unmarshal(request.body, &body); err != nil {
			t.Fatalf("request %d decode: %v", index, err)
		}
		if body.From != payload.From || body.Subject != payload.Subject || body.HTML != payload.HTML || body.Text != payload.Text {
			t.Fatalf("request %d body = %#v", index, body)
		}
		if len(body.To) != 1 || body.To[0] != payload.To[0] {
			t.Fatalf("request %d to = %#v", index, body.To)
		}
	}
	missing, err := s.sendRenderedEmail(context.Background(), &clips.NotificationPayload{
		From: "Clips <clips@example.com>", Subject: "s", HTML: "<p>x</p>",
	}, idempotencyKey)
	if err != nil || !missing.Error || missing.Message != "No recipient email provided" || len(requests) != 2 {
		t.Fatalf("missing recipient = %#v, %v, requests=%d", missing, err, len(requests))
	}
}

func TestSendRenderedEmailReturnsProviderErrorWithoutThrowing(t *testing.T) {
	env := &platform.Env{
		Vars: platform.MapVars{"RESEND_API_KEY": "re_key", "RESEND_BASE_URL": "http://resend.fixture"},
		HTTP: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusUnprocessableEntity,
				Status:     http.StatusText(http.StatusUnprocessableEntity),
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"message":"Invalid key ñ😀"}`)),
			}, nil
		}),
	}
	s := &store{env: env}
	result, err := s.sendRenderedEmail(context.Background(), &clips.NotificationPayload{
		From:    "Clips <clips@example.com>",
		To:      []string{"original@example.test"},
		Subject: "s",
		HTML:    "<p>x</p>",
		Text:    "x",
	}, "clip-recommendation-complete:queue-job-123")
	if err != nil || !result.Error || result.Message != "Invalid key ñ😀" {
		t.Fatalf("provider error result = %#v, %v", result, err)
	}
}

type fakeRecoverRedis struct {
	redis.UniversalClient
	evalErr   error
	evalReply any
	evalCalls int
}

func (f *fakeRecoverRedis) Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd {
	f.evalCalls++
	cmd := redis.NewCmd(ctx)
	if f.evalErr != nil {
		cmd.SetErr(f.evalErr)
		return cmd
	}
	if f.evalReply != nil {
		cmd.SetVal(f.evalReply)
	}
	return cmd
}

func TestRedisClaimTransportRecoverOneTreatsRedisNilAsEmptyQueue(t *testing.T) {
	client := &fakeRecoverRedis{evalErr: redis.Nil}
	transport := &redisClaimTransport{
		client: client, lockKey: "lock-key", processingKey: "processing-key", queueKey: "queue-key",
	}
	payload, owns, err := transport.RecoverOne(context.Background(), "owner-ñ😀")
	if err != nil || !owns || payload != "" || client.evalCalls != 1 {
		t.Fatalf("redis.Nil recover = %q owns=%v err=%v calls=%d", payload, owns, err, client.evalCalls)
	}
}

func TestRedisClaimTransportRecoverOneMapsRepliesAndErrors(t *testing.T) {
	ctx := context.Background()
	redisFailure := errors.New("redis down")
	for _, tc := range []struct {
		name        string
		reply       any
		err         error
		wantPayload string
		wantOwns    bool
		wantErr     error
	}{
		{name: "ownership lost", reply: int64(-1), wantPayload: "", wantOwns: false},
		{name: "empty integer", reply: int64(0), wantPayload: "", wantOwns: true},
		{name: "nil reply", reply: nil, wantPayload: "", wantOwns: true},
		{name: "utf8 payload", reply: "payload-ñ😀", wantPayload: "payload-ñ😀", wantOwns: true},
		{name: "bytes payload", reply: []byte("payload-é"), wantPayload: "payload-é", wantOwns: true},
		{name: "redis error", err: redisFailure, wantPayload: "", wantOwns: false, wantErr: redisFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeRecoverRedis{evalErr: tc.err, evalReply: tc.reply}
			transport := &redisClaimTransport{
				client: client, lockKey: "lock-key", processingKey: "processing-key", queueKey: "queue-key",
			}
			payload, owns, err := transport.RecoverOne(ctx, "owner")
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if payload != tc.wantPayload || owns != tc.wantOwns {
				t.Fatalf("recover = %q owns=%v, want %q owns=%v", payload, owns, tc.wantPayload, tc.wantOwns)
			}
		})
	}
}
