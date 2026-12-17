package email

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"dimacron/internal/platform"
)

type testClock struct {
	now time.Time
}

func (c testClock) Now() time.Time                             { return c.now }
func (c testClock) After(time.Duration) <-chan time.Time       { return make(chan time.Time) }
func (c testClock) Sleep(context.Context, time.Duration) error { return nil }

type logEntry struct {
	level   string
	worker  string
	message string
	fields  map[string]any
	opt     platform.LogOptions
}

type testLogger struct {
	entries []logEntry
}

func (l *testLogger) Log(ctx context.Context, level, worker, message string, fields map[string]any, opt platform.LogOptions) error {
	l.entries = append(l.entries, logEntry{
		level:   level,
		worker:  worker,
		message: message,
		fields:  fields,
		opt:     opt,
	})
	return nil
}

func TestSignActivationTokenMatchesJWTFormat(t *testing.T) {
	secret := "secret-ñ😀"
	now := time.Unix(1700000000, 0).UTC()
	userID := "64b7a0f1c2d3e4f5a6b7c8d9"
	login := "streamer_ñ😀<&>"

	token := SignActivationTokenAt(secret, now, userID, login)
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("expected 3 JWT parts, got %d: %q", len(parts), token)
	}

	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if string(headerBytes) != `{"alg":"HS256","typ":"JWT"}` {
		t.Fatalf("unexpected header %q", string(headerBytes))
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	wantPayload := `{"sub":"` + userID + `","login":"streamer_ñ😀<&>","iat":1700000000,"exp":1700003600}`
	if string(payloadBytes) != wantPayload {
		t.Fatalf("payload = %q, want %q", string(payloadBytes), wantPayload)
	}

	input := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(input))
	wantSignature := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if parts[2] != wantSignature {
		t.Fatalf("signature = %q, want %q", parts[2], wantSignature)
	}

	claims, ok := VerifyActivationToken(token, secret, now)
	if !ok {
		t.Fatal("expected token to verify")
	}
	if claims.UserID != userID || claims.Login != login || claims.IssuedAt != 1700000000 || claims.ExpiresAt != 1700003600 {
		t.Fatalf("unexpected claims %+v", claims)
	}
	if _, ok := VerifyActivationToken(token, "wrong-secret", now); ok {
		t.Fatal("expected wrong secret to fail verification")
	}
	if _, ok := VerifyActivationToken(token, secret, time.Unix(1700003600, 0)); ok {
		t.Fatal("expected token at exp boundary to be expired")
	}
	if _, ok := VerifyActivationToken(parts[0]+"."+parts[1]+".AAAA", secret, now); ok {
		t.Fatal("expected tampered signature to fail")
	}
	if _, ok := VerifyActivationToken("not-a-token", secret, now); ok {
		t.Fatal("expected malformed token to fail")
	}
}

func TestSignActivationTokenUsesEnvClockSecretAndFallbackWarning(t *testing.T) {
	fixed := time.Unix(1701000000, 0).UTC()
	logger := &testLogger{}
	env := &platform.Env{
		Vars:  platform.MapVars{"EMAIL_AUTH_JWT_SECRET": "configured-ñ😀"},
		Clock: testClock{now: fixed},
		Log:   logger,
	}
	token := SignActivationToken(context.Background(), env, "user-1", "login_ñ")
	if len(logger.entries) != 0 {
		t.Fatalf("expected no warning with configured secret, got %+v", logger.entries)
	}
	claims, ok := VerifyActivationToken(token, "configured-ñ😀", fixed)
	if !ok || claims.UserID != "user-1" || claims.Login != "login_ñ" || claims.IssuedAt != 1701000000 {
		t.Fatalf("unexpected configured-secret claims %+v ok=%v", claims, ok)
	}

	fallbackLogger := &testLogger{}
	fallbackEnv := &platform.Env{
		Vars:  platform.MapVars{"EMAIL_AUTH_JWT_SECRET": ""},
		Clock: testClock{now: fixed},
		Log:   fallbackLogger,
	}
	fallbackToken := SignActivationToken(context.Background(), fallbackEnv, "user-2", "login-2")
	if _, ok := VerifyActivationToken(fallbackToken, developmentSecret, fixed); !ok {
		t.Fatal("expected fallback token to verify with development secret")
	}
	if len(fallbackLogger.entries) != 1 {
		t.Fatalf("expected one fallback warning, got %d", len(fallbackLogger.entries))
	}
	entry := fallbackLogger.entries[0]
	if entry.level != platform.LogLevelWarn || entry.message != "EMAIL_AUTH_JWT_SECRET is not set. Falling back to insecure dev secret." {
		t.Fatalf("unexpected warning entry %+v", entry)
	}
}
