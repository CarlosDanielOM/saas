package twitch

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// aes256KeyBytes is the AES-256 key length used by aes-256-ctr.
const aes256KeyBytes = 32

// secretKeyBytes mirrors crypto.ts: SECRET_KEY.padEnd(32, ' ') is used as the
// UTF-8 key for aes-256-ctr. Padding is done in native Unicode code points and
// the encoded byte length must be exactly 32 bytes (AES-256).
func (c *Client) secretKeyBytes() ([]byte, error) {
	secret := c.vars().Get("SECRET_KEY")
	if secret == "" {
		return nil, errors.New("SECRET_KEY is not set")
	}
	runes := []rune(secret)
	for len(runes) < aes256KeyBytes {
		runes = append(runes, ' ')
	}
	key := []byte(string(runes))
	if len(key) != aes256KeyBytes {
		return nil, fmt.Errorf("SECRET_KEY must encode to %d bytes", aes256KeyBytes)
	}
	return key, nil
}

// encryptToken returns the {iv, content} hex document stored in Mongo.
func (c *Client) encryptToken(text string) (map[string]string, error) {
	if text == "" {
		return map[string]string{"iv": "", "content": ""}, nil
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	return c.encryptTokenWithIV(text, iv)
}

func (c *Client) encryptTokenWithIV(text string, iv []byte) (map[string]string, error) {
	if len(iv) != aes.BlockSize {
		return nil, errors.New("invalid encrypted token iv length")
	}
	key, err := c.secretKeyBytes()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	encrypted := make([]byte, len(text))
	cipher.NewCTR(block, iv).XORKeyStream(encrypted, []byte(text))
	return map[string]string{
		"iv":      hex.EncodeToString(iv),
		"content": hex.EncodeToString(encrypted),
	}, nil
}

// decryptToken reverses encryptToken. Empty iv/content (including the null
// marker written on invalidation) decrypt to "" like decrypt()'s null return.
func (c *Client) decryptToken(ivHex, contentHex string) (string, error) {
	if ivHex == "" || contentHex == "" {
		return "", nil
	}
	key, err := c.secretKeyBytes()
	if err != nil {
		return "", err
	}
	iv, err := hex.DecodeString(ivHex)
	if err != nil {
		return "", errors.New("invalid encrypted token iv")
	}
	if len(iv) != aes.BlockSize {
		return "", errors.New("invalid encrypted token iv length")
	}
	encrypted, err := hex.DecodeString(contentHex)
	if err != nil {
		return "", errors.New("invalid encrypted token content")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	decrypted := make([]byte, len(encrypted))
	cipher.NewCTR(block, iv).XORKeyStream(decrypted, encrypted)
	return string(decrypted), nil
}

// nullTokenDocument is the literal {iv:null, content:null} written by
// invalidateStoredTwitchTokens.
func nullTokenDocument() bson.M {
	return bson.M{"iv": nil, "content": nil}
}
