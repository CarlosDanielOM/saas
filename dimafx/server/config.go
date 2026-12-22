package main

import (
	"encoding/base64"
	"strings"
)

type config struct {
	port                     string
	production               bool
	allowUnverifiedJWT       bool
	allowDevelopmentProducts bool
	signingKey               []byte
	clientID, clientSecret   string
	serviceToken             string
	internalAPI, publicAPI   string
	diagnosticChannel        string
	reviewDigest             string
	reviewUntil              string
	missing                  []string
}

func loadConfig(env func(string) string) config {
	or := func(name, fallback string) string {
		if value := env(name); value != "" {
			return value
		}
		return fallback
	}
	mode := env("NODE_ENV")
	cfg := config{
		port: or("PORT", "8080"),
		// The image sets NODE_ENV=production. Anything but an explicit development mode is production.
		production:               mode != "development" && mode != "test",
		allowUnverifiedJWT:       env("DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT") == "true",
		allowDevelopmentProducts: env("DIMAFX_ALLOW_DEVELOPMENT_PRODUCTS") == "true",
		// Twitch issues the extension secret base64 encoded, never as a literal signing key.
		signingKey:        decodeBase64(env("TWITCH_EXTENSION_SECRET")),
		clientID:          env("TWITCH_EXTENSION_CLIENT_ID"),
		clientSecret:      env("TWITCH_EXTENSION_CLIENT_SECRET"),
		serviceToken:      env("DIMAFX_SERVICE_TOKEN"),
		internalAPI:       or("DIMABOT_INTERNAL_API_URL", "http://dima-server:3000"),
		publicAPI:         or("DIMABOT_PUBLIC_API_URL", "https://api.domdimabot.com"),
		diagnosticChannel: strings.TrimSpace(env("DIMAFX_DIAGNOSTIC_CHANNEL_ID")),
		reviewDigest:      env("DIMAFX_REVIEW_SHA256"),
		reviewUntil:       env("DIMAFX_REVIEW_UNTIL_MS"),
	}
	for _, name := range []string{"TWITCH_EXTENSION_SECRET", "DIMAFX_SERVICE_TOKEN", "TWITCH_EXTENSION_CLIENT_ID", "TWITCH_EXTENSION_CLIENT_SECRET"} {
		if strings.TrimSpace(env(name)) == "" {
			cfg.missing = append(cfg.missing, name)
		}
	}
	return cfg
}

// problem names what makes a production configuration unusable, never any value. Empty when it is fine.
func (c *config) problem() string {
	if !c.production {
		return ""
	}
	wrong := c.missing
	if c.allowUnverifiedJWT {
		wrong = append(wrong[:len(wrong):len(wrong)], "DIMAFX_ALLOW_UNVERIFIED_TWITCH_JWT must be disabled")
	}
	if len(wrong) == 0 {
		return ""
	}
	return "DimaFX production configuration invalid: " + strings.Join(wrong, ", ")
}

// decodeBase64 reads either alphabet, with or without padding or stray characters, as the Node server did. In a
// token this is safe: the signature covers the text as sent.
func decodeBase64(text string) []byte {
	text, _, _ = strings.Cut(text, "=")
	clean := strings.Map(func(r rune) rune {
		switch {
		case r == '-':
			return '+'
		case r == '_':
			return '/'
		case r == '+', r == '/', r >= '0' && r <= '9', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
			return r
		}
		return -1
	}, text)
	if len(clean)%4 == 1 {
		clean = clean[:len(clean)-1]
	}
	data, err := base64.RawStdEncoding.DecodeString(clean)
	if err != nil {
		return nil
	}
	return data
}
