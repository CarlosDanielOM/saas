// Package email is the shared Resend transactional email client and activation
// token signer ported from dimabot/src/utils/email/.
package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

const (
	defaultFromAddress = "DomDimaBot <noreply@notifications.domdimabot.com>"
	defaultResendBase  = "https://api.resend.com"
	resendUserAgent    = "resend-node:6.18.1"

	resendTimeout     = 15 * time.Second
	maxResponseBytes  = 1 << 20
	notConfiguredMsg  = "Email service not configured"
	noRecipientMsg    = "No recipient email provided"
	sendFailedMsg     = "Failed to send email"
	fetchFailedMsg    = "Unable to fetch data. The request could not be resolved."
	internalErrorMsg  = "Internal server error. We are unable to process your request right now, please try again later."
	resendEmailsPath  = "/emails"
	authorizationFmt  = "Bearer %s"
	contentTypeJSON   = "application/json"
	emailAuthBaseEnv  = "EMAIL_AUTH_BASE_URL"
	defaultEmailAuth  = "https://api.domdimabot.com/email/auth"
	emailAuthSecret   = "EMAIL_AUTH_JWT_SECRET"
	developmentSecret = "dev-insecure-do-not-use-in-prod"
)

// DefaultEmailAuthBaseURL is the activation email link base when
// EMAIL_AUTH_BASE_URL is unset or empty.
const DefaultEmailAuthBaseURL = defaultEmailAuth

type resendPayload struct {
	From    string   `json:"from"`
	HTML    string   `json:"html"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
	To      []string `json:"to"`
}

// ActivationBaseURL returns EMAIL_AUTH_BASE_URL or the baseline default.
func ActivationBaseURL(env *platform.Env) string {
	base := platform.VarsOf(env).Get(emailAuthBaseEnv)
	if base == "" {
		return defaultEmailAuth
	}
	return base
}

// Message is one rendered transactional email. From overrides EMAIL_FROM
// when non-empty. To is one recipient; Recipients supplies the persisted
// multi-recipient list and takes precedence when non-empty. Text overrides the
// generated plain-text alternative when non-nil; a nil Text derives it from
// HTML. IdempotencyKey is forwarded as Resend's Idempotency-Key header when
// non-empty.
type Message struct {
	From           string
	To             string
	Recipients     []string
	Subject        string
	HTML           string
	Text           *string
	IdempotencyKey string
}

// Send posts one HTML email through the Resend API using env.HTTP and
// RESEND_API_KEY. It mirrors email.service.ts: unset RESEND_API_KEY and empty
// recipients fail closed, EMAIL_FROM falls back to the transactional sender,
// and provider/network failures return an error so callers leave reminder state
// unset for a later retry.
func Send(ctx context.Context, env *platform.Env, to, subject, html string) error {
	return SendMessage(ctx, env, Message{To: to, Subject: subject, HTML: html})
}

// SendMessage is the shared Resend HTTP adapter. Callers may override the
// sender and plain-text body while inheriting the batch's timeout, response
// bound, headers, defaults and provider error mapping.
func SendMessage(ctx context.Context, env *platform.Env, message Message) error {
	if ctx == nil {
		ctx = context.Background()
	}
	vars := platform.VarsOf(env)

	apiKey := vars.Get("RESEND_API_KEY")
	if apiKey == "" {
		return errors.New(notConfiguredMsg)
	}
	recipients, err := resolveRecipients(message)
	if err != nil {
		return err
	}
	if env == nil || env.HTTP == nil {
		return errors.New("email: HTTP client is not configured")
	}
	if message.IdempotencyKey != "" && !validHeaderValue(message.IdempotencyKey) {
		return errors.New("email: invalid idempotency key")
	}

	from := message.From
	if from == "" {
		from = vars.Get("EMAIL_FROM")
	}
	if from == "" {
		from = defaultFromAddress
	}
	baseURL := vars.Get("RESEND_BASE_URL")
	if baseURL == "" {
		baseURL = defaultResendBase
	}
	userAgent := vars.Get("RESEND_USER_AGENT")
	if userAgent == "" {
		userAgent = resendUserAgent
	}
	text := ""
	if message.Text != nil {
		text = *message.Text
	} else {
		text = htmlToText(message.HTML)
	}

	payload := resendPayload{
		From:    from,
		HTML:    message.HTML,
		Subject: message.Subject,
		Text:    text,
		To:      recipients,
	}
	encoded, err := wire.MarshalJSON(payload)
	if err != nil {
		return fmt.Errorf("email: encode request: %w", err)
	}

	reqCtx, cancel := context.WithTimeout(ctx, resendTimeout)
	defer cancel()
	if err := reqCtx.Err(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, baseURL+resendEmailsPath, bytes.NewReader(encoded))
	if err != nil {
		return fmt.Errorf("email: build request: %w", err)
	}
	req.Header.Set("Authorization", fmt.Sprintf(authorizationFmt, apiKey))
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Content-Type", contentTypeJSON)
	if message.IdempotencyKey != "" {
		req.Header.Set("Idempotency-Key", message.IdempotencyKey)
	}

	resp, err := env.HTTP.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New(fetchFailedMsg)
	}
	if resp == nil {
		return errors.New(fetchFailedMsg)
	}
	if resp.Body != nil {
		defer resp.Body.Close()
	}

	raw, readErr := readBoundedBody(resp.Body)
	if readErr != nil {
		return errors.New(fetchFailedMsg)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return providerError(raw)
	}

	// The Resend SDK decodes a JSON success body; malformed or empty bodies are
	// reported as fetch failures even on a 2xx status.
	var ignored any
	if err := json.Unmarshal(raw, &ignored); err != nil {
		return errors.New(fetchFailedMsg)
	}
	return nil
}

// resolveRecipients applies the served contract: everything persisted in To
// is sent, and an empty list or any blank recipient fails closed.
func resolveRecipients(message Message) ([]string, error) {
	recipients := message.Recipients
	if len(recipients) == 0 {
		if message.To == "" {
			return nil, errors.New(noRecipientMsg)
		}
		recipients = []string{message.To}
	}
	for _, recipient := range recipients {
		if recipient == "" {
			return nil, errors.New(noRecipientMsg)
		}
	}
	return append([]string(nil), recipients...), nil
}

// validHeaderValue rejects bytes net/http cannot send in a header value,
// preventing control-character or header injection through an idempotency key.
func validHeaderValue(value string) bool {
	for index := 0; index < len(value); index++ {
		ch := value[index]
		if ch == 0x7f || (ch < 0x20 && ch != '\t') {
			return false
		}
	}
	return true
}

func readBoundedBody(body io.Reader) ([]byte, error) {
	if body == nil {
		return nil, errors.New("empty body")
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxResponseBytes {
		return nil, errors.New("response body too large")
	}
	return raw, nil
}

func providerError(raw []byte) error {
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return errors.New(internalErrorMsg)
	}
	if object, ok := parsed.(map[string]any); ok {
		if message, exists := object["message"]; exists {
			if text, ok := message.(string); ok && text != "" {
				return errors.New(text)
			}
			if message != nil {
				if truthy(message) {
					return errors.New(fmt.Sprint(message))
				}
			}
		}
	}
	return errors.New(sendFailedMsg)
}

func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	default:
		return true
	}
}
