package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Status:     http.StatusText(status),
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func decodeResendBody(t *testing.T, raw []byte) resendPayload {
	t.Helper()
	var payload resendPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode request body: %v (%s)", err, string(raw))
	}
	return payload
}

func TestSendSuccessPreservesMultibyteAndWireFields(t *testing.T) {
	var gotRequest *http.Request
	var gotBody []byte
	env := &platform.Env{
		Vars: platform.MapVars{
			"RESEND_API_KEY":    "re_test_ñ",
			"RESEND_BASE_URL":   "http://resend.fixture",
			"RESEND_USER_AGENT": "custom-agent/1.0",
			"EMAIL_FROM":        "DomDimaBot <from@example.test>",
		},
		HTTP: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			gotRequest = req
			var err error
			gotBody, err = io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("read request body: %v", err)
			}
			return jsonResponse(http.StatusOK, `{"id":"email_123"}`), nil
		}),
	}

	subject := "Asunto ñandú 😀"
	html := `<html><head><style>.x{color:red}</style></head><body><div data-skip-in-text="true">hidden-ñ😀</div><p>Hola ñ 😀 <a href="https://example.test/ñ">link</a></p></body></html>`
	if err := Send(context.Background(), env, "to-ñ😀@example.test", subject, html); err != nil {
		t.Fatalf("Send returned error: %v", err)
	}
	if gotRequest == nil {
		t.Fatal("expected HTTP request")
	}
	if gotRequest.Method != http.MethodPost {
		t.Fatalf("method = %s, want POST", gotRequest.Method)
	}
	if gotRequest.URL.String() != "http://resend.fixture/emails" {
		t.Fatalf("url = %s", gotRequest.URL.String())
	}
	if gotRequest.Header.Get("Authorization") != "Bearer re_test_ñ" {
		t.Fatalf("authorization = %q", gotRequest.Header.Get("Authorization"))
	}
	if gotRequest.Header.Get("User-Agent") != "custom-agent/1.0" {
		t.Fatalf("user-agent = %q", gotRequest.Header.Get("User-Agent"))
	}
	if gotRequest.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("content-type = %q", gotRequest.Header.Get("Content-Type"))
	}
	if _, ok := gotRequest.Context().Deadline(); !ok {
		t.Fatal("expected bounded request context deadline")
	}
	if !bytes.Contains(gotBody, []byte("Hola ñ 😀")) {
		t.Fatalf("request body did not preserve UTF-8: %s", string(gotBody))
	}
	if !bytes.Contains(gotBody, []byte(`<p>Hola`)) {
		t.Fatalf("request body HTML was HTML-escaped unexpectedly: %s", string(gotBody))
	}

	payload := decodeResendBody(t, gotBody)
	if payload.From != "DomDimaBot <from@example.test>" {
		t.Fatalf("from = %q", payload.From)
	}
	if len(payload.To) != 1 || payload.To[0] != "to-ñ😀@example.test" {
		t.Fatalf("to = %#v", payload.To)
	}
	if payload.Subject != subject {
		t.Fatalf("subject = %q", payload.Subject)
	}
	if payload.HTML != html {
		t.Fatalf("html = %q", payload.HTML)
	}
	if !strings.Contains(payload.Text, "Hola ñ 😀") || !strings.Contains(payload.Text, "link https://example.test/ñ") {
		t.Fatalf("text = %q", payload.Text)
	}
	if strings.Contains(payload.Text, "color:red") || strings.Contains(payload.Text, "<p>") || strings.Contains(payload.Text, "hidden-ñ😀") {
		t.Fatalf("plain text contains markup/style/hidden preview: %q", payload.Text)
	}
}

func TestSendMessagePersistsFromTextAndIdempotencyHeader(t *testing.T) {
	type capturedRequest struct {
		header http.Header
		body   []byte
	}
	requests := make([]capturedRequest, 0, 2)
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
			requests = append(requests, capturedRequest{header: req.Header.Clone(), body: body})
			return jsonResponse(http.StatusOK, `{"id":"email_1"}`), nil
		}),
	}
	text := "Texto persistido ñ😀\nsegunda línea"
	message := Message{
		From:           "Clips <clips@example.com>",
		Recipients:     []string{"to-ñ😀@example.test", "second@example.test"},
		Subject:        "Asunto ñ😀",
		HTML:           "<p>HTML distinto</p>",
		Text:           &text,
		IdempotencyKey: "clip-recommendation-complete:queue-job-123",
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := SendMessage(context.Background(), env, message); err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
	}
	if len(requests) != 2 {
		t.Fatalf("requests = %d", len(requests))
	}
	for index, request := range requests {
		if request.header.Get("Idempotency-Key") != message.IdempotencyKey {
			t.Fatalf("request %d idempotency header = %q", index, request.header.Get("Idempotency-Key"))
		}
		if request.header.Get("Authorization") != "Bearer re_key" {
			t.Fatalf("request %d authorization = %q", index, request.header.Get("Authorization"))
		}
		if !bytes.Contains(request.body, []byte("Texto persistido ñ😀")) || bytes.Contains(request.body, []byte(`\u`)) {
			t.Fatalf("request %d body escaped or lost UTF-8: %s", index, string(request.body))
		}
		payload := decodeResendBody(t, request.body)
		if payload.From != message.From || payload.Subject != message.Subject || payload.HTML != message.HTML ||
			payload.Text != text {
			t.Fatalf("request %d payload = %#v", index, payload)
		}
		if len(payload.To) != 2 || payload.To[0] != message.Recipients[0] || payload.To[1] != message.Recipients[1] {
			t.Fatalf("request %d recipients = %#v", index, payload.To)
		}
	}
}

func TestSendMessageRejectsInvalidHeaderAndBlankRecipients(t *testing.T) {
	called := false
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		return jsonResponse(http.StatusOK, `{}`), nil
	})
	env := &platform.Env{Vars: platform.MapVars{"RESEND_API_KEY": "re_key"}, HTTP: doer}
	if err := SendMessage(context.Background(), env, Message{
		To: "to@example.test", Subject: "s", HTML: "<p>x</p>", IdempotencyKey: "bad\r\nkey",
	}); err == nil || err.Error() != "email: invalid idempotency key" {
		t.Fatalf("invalid header error = %v", err)
	}
	if err := SendMessage(context.Background(), env, Message{
		Recipients: []string{"to@example.test", ""}, Subject: "s", HTML: "<p>x</p>",
	}); err == nil || err.Error() != noRecipientMsg {
		t.Fatalf("blank recipient error = %v", err)
	}
	if called {
		t.Fatal("HTTP client must not be called for invalid input")
	}
}

func TestSendUsesBaselineDefaults(t *testing.T) {
	var gotRequest *http.Request
	var gotBody []byte
	env := &platform.Env{
		Vars: platform.MapVars{"RESEND_API_KEY": "re_key"},
		HTTP: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
			gotRequest = req
			gotBody, _ = io.ReadAll(req.Body)
			return jsonResponse(http.StatusOK, `{}`), nil
		}),
	}
	if err := Send(context.Background(), env, "to@example.test", "subject", "<p>body</p>"); err != nil {
		t.Fatalf("Send returned error: %v", err)
	}
	if gotRequest.URL.String() != "https://api.resend.com/emails" {
		t.Fatalf("url = %s", gotRequest.URL.String())
	}
	if gotRequest.Header.Get("User-Agent") != "resend-node:6.18.1" {
		t.Fatalf("user-agent = %q", gotRequest.Header.Get("User-Agent"))
	}
	payload := decodeResendBody(t, gotBody)
	if payload.From != defaultFromAddress {
		t.Fatalf("from = %q, want %q", payload.From, defaultFromAddress)
	}
	if payload.Text != "body" {
		t.Fatalf("text = %q", payload.Text)
	}
}

func TestSendFailsClosedWithoutKeyOrRecipient(t *testing.T) {
	called := false
	doer := platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		return jsonResponse(http.StatusOK, `{}`), nil
	})
	if err := Send(context.Background(), &platform.Env{Vars: platform.MapVars{}, HTTP: doer}, "to@example.test", "s", "<p>x</p>"); err == nil || err.Error() != notConfiguredMsg {
		t.Fatalf("missing key error = %v", err)
	}
	if err := Send(context.Background(), &platform.Env{Vars: platform.MapVars{"RESEND_API_KEY": "re_key"}, HTTP: doer}, "", "s", "<p>x</p>"); err == nil || err.Error() != noRecipientMsg {
		t.Fatalf("missing recipient error = %v", err)
	}
	if called {
		t.Fatal("HTTP client must not be called for configuration/recipient failures")
	}
	if err := ActivationBaseURL(&platform.Env{Vars: platform.MapVars{}}); err != defaultEmailAuth {
		t.Fatalf("default activation base URL = %q", err)
	}
	if got := ActivationBaseURL(&platform.Env{Vars: platform.MapVars{"EMAIL_AUTH_BASE_URL": "http://auth.fixture/email/auth"}}); got != "http://auth.fixture/email/auth" {
		t.Fatalf("custom activation base URL = %q", got)
	}
}

func TestSendProviderErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "json message", status: 422, body: `{"statusCode":422,"name":"validation_error","message":"Invalid key ñ 😀"}`, want: "Invalid key ñ 😀"},
		{name: "json truthy non-string", status: 400, body: `{"message":42}`, want: "42"},
		{name: "json empty message", status: 400, body: `{"message":""}`, want: sendFailedMsg},
		{name: "json without message", status: 400, body: `{"statusCode":400}`, want: sendFailedMsg},
		{name: "non-json error", status: 502, body: `<html>bad gateway</html>`, want: internalErrorMsg},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := &platform.Env{
				Vars: platform.MapVars{"RESEND_API_KEY": "re_key"},
				HTTP: platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
					return jsonResponse(test.status, test.body), nil
				}),
			}
			err := Send(context.Background(), env, "to@example.test", "s", "<p>x</p>")
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestSendTransportSuccessAndFailureErrors(t *testing.T) {
	envWith := func(doer platform.Doer) *platform.Env {
		return &platform.Env{Vars: platform.MapVars{"RESEND_API_KEY": "re_key"}, HTTP: doer}
	}

	if err := Send(context.Background(), envWith(platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, "not-json"), nil
	})), "to@example.test", "s", "<p>x</p>"); err == nil || err.Error() != fetchFailedMsg {
		t.Fatalf("invalid success JSON error = %v", err)
	}

	if err := Send(context.Background(), envWith(platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, ""), nil
	})), "to@example.test", "s", "<p>x</p>"); err == nil || err.Error() != fetchFailedMsg {
		t.Fatalf("empty success JSON error = %v", err)
	}

	if err := Send(context.Background(), envWith(platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: offline")
	})), "to@example.test", "s", "<p>x</p>"); err == nil || err.Error() != fetchFailedMsg {
		t.Fatalf("transport error = %v", err)
	}

	if err := Send(context.Background(), envWith(platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		return nil, nil
	})), "to@example.test", "s", "<p>x</p>"); err == nil || err.Error() != fetchFailedMsg {
		t.Fatalf("nil response error = %v", err)
	}

	called := false
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := Send(ctx, envWith(platform.DoerFunc(func(req *http.Request) (*http.Response, error) {
		called = true
		return jsonResponse(http.StatusOK, `{}`), nil
	})), "to@example.test", "s", "<p>x</p>")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled send error = %v, want context.Canceled", err)
	}
	if called {
		t.Fatal("canceled send must not call HTTP client")
	}
}
