package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

const (
	scheduledActivationResendKey   = "re_scheduled_disposable_key_00000000"
	scheduledActivationFrom        = "Scheduled Bot <synthetic@go-lab.invalid>"
	scheduledActivationJWTSecret   = "scheduled-activation-jwt-secret-ñ😀-000000"
	scheduledActivationSecretKey   = "scheduled-go-lab-secret-key-00000000"
	scheduledActivationDefaultLock = "worker:activation-reminder:lock"
)

const scheduledActivationDryRunDefault = `{
  "mode": "once",
  "dryRun": true,
  "flags": {
    "RUN_ONCE": true,
    "RUN_ON_START": true,
    "DRY_RUN": true
  },
  "intervals": {
    "LOCK_TTL_SECONDS": 3600,
    "LOCK_RETRY_MS": 10000,
    "REMINDER_DAYS": 3,
    "BATCH_SIZE": 50
  },
  "keys": {
    "LOCK_KEY": "worker:activation-reminder:lock"
  },
  "environment": {
    "NODE_ENV": "production",
    "ACTIVATION_REMINDER_LOCK_TTL_SECONDS": "3600 (default)",
    "ACTIVATION_REMINDER_LOCK_RETRY_MS": "10000 (default)",
    "ACTIVATION_REMINDER_DAYS": "3 (default)",
    "ACTIVATION_REMINDER_BATCH_SIZE": "50 (default)",
    "ACTIVATION_REMINDER_RUN_ON_START": "false (default)"
  }
}`

const scheduledActivationDryRunClamped = `{
  "mode": "once",
  "dryRun": true,
  "flags": {
    "RUN_ONCE": true,
    "RUN_ON_START": true,
    "DRY_RUN": true
  },
  "intervals": {
    "LOCK_TTL_SECONDS": 60,
    "LOCK_RETRY_MS": 2000,
    "REMINDER_DAYS": 5,
    "BATCH_SIZE": 7
  },
  "keys": {
    "LOCK_KEY": "lock:ñ😀"
  },
  "environment": {
    "NODE_ENV": "production",
    "ACTIVATION_REMINDER_LOCK_TTL_SECONDS": "0",
    "ACTIVATION_REMINDER_LOCK_RETRY_MS": "100",
    "ACTIVATION_REMINDER_DAYS": "5",
    "ACTIVATION_REMINDER_BATCH_SIZE": "7",
    "ACTIVATION_REMINDER_RUN_ON_START": "true"
  }
}`

type scheduledActivationEmailPayload struct {
	From    string   `json:"from"`
	HTML    string   `json:"html"`
	Subject string   `json:"subject"`
	Text    string   `json:"text"`
	To      []string `json:"to"`
}

type scheduledEmailRecord struct {
	Method        string
	Path          string
	Authorization string
	ContentType   string
	UserAgent     string
	Payload       scheduledActivationEmailPayload
}

type scheduledEmailMock struct {
	server *httptest.Server
	mu     sync.Mutex
	calls  []scheduledEmailRecord
	status int
	body   string
}

type scheduledActivationClaims struct {
	Sub   string `json:"sub"`
	Login string `json:"login"`
	Iat   int64  `json:"iat"`
	Exp   int64  `json:"exp"`
}

type scheduledActivationExpectation struct {
	ID             any
	IDString       string
	Email          string
	Subject        string
	Name           string
	Login          string
	Language       string
	Title          string
	Button         string
	DocsURL        string
	RawNameInHTML  string
	MustNotContain string
}

func init() {
	lab.Register("activation-reminder", scheduledActivationReminderCase)
}

func scheduledNewEmailMock() *scheduledEmailMock {
	mock := &scheduledEmailMock{
		status: http.StatusOK,
		body:   `{"id":"scheduled-email-id"}`,
	}
	mock.server = httptest.NewServer(http.HandlerFunc(mock.scheduledHandle))
	return mock
}

func (m *scheduledEmailMock) scheduledHandle(w http.ResponseWriter, r *http.Request) {
	raw, readErr := io.ReadAll(r.Body)
	record := scheduledEmailRecord{
		Method:        r.Method,
		Path:          r.URL.Path,
		Authorization: r.Header.Get("Authorization"),
		ContentType:   r.Header.Get("Content-Type"),
		UserAgent:     r.Header.Get("User-Agent"),
	}
	if readErr == nil {
		_ = json.Unmarshal(raw, &record.Payload)
	}
	m.mu.Lock()
	m.calls = append(m.calls, record)
	status := m.status
	body := m.body
	m.mu.Unlock()
	if readErr != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (m *scheduledEmailMock) scheduledURL() string {
	return m.server.URL
}

func (m *scheduledEmailMock) scheduledClose() {
	m.server.Close()
}

func (m *scheduledEmailMock) scheduledRespond(status int, body string) {
	m.mu.Lock()
	m.status = status
	m.body = body
	m.mu.Unlock()
}

func (m *scheduledEmailMock) scheduledClear() {
	m.mu.Lock()
	m.calls = nil
	m.mu.Unlock()
}

func (m *scheduledEmailMock) scheduledSnapshot(c *scheduledCase) []scheduledEmailRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]scheduledEmailRecord(nil), m.calls...)
}

func scheduledMergeEnv(base, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for key, value := range base {
		out[key] = value
	}
	for key, value := range extra {
		out[key] = value
	}
	return out
}

func scheduledActivationBaseEnv(mock *scheduledEmailMock) map[string]string {
	return map[string]string{
		"RESEND_API_KEY":        scheduledActivationResendKey,
		"RESEND_BASE_URL":       mock.scheduledURL(),
		"EMAIL_FROM":            scheduledActivationFrom,
		"EMAIL_AUTH_BASE_URL":   mock.scheduledURL() + "/email/auth",
		"EMAIL_AUTH_JWT_SECRET": scheduledActivationJWTSecret,
		"SECRET_KEY":            scheduledActivationSecretKey,
	}
}

func scheduledActivationReminderCase(ctx context.Context, s *lab.Suite) error {
	return scheduledRunCase(ctx, s, func(c *scheduledCase) {
		mock := scheduledNewEmailMock()
		defer mock.scheduledClose()
		baseEmailEnv := scheduledActivationBaseEnv(mock)

		scheduledActivationDryRuns(c)
		scheduledActivationInvalidConfig(c, mock)
		scheduledActivationPositiveAndReplay(c, mock, baseEmailEnv)
		scheduledActivationFailureAndRetry(c, mock, baseEmailEnv)
		scheduledActivationBatchLimit(c, mock, baseEmailEnv)
		scheduledActivationLockContention(c, mock, baseEmailEnv)
	})
}

func scheduledActivationDryRuns(c *scheduledCase) {
	scheduledReset(c)
	scheduledRunDryRunExact(c, scheduledEnv(map[string]string{"OBSERVABILITY_DISABLED": "true"}), scheduledActivationDryRunDefault)
	scheduledAssertDryRunClean(c)

	env := scheduledEnv(map[string]string{
		"OBSERVABILITY_DISABLED":               "true",
		"ACTIVATION_REMINDER_LOCK_KEY":         "lock:ñ😀",
		"ACTIVATION_REMINDER_LOCK_TTL_SECONDS": "0",
		"ACTIVATION_REMINDER_LOCK_RETRY_MS":    "100",
		"ACTIVATION_REMINDER_DAYS":             "5",
		"ACTIVATION_REMINDER_BATCH_SIZE":       "7",
		"ACTIVATION_REMINDER_RUN_ON_START":     "true",
	})
	res := scheduledRunDryRunExact(c, env, scheduledActivationDryRunClamped)
	if strings.Contains(res.Stdout, `\u00f1`) || strings.Contains(res.Stdout, `\ud83d`) {
		c.scheduledFail("dry-run escaped UTF-8 lock key: %s", res.Stdout)
	}
	scheduledAssertDryRunClean(c)
}

func scheduledActivationInvalidConfig(c *scheduledCase, mock *scheduledEmailMock) {
	scheduledReset(c)
	mock.scheduledClear()
	res := scheduledRunOnce(c, scheduledEnv(map[string]string{"OBSERVABILITY_DISABLED": "true", "ACTIVATION_REMINDER_DAYS": "abc"}), 1)
	if !strings.Contains(res.Stderr, "ACTIVATION_REMINDER_DAYS") {
		c.scheduledFail("invalid config stderr=%q", res.Stderr)
	}
	if res.Stdout != "" {
		c.scheduledFail("invalid config wrote stdout=%q", res.Stdout)
	}
	if got := len(mock.scheduledSnapshot(c)); got != 0 {
		c.scheduledFail("invalid config sent %d emails", got)
	}
	scheduledRequireNoCollections(c)
	scheduledRequireRedisEmpty(c)
}

func scheduledActivationPositiveAndReplay(c *scheduledCase, mock *scheduledEmailMock, baseEnv map[string]string) {
	scheduledReset(c)
	mock.scheduledClear()
	mock.scheduledRespond(http.StatusOK, `{"id":"scheduled-email-id"}`)

	old := time.Now().UTC().Add(-5 * 24 * time.Hour)
	recent := time.Now().UTC().Add(-1 * time.Hour)
	oldMillis := old.UnixMilli()
	objectID := scheduledObjectID(c, "64b7a0f1c2d3e4f5a6b7c8d9")

	u1Inactive := "Inactivo_Ñandú😀 e\u0301 你好"
	u2Inactive := `Alice & <script>alert("x")</script> 😀`
	u2Escaped := `Alice &amp; &lt;script&gt;alert(&quot;x&quot;)&lt;/script&gt; 😀`
	u3Name := "Fallback Three 你好"
	emailAuthBase := mock.scheduledURL() + "/email/auth"
	secret := scheduledActivationJWTSecret

	scheduledInsert(c, "users",
		bson.D{
			{Key: "_id", Value: objectID},
			{Key: "name", Value: "Fallback Uno"},
			{Key: "email", Value: "u1-ñ😀@go-lab.invalid"},
			{Key: "language", Value: "es"},
			{Key: "created_at", Value: bson.DateTime(oldMillis)},
			{Key: "reminder_sent_at", Value: nil},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-active", "name": "ActiveAccount", "actived": true},
				bson.M{"type": "twitch", "id": "scheduled-acct-inactive", "name": u1Inactive, "actived": false, "email": "ignored-account@go-lab.invalid"},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-user-2"},
			{Key: "name", Value: "Fallback Dos"},
			{Key: "email", Value: "u2@go-lab.invalid"},
			{Key: "language", Value: "en"},
			{Key: "created_at", Value: old},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-2", "name": u2Inactive, "actived": false},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-user-3"},
			{Key: "name", Value: u3Name},
			{Key: "email", Value: "u3@go-lab.invalid"},
			{Key: "language", Value: "ES"},
			{Key: "created_at", Value: bson.DateTime(oldMillis)},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-3", "name": "", "actived": false},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-user-active"},
			{Key: "name", Value: "Already Active"},
			{Key: "email", Value: "u4@go-lab.invalid"},
			{Key: "created_at", Value: old},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-4", "name": "ActiveOnly", "actived": true},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-user-reminded"},
			{Key: "name", Value: "Already Reminded"},
			{Key: "email", Value: "u5@go-lab.invalid"},
			{Key: "created_at", Value: old},
			{Key: "reminder_sent_at", Value: bson.DateTime(oldMillis)},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-5", "name": "RemindedInactive", "actived": false},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-user-recent"},
			{Key: "name", Value: "Too Recent"},
			{Key: "email", Value: "u6@go-lab.invalid"},
			{Key: "created_at", Value: recent},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-6", "name": "RecentInactive", "actived": false},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-user-noemail"},
			{Key: "name", Value: "No Email"},
			{Key: "created_at", Value: old},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-7", "name": "NoEmailInactive", "actived": false, "email": "account@go-lab.invalid"},
			}},
		},
		bson.D{
			{Key: "_id", Value: "scheduled-user-emptyemail"},
			{Key: "name", Value: "Empty Email"},
			{Key: "email", Value: ""},
			{Key: "created_at", Value: old},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": "scheduled-acct-8", "name": "EmptyEmailInactive", "actived": false},
			}},
		},
	)

	expectations := map[string]scheduledActivationExpectation{
		"u1-ñ😀@go-lab.invalid": {
			ID: objectID, IDString: objectID.Hex(), Email: "u1-ñ😀@go-lab.invalid",
			Subject: "Te falta un paso: activa tu DomDimaBot", Name: u1Inactive, Login: u1Inactive,
			Language: "es", Title: u1Inactive + ", tu bot aún no está en tu chat",
			Button: "Activar mi bot", DocsURL: "https://docs.domdimabot.com/es/",
			RawNameInHTML: u1Inactive,
		},
		"u2@go-lab.invalid": {
			ID: "scheduled-user-2", IDString: "scheduled-user-2", Email: "u2@go-lab.invalid",
			Subject: "One step left: activate your DomDimaBot", Name: u2Inactive, Login: u2Inactive,
			Language: "en", Title: u2Escaped + ", your bot isn’t in your chat yet",
			Button: "Activate my bot", DocsURL: "https://docs.domdimabot.com/",
			RawNameInHTML:  u2Escaped,
			MustNotContain: "<script>alert",
		},
		"u3@go-lab.invalid": {
			ID: "scheduled-user-3", IDString: "scheduled-user-3", Email: "u3@go-lab.invalid",
			Subject: "One step left: activate your DomDimaBot", Name: u3Name, Login: u3Name,
			Language: "en", Title: u3Name + ", your bot isn’t in your chat yet",
			Button: "Activate my bot", DocsURL: "https://docs.domdimabot.com/",
			RawNameInHTML: u3Name,
		},
	}

	started := time.Now().UTC()
	res := scheduledRunOnce(c, baseEnv, 0)
	ended := time.Now().UTC()
	calls := mock.scheduledSnapshot(c)
	if len(calls) != 3 {
		c.scheduledFail("expected 3 emails, got %d: %+v", len(calls), calls)
	}
	seen := make(map[string]bool)
	for _, call := range calls {
		if call.Method != http.MethodPost {
			c.scheduledFail("email method=%q", call.Method)
		}
		if call.Path != "/emails" {
			c.scheduledFail("email path=%q", call.Path)
		}
		if call.Authorization != "Bearer "+scheduledActivationResendKey {
			c.scheduledFail("email authorization=%q", call.Authorization)
		}
		if !strings.HasPrefix(call.ContentType, "application/json") {
			c.scheduledFail("email content-type=%q", call.ContentType)
		}
		payload := call.Payload
		if payload.From != scheduledActivationFrom {
			c.scheduledFail("email from=%q", payload.From)
		}
		if len(payload.To) != 1 {
			c.scheduledFail("email to=%v", payload.To)
		}
		expectation, ok := expectations[payload.To[0]]
		if !ok {
			c.scheduledFail("unexpected recipient %q", payload.To[0])
		}
		if seen[payload.To[0]] {
			c.scheduledFail("duplicate email to %q", payload.To[0])
		}
		seen[payload.To[0]] = true
		if payload.Subject != expectation.Subject {
			c.scheduledFail("subject for %s = %q want %q", payload.To[0], payload.Subject, expectation.Subject)
		}
		if !strings.Contains(payload.HTML, `<html lang="`+expectation.Language+`" dir="ltr">`) {
			c.scheduledFail("html language missing for %s", payload.To[0])
		}
		if !strings.Contains(payload.HTML, expectation.Title) {
			c.scheduledFail("html missing title %q for %s", expectation.Title, payload.To[0])
		}
		if !strings.Contains(payload.HTML, expectation.Button) || !strings.Contains(payload.HTML, expectation.DocsURL) {
			c.scheduledFail("html missing button/docs for %s", payload.To[0])
		}
		if !strings.Contains(payload.HTML, expectation.RawNameInHTML) {
			c.scheduledFail("html missing escaped/raw name %q for %s", expectation.RawNameInHTML, payload.To[0])
		}
		if expectation.MustNotContain != "" && strings.Contains(payload.HTML, expectation.MustNotContain) {
			c.scheduledFail("html leaked %q for %s", expectation.MustNotContain, payload.To[0])
		}
		if len(payload.Text) <= 200 || !strings.Contains(payload.Text, expectation.Name) {
			c.scheduledFail("plain text missing name for %s (len=%d)", payload.To[0], len(payload.Text))
		}
		if !strings.Contains(payload.Text, expectation.Button) {
			c.scheduledFail("plain text missing button for %s", payload.To[0])
		}

		linkPrefix := emailAuthBase + "?token="
		tokens := scheduledExtractActivationTokens(c, payload.HTML, linkPrefix)
		if len(tokens) < 3 {
			c.scheduledFail("activation link appears %d times for %s, want >=3", len(tokens), payload.To[0])
		}
		firstToken := tokens[0]
		for _, token := range tokens {
			if token != firstToken {
				c.scheduledFail("activation tokens differ for %s", payload.To[0])
			}
		}
		link := linkPrefix + firstToken
		if strings.Count(payload.HTML, link) < 3 {
			c.scheduledFail("activation link count mismatch for %s", payload.To[0])
		}
		if !strings.Contains(payload.Text, link) {
			c.scheduledFail("plain text missing activation link for %s", payload.To[0])
		}
		claims := scheduledVerifyActivationToken(c, firstToken, secret)
		if claims.Sub != expectation.IDString || claims.Login != expectation.Login {
			c.scheduledFail("token claims for %s = %+v want sub=%q login=%q", payload.To[0], claims, expectation.IDString, expectation.Login)
		}
		if claims.Exp-claims.Iat != 3600 {
			c.scheduledFail("token ttl for %s = %d", payload.To[0], claims.Exp-claims.Iat)
		}
		if claims.Iat < started.Unix()-5 || claims.Iat > ended.Unix()+5 {
			c.scheduledFail("token iat for %s = %d outside run window", payload.To[0], claims.Iat)
		}
	}
	for email := range expectations {
		if !seen[email] {
			c.scheduledFail("missing email to %s", email)
		}
	}

	sentTimes := make(map[string]time.Time)
	for email, expectation := range expectations {
		sentAt := scheduledRequireReminderSent(c, expectation.ID, started, ended)
		sentTimes[email] = sentAt
	}
	for _, id := range []string{"scheduled-user-active", "scheduled-user-recent", "scheduled-user-noemail", "scheduled-user-emptyemail"} {
		scheduledRequireReminderUnset(c, id)
	}
	reminded := scheduledRequireDoc(c, "users", bson.M{"_id": "scheduled-user-reminded"})
	if got := scheduledTimeMillis(c, reminded["reminder_sent_at"], "reminded.reminder_sent_at"); got != oldMillis {
		c.scheduledFail("already-reminded user date changed: %d want %d", got, oldMillis)
	}
	docsCount := scheduledCount(c, "users", bson.M{})
	if docsCount != 8 {
		c.scheduledFail("user documents changed count=%d", docsCount)
	}

	logs := scheduledParseLogs(c, res)
	completed := scheduledRequireLog(c, logs, "info", "activation_reminder", "Activation reminder sweep completed")
	scheduledRequireNumberField(c, completed, "total", 3)
	scheduledRequireNumberField(c, completed, "sent", 3)
	scheduledRequireNumberField(c, completed, "failed", 0)
	scheduledRequireNumberField(c, completed, "skipped", 0)
	found := scheduledRequireLog(c, logs, "info", "activation_reminder", "Found users needing activation reminder")
	scheduledRequireNumberField(c, found, "count", 3)
	if len(scheduledMatchingLogs(logs, "warn", "activation_reminder", "Failed to send activation reminder email")) != 0 {
		c.scheduledFail("unexpected send failure log: %+v", logs)
	}
	scheduledRedisRequireAbsent(c, scheduledActivationDefaultLock)

	mock.scheduledClear()
	res = scheduledRunOnce(c, baseEnv, 0)
	if got := len(mock.scheduledSnapshot(c)); got != 0 {
		c.scheduledFail("replay sent %d duplicate emails", got)
	}
	for email, expectation := range expectations {
		after := scheduledRequireReminderSent(c, expectation.ID, started, ended)
		if !after.Equal(sentTimes[email]) {
			c.scheduledFail("replay changed reminder_sent_at for %s: %s -> %s", email, sentTimes[email], after)
		}
	}
	logs = scheduledParseLogs(c, res)
	scheduledRequireLog(c, logs, "info", "activation_reminder", "No users found needing activation reminder")
	scheduledRedisRequireAbsent(c, scheduledActivationDefaultLock)
}

func scheduledActivationFailureAndRetry(c *scheduledCase, mock *scheduledEmailMock, baseEnv map[string]string) {
	scheduledReset(c)
	mock.scheduledClear()
	mock.scheduledRespond(http.StatusUnprocessableEntity, `{"statusCode":422,"message":"synthetic provider failure ñ😀"}`)
	old := time.Now().UTC().Add(-5 * 24 * time.Hour)
	scheduledInsert(c, "users", bson.D{
		{Key: "_id", Value: "scheduled-user-failure"},
		{Key: "name", Value: "Failure Fallback"},
		{Key: "email", Value: "failure-ñ😀@go-lab.invalid"},
		{Key: "language", Value: "es"},
		{Key: "created_at", Value: bson.DateTime(old.UnixMilli())},
		{Key: "reminder_sent_at", Value: nil},
		{Key: "accounts", Value: bson.A{
			bson.M{"type": "twitch", "id": "scheduled-acct-f", "name": "Fallo😀", "actived": false},
		}},
	})
	env := scheduledMergeEnv(baseEnv, map[string]string{"ACTIVATION_REMINDER_RUN_ON_START": "false"})
	res := scheduledRunOnce(c, env, 0)
	if got := len(mock.scheduledSnapshot(c)); got != 1 {
		c.scheduledFail("failed send calls=%d want1", got)
	}
	scheduledRequireReminderUnset(c, "scheduled-user-failure")
	logs := scheduledParseLogs(c, res)
	warn := scheduledRequireLog(c, logs, "warn", "activation_reminder", "Failed to send activation reminder email")
	scheduledRequireStringField(c, warn, "userId", "scheduled-user-failure")
	scheduledRequireStringField(c, warn, "email", "failure-ñ😀@go-lab.invalid")
	scheduledRequireStringContains(c, warn, "error", "synthetic provider failure ñ😀")
	completed := scheduledRequireLog(c, logs, "info", "activation_reminder", "Activation reminder sweep completed")
	scheduledRequireNumberField(c, completed, "total", 1)
	scheduledRequireNumberField(c, completed, "sent", 0)
	scheduledRequireNumberField(c, completed, "failed", 1)
	scheduledRequireNumberField(c, completed, "skipped", 0)
	scheduledRedisRequireAbsent(c, scheduledActivationDefaultLock)

	mock.scheduledClear()
	mock.scheduledRespond(http.StatusOK, `{"id":"scheduled-email-id"}`)
	started := time.Now().UTC()
	res = scheduledRunOnce(c, env, 0)
	ended := time.Now().UTC()
	calls := mock.scheduledSnapshot(c)
	if len(calls) != 1 {
		c.scheduledFail("retry calls=%d want1", len(calls))
	}
	if len(calls[0].Payload.To) != 1 || calls[0].Payload.To[0] != "failure-ñ😀@go-lab.invalid" {
		c.scheduledFail("retry recipient=%v", calls[0].Payload.To)
	}
	if calls[0].Payload.Subject != "Te falta un paso: activa tu DomDimaBot" {
		c.scheduledFail("retry subject=%q", calls[0].Payload.Subject)
	}
	sentAt := scheduledRequireReminderSent(c, "scheduled-user-failure", started, ended)
	logs = scheduledParseLogs(c, res)
	completed = scheduledRequireLog(c, logs, "info", "activation_reminder", "Activation reminder sweep completed")
	scheduledRequireNumberField(c, completed, "total", 1)
	scheduledRequireNumberField(c, completed, "sent", 1)
	scheduledRequireNumberField(c, completed, "failed", 0)
	scheduledRequireNumberField(c, completed, "skipped", 0)
	scheduledRedisRequireAbsent(c, scheduledActivationDefaultLock)

	mock.scheduledClear()
	res = scheduledRunOnce(c, env, 0)
	if got := len(mock.scheduledSnapshot(c)); got != 0 {
		c.scheduledFail("post-success replay sent %d emails", got)
	}
	after := scheduledRequireReminderSent(c, "scheduled-user-failure", started, ended)
	if !after.Equal(sentAt) {
		c.scheduledFail("post-success replay changed reminder_sent_at")
	}
	scheduledRedisRequireAbsent(c, scheduledActivationDefaultLock)
}

func scheduledActivationBatchLimit(c *scheduledCase, mock *scheduledEmailMock, baseEnv map[string]string) {
	scheduledReset(c)
	mock.scheduledClear()
	mock.scheduledRespond(http.StatusOK, `{"id":"scheduled-email-id"}`)
	old := time.Now().UTC().Add(-5 * 24 * time.Hour)
	ids := []string{"scheduled-batch-1", "scheduled-batch-2", "scheduled-batch-3"}
	for _, id := range ids {
		scheduledInsert(c, "users", bson.D{
			{Key: "_id", Value: id},
			{Key: "name", Value: "Batch " + id},
			{Key: "email", Value: id + "@go-lab.invalid"},
			{Key: "language", Value: "en"},
			{Key: "created_at", Value: bson.DateTime(old.UnixMilli())},
			{Key: "accounts", Value: bson.A{
				bson.M{"type": "twitch", "id": id + "-acct", "name": "Inactive " + id, "actived": false},
			}},
		})
	}
	env := scheduledMergeEnv(baseEnv, map[string]string{"ACTIVATION_REMINDER_BATCH_SIZE": "2"})
	res := scheduledRunOnce(c, env, 0)
	if got := len(mock.scheduledSnapshot(c)); got != 2 {
		c.scheduledFail("batch first run calls=%d want2", got)
	}
	if got := scheduledActivationMarkedCount(c, ids); got != 2 {
		c.scheduledFail("batch first run marked=%d want2", got)
	}
	logs := scheduledParseLogs(c, res)
	completed := scheduledRequireLog(c, logs, "info", "activation_reminder", "Activation reminder sweep completed")
	scheduledRequireNumberField(c, completed, "total", 2)
	scheduledRequireNumberField(c, completed, "sent", 2)
	scheduledRedisRequireAbsent(c, scheduledActivationDefaultLock)

	res = scheduledRunOnce(c, env, 0)
	if got := len(mock.scheduledSnapshot(c)); got != 3 {
		c.scheduledFail("batch second run cumulative calls=%d want3", got)
	}
	if got := scheduledActivationMarkedCount(c, ids); got != 3 {
		c.scheduledFail("batch second run marked=%d want3", got)
	}
	logs = scheduledParseLogs(c, res)
	completed = scheduledRequireLog(c, logs, "info", "activation_reminder", "Activation reminder sweep completed")
	scheduledRequireNumberField(c, completed, "total", 1)
	scheduledRequireNumberField(c, completed, "sent", 1)
	scheduledRedisRequireAbsent(c, scheduledActivationDefaultLock)

	res = scheduledRunOnce(c, env, 0)
	if got := len(mock.scheduledSnapshot(c)); got != 3 {
		c.scheduledFail("batch third run calls=%d want3", got)
	}
	logs = scheduledParseLogs(c, res)
	scheduledRequireLog(c, logs, "info", "activation_reminder", "No users found needing activation reminder")
}

func scheduledActivationLockContention(c *scheduledCase, mock *scheduledEmailMock, baseEnv map[string]string) {
	scheduledReset(c)
	mock.scheduledClear()
	mock.scheduledRespond(http.StatusOK, `{"id":"scheduled-email-id"}`)
	old := time.Now().UTC().Add(-5 * 24 * time.Hour)
	scheduledInsert(c, "users", bson.D{
		{Key: "_id", Value: "scheduled-user-contend"},
		{Key: "name", Value: "Contend"},
		{Key: "email", Value: "contend@go-lab.invalid"},
		{Key: "language", Value: "en"},
		{Key: "created_at", Value: bson.DateTime(old.UnixMilli())},
		{Key: "accounts", Value: bson.A{
			bson.M{"type": "twitch", "id": "scheduled-acct-contend", "name": "ContendInactive", "actived": false},
		}},
	})
	lockKey := "scheduled:activation:lock:ñ😀"
	if err := c.s.Redis.Set(c.ctx, lockKey, "other-worker-owner", time.Hour).Err(); err != nil {
		c.scheduledFail("seed activation lock: %v", err)
	}
	env := scheduledMergeEnv(baseEnv, map[string]string{"ACTIVATION_REMINDER_LOCK_KEY": lockKey})
	res := scheduledRunOnce(c, env, 0)
	if got := len(mock.scheduledSnapshot(c)); got != 0 {
		c.scheduledFail("contended worker sent %d emails", got)
	}
	scheduledRequireReminderUnset(c, "scheduled-user-contend")
	scheduledRedisRequireString(c, lockKey, "other-worker-owner")
	if ttl, err := c.s.Redis.TTL(c.ctx, lockKey).Result(); err != nil || ttl <= 0 {
		c.scheduledFail("contended worker deleted or expired lock: ttl=%s err=%v", ttl, err)
	}
	logs := scheduledParseLogs(c, res)
	warn := scheduledRequireLog(c, logs, "warn", "activation_reminder", "Another activation-reminder worker is active. Skipping this run.")
	if len(scheduledMatchingLogs(logs, "info", "activation_reminder", "Activation reminder sweep completed")) != 0 {
		c.scheduledFail("contended worker ran a sweep: %+v", logs)
	}
	if scheduledLogString(warn, "message") != "Another activation-reminder worker is active. Skipping this run." {
		c.scheduledFail("unexpected contention warning %+v", warn)
	}

	if err := c.s.Redis.Del(c.ctx, lockKey).Err(); err != nil {
		c.scheduledFail("delete activation lock: %v", err)
	}
	mock.scheduledClear()
	started := time.Now().UTC()
	res = scheduledRunOnce(c, env, 0)
	ended := time.Now().UTC()
	calls := mock.scheduledSnapshot(c)
	if len(calls) != 1 {
		c.scheduledFail("after lock release calls=%d want1", len(calls))
	}
	if len(calls[0].Payload.To) != 1 || calls[0].Payload.To[0] != "contend@go-lab.invalid" {
		c.scheduledFail("after lock release recipient=%v", calls[0].Payload.To)
	}
	scheduledRequireReminderSent(c, "scheduled-user-contend", started, ended)
	scheduledRedisRequireAbsent(c, lockKey)
	logs = scheduledParseLogs(c, res)
	scheduledRequireLog(c, logs, "info", "activation_reminder", "Activation reminder sweep completed")
}

func scheduledExtractActivationTokens(c *scheduledCase, html, prefix string) []string {
	tokens := make([]string, 0)
	search := 0
	for {
		index := strings.Index(html[search:], prefix)
		if index < 0 {
			break
		}
		start := search + index + len(prefix)
		end := start
		for end < len(html) {
			ch := html[end]
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
				(ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' {
				end++
				continue
			}
			break
		}
		if end == start {
			c.scheduledFail("empty activation token after %q in html", prefix)
		}
		tokens = append(tokens, html[start:end])
		search = end
	}
	return tokens
}

func scheduledVerifyActivationToken(c *scheduledCase, token, secret string) scheduledActivationClaims {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		c.scheduledFail("token does not have 3 parts: %q", token)
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		c.scheduledFail("decode token header: %v", err)
	}
	var header map[string]any
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		c.scheduledFail("parse token header: %v", err)
	}
	if header["alg"] != "HS256" || header["typ"] != "JWT" {
		c.scheduledFail("unexpected token header %v", header)
	}
	payloadRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		c.scheduledFail("decode token payload: %v", err)
	}
	var claims scheduledActivationClaims
	if err := json.Unmarshal(payloadRaw, &claims); err != nil {
		c.scheduledFail("parse token payload: %v", err)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		c.scheduledFail("decode token signature: %v", err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	if !hmac.Equal(mac.Sum(nil), signature) {
		c.scheduledFail("activation token signature mismatch")
	}
	return claims
}

func scheduledTimeValue(c *scheduledCase, raw any, label string) time.Time {
	switch typed := raw.(type) {
	case time.Time:
		return typed.UTC()
	case bson.DateTime:
		return typed.Time().UTC()
	default:
		c.scheduledFail("%s is not a BSON date: %#v", label, raw)
		return time.Time{}
	}
}

func scheduledTimeMillis(c *scheduledCase, raw any, label string) int64 {
	return scheduledTimeValue(c, raw, label).UnixMilli()
}

func scheduledRequireReminderSent(c *scheduledCase, id any, started, ended time.Time) time.Time {
	doc := scheduledRequireDoc(c, "users", bson.M{"_id": id})
	raw, exists := doc["reminder_sent_at"]
	if !exists || raw == nil {
		c.scheduledFail("reminder_sent_at not set for %v: %+v", id, doc)
	}
	sentAt := scheduledTimeValue(c, raw, "reminder_sent_at")
	if sentAt.Before(started.Add(-2*time.Second)) || sentAt.After(ended.Add(2*time.Second)) {
		c.scheduledFail("reminder_sent_at for %v = %s outside run window %s..%s", id, sentAt, started, ended)
	}
	return sentAt
}

func scheduledRequireReminderUnset(c *scheduledCase, id any) {
	doc := scheduledRequireDoc(c, "users", bson.M{"_id": id})
	raw, exists := doc["reminder_sent_at"]
	if exists && raw != nil {
		c.scheduledFail("reminder_sent_at unexpectedly set for %v: %#v", id, raw)
	}
}

func scheduledActivationMarkedCount(c *scheduledCase, ids []string) int {
	count := 0
	for _, id := range ids {
		doc := scheduledRequireDoc(c, "users", bson.M{"_id": id})
		if raw, exists := doc["reminder_sent_at"]; exists && raw != nil {
			count++
		}
	}
	return count
}
