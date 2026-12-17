package twitch

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// tokenKeyBytes is the AES-256 key size required by aes-256-ctr.
const tokenKeyBytes = 32

// EncryptedToken is the stored form of a credential in users.accounts[]:
// hex IV and hex AES-256-CTR ciphertext (dimabot src/utils/crypto.ts).
type EncryptedToken struct {
	IV      string `bson:"iv" json:"iv"`
	Content string `bson:"content" json:"content"`
}

type tokenCipher struct {
	block  cipher.Block
	random io.Reader
}

// newTokenCipher mirrors Buffer.from(SECRET_KEY.padEnd(32), 'utf-8'). Padding
// counts code points; the encoded key must be exactly 32 bytes, as Node's
// createCipheriv requires.
func newTokenCipher(secret string, random io.Reader) (*tokenCipher, error) {
	if secret == "" {
		return nil, errors.New("SECRET_KEY is not set")
	}
	key := secret
	if n := utf8.RuneCountInString(key); n < tokenKeyBytes {
		key += strings.Repeat(" ", tokenKeyBytes-n)
	}
	if len(key) != tokenKeyBytes {
		return nil, fmt.Errorf("SECRET_KEY must be %d bytes after padding, got %d", tokenKeyBytes, len(key))
	}
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return nil, err
	}
	return &tokenCipher{block: block, random: random}, nil
}

func (t *tokenCipher) encrypt(text string) (EncryptedToken, error) {
	if text == "" {
		return EncryptedToken{}, nil
	}
	iv := make([]byte, aes.BlockSize)
	if _, err := io.ReadFull(t.random, iv); err != nil {
		return EncryptedToken{}, fmt.Errorf("token iv: %w", err)
	}
	out := make([]byte, len(text))
	cipher.NewCTR(t.block, iv).XORKeyStream(out, []byte(text))
	return EncryptedToken{IV: hex.EncodeToString(iv), Content: hex.EncodeToString(out)}, nil
}

// decrypt returns ok=false for an empty IV or content (decrypt() === null).
func (t *tokenCipher) decrypt(iv, content string) (string, bool, error) {
	if iv == "" || content == "" {
		return "", false, nil
	}
	ivBytes := nodeHex(iv)
	if len(ivBytes) != aes.BlockSize {
		return "", false, errors.New("invalid initialization vector")
	}
	data := nodeHex(content)
	out := make([]byte, len(data))
	cipher.NewCTR(t.block, ivBytes).XORKeyStream(out, data)
	return nodeUTF8(out), true, nil
}

// nodeHex decodes like Buffer.from(s, 'hex'): pairs until the first invalid
// pair, ignoring a trailing odd character.
func nodeHex(s string) []byte {
	out := make([]byte, 0, len(s)/2)
	for i := 0; i+1 < len(s); i += 2 {
		hi, ok1 := hexNibble(s[i])
		lo, ok2 := hexNibble(s[i+1])
		if !ok1 || !ok2 {
			break
		}
		out = append(out, hi<<4|lo)
	}
	return out
}

func hexNibble(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// nodeUTF8 decodes bytes as UTF-8, replacing each invalid byte with U+FFFD.
func nodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if r == utf8.RuneError && size <= 1 {
			sb.WriteRune(utf8.RuneError)
			size = 1
		} else {
			sb.Write(b[:size])
		}
		b = b[size:]
	}
	return sb.String()
}

// EncryptToken encrypts a credential for users.accounts[] storage.
func (c *Client) EncryptToken(plain Secret) (EncryptedToken, error) {
	tc, err := c.tokenCipher()
	if err != nil {
		return EncryptedToken{}, err
	}
	return tc.encrypt(plain.Reveal())
}

// DecryptToken decrypts a stored credential. An empty IV or content gives "".
func (c *Client) DecryptToken(token EncryptedToken) (Secret, error) {
	tc, err := c.tokenCipher()
	if err != nil {
		return "", err
	}
	plain, _, err := tc.decrypt(token.IV, token.Content)
	return Secret(plain), err
}
