package email

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"dimacron/internal/platform"
)

// ActivationClaims is the verified payload of an activation email JWT.
type ActivationClaims struct {
	UserID    string
	Login     string
	IssuedAt  int64
	ExpiresAt int64
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type activationPayload struct {
	Sub   string `json:"sub"`
	Login string `json:"login"`
	Iat   int64  `json:"iat"`
	Exp   int64  `json:"exp"`
}

const (
	activationTokenTTLSeconds = int64(3600)
	activationTokenType       = "JWT"
	activationAlgorithm       = "HS256"
)

// activationSecret returns the configured signing secret or the development
// fallback, mirroring getSecret without logging.
func activationSecret(env *platform.Env) string {
	secret := envVars(env).Get(emailAuthSecret)
	if secret == "" {
		return developmentSecret
	}
	return secret
}

// SignActivationToken signs the baseline 1-hour HS256 JWT
// `{sub, login, iat, exp}` with EMAIL_AUTH_JWT_SECRET, warning and falling back
// to the development secret when it is unset. The clock comes from env.Clock.
func SignActivationToken(ctx context.Context, env *platform.Env, userID, twitchLogin string) string {
	secret := envVars(env).Get(emailAuthSecret)
	if secret == "" {
		secret = developmentSecret
		if env != nil && env.Log != nil {
			if ctx == nil {
				ctx = context.Background()
			}
			_ = env.Log.Log(ctx, platform.LogLevelWarn, "email-activation-token",
				"EMAIL_AUTH_JWT_SECRET is not set. Falling back to insecure dev secret.",
				nil, platform.LogOptions{Destination: platform.LogDestinationConsole})
		}
	}
	now := time.Now()
	if env != nil && env.Clock != nil {
		now = env.Clock.Now()
	}
	return SignActivationTokenAt(secret, now, userID, twitchLogin)
}

// SignActivationTokenAt produces the exact compact JWS for the supplied secret
// and instant. Header and payload keys keep jsonwebtoken's insertion order and
// JSON.stringify's unescaped UTF-8 output.
func SignActivationTokenAt(secret string, now time.Time, userID, twitchLogin string) string {
	headerJSON, _ := marshalNoEscape(jwtHeader{Alg: activationAlgorithm, Typ: activationTokenType})
	issuedAt := now.Unix()
	payloadJSON, _ := marshalNoEscape(activationPayload{
		Sub:   userID,
		Login: twitchLogin,
		Iat:   issuedAt,
		Exp:   issuedAt + activationTokenTTLSeconds,
	})
	headerPart := base64.RawURLEncoding.EncodeToString(headerJSON)
	payloadPart := base64.RawURLEncoding.EncodeToString(payloadJSON)
	signingInput := headerPart + "." + payloadPart
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(signingInput))
	signaturePart := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + signaturePart
}

func marshalNoEscape(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// VerifyActivationToken verifies a token produced by SignActivationTokenAt.
// It accepts the HMAC algorithms jsonwebtoken accepts for a symmetric secret
// and rejects expired or malformed tokens.
func VerifyActivationToken(token, secret string, now time.Time) (ActivationClaims, bool) {
	if token == "" {
		return ActivationClaims{}, false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ActivationClaims{}, false
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return ActivationClaims{}, false
	}
	var header jwtHeader
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return ActivationClaims{}, false
	}
	var macHash interface {
		Write([]byte) (int, error)
		Sum([]byte) []byte
	}
	switch header.Alg {
	case "HS256":
		macHash = hmac.New(sha256.New, []byte(secret))
	case "HS384":
		macHash = hmac.New(sha512.New384, []byte(secret))
	case "HS512":
		macHash = hmac.New(sha512.New, []byte(secret))
	default:
		return ActivationClaims{}, false
	}
	signingInput := parts[0] + "." + parts[1]
	_, _ = macHash.Write([]byte(signingInput))
	expected := macHash.Sum(nil)
	actual, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(expected, actual) {
		return ActivationClaims{}, false
	}
	payloadJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ActivationClaims{}, false
	}
	var rawPayload map[string]any
	if err := json.Unmarshal(payloadJSON, &rawPayload); err != nil {
		return ActivationClaims{}, false
	}
	subject, subjectOK := rawPayload["sub"].(string)
	login, loginOK := rawPayload["login"].(string)
	if !subjectOK || !loginOK {
		return ActivationClaims{}, false
	}
	var issuedAt, expiresAt int64
	if value, ok := rawPayload["iat"].(float64); ok {
		issuedAt = int64(value)
	}
	if value, exists := rawPayload["exp"]; exists {
		exp, ok := value.(float64)
		if ok {
			if now.Unix() >= int64(exp) {
				return ActivationClaims{}, false
			}
			expiresAt = int64(exp)
		}
	}
	return ActivationClaims{
		UserID:    subject,
		Login:     login,
		IssuedAt:  issuedAt,
		ExpiresAt: expiresAt,
	}, true
}

// ActivationSecret returns the configured signing secret, or the development
// fallback when unset.
func ActivationSecret(env *platform.Env) string {
	return activationSecret(env)
}
