package widgets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"unicode/utf8"

	"dimacron/internal/platform"
	"dimacron/internal/wire"
)

// OverlayTokenState mirrors OverlayTokenState from overlay-token.ts.
type OverlayTokenState struct {
	Token   *string `json:"token"`
	Exists  bool    `json:"exists"`
	Version *string `json:"version"`
}

func overlayTokenHash(token string) string {
	return wire.SHA256Hex([]byte(token))
}

func secretKey(env *platform.Env) ([]byte, error) {
	if env == nil || env.Vars == nil {
		return nil, errors.New("SECRET_KEY is not set")
	}
	raw := env.Vars.Get("SECRET_KEY")
	if raw == "" {
		return nil, errors.New("SECRET_KEY is not set")
	}
	// Baseline SECRET_KEY.padEnd(32, ' ') counts JS code units. Native UTF-8
	// chooses runes deliberately; a multibyte secret must still encode to the
	// AES-256 32-byte key or fail honestly.
	for utf8.RuneCountInString(raw) < 32 {
		raw += " "
	}
	key := []byte(raw)
	if len(key) != 32 {
		return nil, errors.New("SECRET_KEY must encode to 32 bytes")
	}
	return key, nil
}

func encryptOverlayToken(env *platform.Env, text string) (*EncryptedOverlayToken, error) {
	if text == "" {
		return &EncryptedOverlayToken{}, nil
	}
	key, err := secretKey(env)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	iv := randomBytes(16)
	encrypted := make([]byte, len(text))
	cipher.NewCTR(block, iv).XORKeyStream(encrypted, []byte(text))
	return &EncryptedOverlayToken{
		IV:      hex.EncodeToString(iv),
		Content: hex.EncodeToString(encrypted),
	}, nil
}

func decryptOverlayToken(env *platform.Env, encrypted *EncryptedOverlayToken) (string, error) {
	if encrypted == nil || encrypted.IV == "" || encrypted.Content == "" {
		return "", errors.New("overlay token is empty")
	}
	key, err := secretKey(env)
	if err != nil {
		return "", err
	}
	iv, err := hex.DecodeString(encrypted.IV)
	if err != nil {
		return "", err
	}
	if len(iv) != aes.BlockSize {
		return "", errors.New("invalid overlay token iv")
	}
	content, err := hex.DecodeString(encrypted.Content)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	plain := make([]byte, len(content))
	cipher.NewCTR(block, iv).XORKeyStream(plain, content)
	return string(plain), nil
}

func overlayTokenDocumentState(env *platform.Env, doc *OverlayTokenDocument) OverlayTokenState {
	var token string
	if doc != nil && doc.OverlayToken != nil {
		if decrypted, err := decryptOverlayToken(env, doc.OverlayToken); err == nil {
			token = decrypted
		}
	}
	var tokenHash *string
	if doc != nil {
		tokenHash = doc.TokenHash
	}
	if token == "" || tokenHash == nil || *tokenHash == "" || overlayTokenHash(token) != *tokenHash {
		token = ""
	}
	var tokenPtr *string
	if token != "" {
		tokenPtr = ptrString(token)
	}
	exists := tokenHash != nil && *tokenHash != ""
	version := tokenHash
	// Match the baseline state() projection: an empty-string tokenHash is
	// still returned as version when present.
	return OverlayTokenState{Token: tokenPtr, Exists: exists, Version: version}
}

type overlayTokenStore interface {
	read(ctx context.Context) (*OverlayTokenDocument, error)
	save(ctx context.Context, expectedHash *string, token string, replace bool) (bool, error)
}

type clientOverlayTokenStore struct {
	client *Client
	id     string
}

func (s *clientOverlayTokenStore) read(ctx context.Context) (*OverlayTokenDocument, error) {
	if _, err := s.client.load(ctx, s.id); err != nil {
		return nil, err
	}
	doc, err := s.client.store.FindOverlayToken(ctx, s.id)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return &OverlayTokenDocument{}, nil
	}
	return doc, nil
}

func (s *clientOverlayTokenStore) save(ctx context.Context, expectedHash *string, token string, replace bool) (bool, error) {
	encrypted, err := encryptOverlayToken(s.client.env, token)
	if err != nil {
		return false, err
	}
	return s.client.store.SaveOverlayToken(ctx, s.id, expectedHash, overlayTokenHash(token), *encrypted, replace)
}

func (c *Client) overlayTokenStore(id string) overlayTokenStore {
	return &clientOverlayTokenStore{client: c, id: id}
}

func (c *Client) readOverlayToken(ctx context.Context, id string) (OverlayTokenState, error) {
	store := c.overlayTokenStore(id)
	doc, err := store.read(ctx)
	if err != nil {
		return OverlayTokenState{}, err
	}
	return overlayTokenDocumentState(c.env, doc), nil
}

// OverlayTokenState reads the channel's overlay link token state.
func (c *Client) OverlayTokenState(ctx context.Context, id string) (OverlayTokenState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.requirePremium(ctx, id); err != nil {
		return OverlayTokenState{}, err
	}
	return c.readOverlayToken(ctx, id)
}

func overlayBodyToken(body map[string]any) (token string, hasToken bool, rotate bool, version any, hasVersion bool, err error) {
	for key := range body {
		if key != "rotate" && key != "version" && key != "token" {
			return "", false, false, nil, false, fail("invalid", "Invalid overlay link request")
		}
	}
	if value, ok := body["rotate"]; ok {
		flag, valid := value.(bool)
		if !valid {
			return "", false, false, nil, false, fail("invalid", "Invalid overlay link request")
		}
		rotate = flag
	}
	tokenValue, tokenPresent := body["token"]
	if tokenPresent {
		if rotate {
			return "", false, false, nil, false, fail("invalid", "Invalid overlay link request")
		}
		text, valid := tokenValue.(string)
		if !valid || !validOverlayTokenFormat(text) {
			return "", false, false, nil, false, fail("invalid", "Invalid overlay token")
		}
		token = text
		hasToken = true
	}
	version, hasVersion = body["version"]
	return token, hasToken, rotate, version, hasVersion, nil
}

func validOverlayTokenFormat(token string) bool {
	if len(token) != 43 {
		return false
	}
	for index := 0; index < len(token); index++ {
		c := token[index]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func versionMatches(version any, hasVersion bool, expected *string) bool {
	if !hasVersion {
		return false // undefined never strictly equals null or a string
	}
	if version == nil {
		return expected == nil
	}
	text, ok := version.(string)
	if !ok {
		return false
	}
	return expected != nil && *expected == text
}

func manageOverlayToken(ctx context.Context, env *platform.Env, store overlayTokenStore, input any) (OverlayTokenState, error) {
	body, err := objectValue(input)
	if err != nil {
		return OverlayTokenState{}, fail("invalid", "Invalid overlay link request")
	}
	token, hasToken, rotate, version, hasVersion, err := overlayBodyToken(body)
	if err != nil {
		return OverlayTokenState{}, err
	}
	for attempt := 0; attempt < 8; attempt++ {
		if err := ctx.Err(); err != nil {
			return OverlayTokenState{}, err
		}
		doc, err := store.read(ctx)
		if err != nil {
			return OverlayTokenState{}, err
		}
		if doc == nil {
			doc = &OverlayTokenDocument{}
		}
		if hasToken {
			hash := overlayTokenHash(token)
			if doc.TokenHash == nil || *doc.TokenHash == "" || hash != *doc.TokenHash {
				return OverlayTokenState{}, fail("overlay_link_invalid", "This link is no longer active", 409)
			}
			saved, err := store.save(ctx, doc.TokenHash, token, false)
			if err != nil {
				return OverlayTokenState{}, err
			}
			if saved {
				return OverlayTokenState{
					Token:   ptrString(token),
					Exists:  true,
					Version: ptrString(hash),
				}, nil
			}
			continue
		}
		if !rotate && doc.TokenHash != nil && *doc.TokenHash != "" {
			current := overlayTokenDocumentState(env, doc)
			if current.Token == nil {
				return OverlayTokenState{}, fail("overlay_link_recovery_required", "Save the existing OBS link before retrieving it", 409)
			}
			return current, nil
		}
		if rotate && !versionMatches(version, hasVersion, doc.TokenHash) {
			return OverlayTokenState{}, fail("overlay_link_conflict", "The overlay link changed; reload before replacing it", 409)
		}
		newToken := base64.RawURLEncoding.EncodeToString(randomBytes(32))
		hash := overlayTokenHash(newToken)
		saved, err := store.save(ctx, doc.TokenHash, newToken, true)
		if err != nil {
			return OverlayTokenState{}, err
		}
		if saved {
			return OverlayTokenState{
				Token:   ptrString(newToken),
				Exists:  true,
				Version: ptrString(hash),
			}, nil
		}
		if rotate {
			return OverlayTokenState{}, fail("overlay_link_conflict", "The overlay link changed; reload before replacing it", 409)
		}
	}
	return OverlayTokenState{}, fail("overlay_link_conflict", "The overlay link changed; reload before trying again", 409)
}

// UpdateOverlayToken mirrors updateOverlayToken(id, input).
func (c *Client) UpdateOverlayToken(ctx context.Context, id string, input any) (OverlayTokenState, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.requirePremium(ctx, id); err != nil {
		return OverlayTokenState{}, err
	}
	return manageOverlayToken(ctx, c.env, c.overlayTokenStore(id), input)
}

// RotateToken mirrors internal rotateToken(id).
func (c *Client) RotateToken(ctx context.Context, id string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	current, err := c.OverlayTokenState(ctx, id)
	if err != nil {
		return "", err
	}
	var version any
	if current.Version != nil {
		version = *current.Version
	}
	result, err := c.UpdateOverlayToken(ctx, id, map[string]any{
		"rotate":  true,
		"version": version,
	})
	if err != nil {
		return "", err
	}
	if result.Token == nil {
		return "", errors.New("widgets: rotated overlay token unavailable")
	}
	return *result.Token, nil
}

func rememberOverlayToken(ctx context.Context, env *platform.Env, store overlayTokenStore, token string) error {
	doc, err := store.read(ctx)
	if err != nil {
		return err
	}
	hash := overlayTokenHash(token)
	if doc == nil || doc.TokenHash == nil || *doc.TokenHash != hash {
		return nil
	}
	if overlayTokenDocumentState(env, doc).Token != nil {
		return nil
	}
	_, err = store.save(ctx, doc.TokenHash, token, false)
	return err
}

// AuthorizeOverlay mirrors authorizeOverlay(id, token). Recovery of a valid
// token is best effort and never breaks an existing OBS source.
func (c *Client) AuthorizeOverlay(ctx context.Context, id string, token any) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if validateChannelID(id) != nil {
		return false, nil
	}
	tokenText, ok := token.(string)
	if !ok || !validOverlayTokenFormat(tokenText) {
		return false, nil
	}
	premium, err := c.hasPremium(ctx, id)
	if err != nil {
		return false, err
	}
	if !premium {
		return false, nil
	}
	doc, err := c.store.FindOverlayToken(ctx, id)
	if err != nil {
		return false, err
	}
	hash := overlayTokenHash(tokenText)
	if doc == nil || doc.TokenHash == nil || *doc.TokenHash != hash {
		return false, nil
	}
	store := c.overlayTokenStore(id)
	if err := rememberOverlayToken(ctx, c.env, store, tokenText); err != nil {
		// Recovery must not interrupt an existing OBS source.
		return true, nil
	}
	return true, nil
}
