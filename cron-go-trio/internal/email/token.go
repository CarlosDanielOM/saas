package email

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"dimacron/internal/core"
)

const (
	devInsecureActivationSecret = "dev-insecure-do-not-use-in-prod"
	activationTokenTTL          = time.Hour
)

var (
	// ErrInvalidToken indicates a malformed, untrusted, or expired activation JWT.
	ErrInvalidToken = errors.New("invalid activation token")
)

// ActivationTokenClaims holds the verified claims of an email activation JWT.
type ActivationTokenClaims struct {
	UserID string
	Login  string
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type activationJWTPayload struct {
	Sub   string `json:"sub"`
	Login string `json:"login"`
	Iat   int64  `json:"iat"`
	Exp   int64  `json:"exp"`
}

type decodedActivationPayload struct {
	Sub   *string `json:"sub"`
	Login *string `json:"login"`
	Exp   *int64  `json:"exp"`
}

func activationTokenSecret(env *core.Env) string {
	if env != nil && env.Vars != nil {
		if secret := env.Vars.Get("EMAIL_AUTH_JWT_SECRET"); secret != "" {
			return secret
		}
	}
	if env != nil && env.Log != nil {
		env.Log.Warn("EMAIL_AUTH_JWT_SECRET is not set. Falling back to insecure dev secret.", core.Fields{
			"function": "email_activation_token",
		})
	}
	return devInsecureActivationSecret
}

func resolveNow(env *core.Env, now time.Time) time.Time {
	if !now.IsZero() {
		return now.UTC()
	}
	if env != nil && env.Clock != nil {
		return env.Clock.Now().UTC()
	}
	return time.Now().UTC()
}

// SignActivationToken signs a 1-hour HS256 JWT matching email-activation-token.ts.
func SignActivationToken(env *core.Env, userID, twitchLogin string, now time.Time) (string, error) {
	issuedAt := resolveNow(env, now)
	headerBytes, err := json.Marshal(jwtHeader{Alg: "HS256", Typ: "JWT"})
	if err != nil {
		return "", err
	}
	payloadBytes, err := json.Marshal(activationJWTPayload{
		Sub:   userID,
		Login: twitchLogin,
		Iat:   issuedAt.Unix(),
		Exp:   issuedAt.Add(activationTokenTTL).Unix(),
	})
	if err != nil {
		return "", err
	}

	enc := base64.RawURLEncoding
	signingInput := enc.EncodeToString(headerBytes) + "." + enc.EncodeToString(payloadBytes)
	sig := signHS256(signingInput, activationTokenSecret(env))
	return signingInput + "." + enc.EncodeToString(sig), nil
}

// VerifyActivationToken validates an HS256 activation JWT, checking algorithm,
// constant-time HMAC signature, expiration, and required string claims.
func VerifyActivationToken(env *core.Env, token string, now time.Time) (ActivationTokenClaims, error) {
	if token == "" {
		return ActivationTokenClaims{}, ErrInvalidToken
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return ActivationTokenClaims{}, ErrInvalidToken
	}

	enc := base64.RawURLEncoding
	headerRaw, err := enc.DecodeString(parts[0])
	if err != nil {
		return ActivationTokenClaims{}, ErrInvalidToken
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerRaw, &hdr); err != nil || hdr.Alg != "HS256" {
		return ActivationTokenClaims{}, ErrInvalidToken
	}

	sigRaw, err := enc.DecodeString(parts[2])
	if err != nil {
		return ActivationTokenClaims{}, ErrInvalidToken
	}
	expected := signHS256(parts[0]+"."+parts[1], activationTokenSecret(env))
	if !hmac.Equal(sigRaw, expected) {
		return ActivationTokenClaims{}, ErrInvalidToken
	}

	payloadRaw, err := enc.DecodeString(parts[1])
	if err != nil {
		return ActivationTokenClaims{}, ErrInvalidToken
	}
	var payload decodedActivationPayload
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		return ActivationTokenClaims{}, ErrInvalidToken
	}
	if payload.Sub == nil || payload.Login == nil || payload.Exp == nil {
		return ActivationTokenClaims{}, ErrInvalidToken
	}
	if resolveNow(env, now).Unix() >= *payload.Exp {
		return ActivationTokenClaims{}, ErrInvalidToken
	}
	return ActivationTokenClaims{
		UserID: *payload.Sub,
		Login:  *payload.Login,
	}, nil
}

func signHS256(signingInput, secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	return mac.Sum(nil)
}
