package twitch

import (
	"encoding/hex"
	"strings"
	"testing"
)

func TestTokenEncryptionRoundTripUTF8(t *testing.T) {
	env, _, logger, _, _, _, _ := newTestFixture()
	client := New(env)
	_ = logger
	plaintext := "token-😀-中文-e\u0301"
	encrypted, err := client.encryptToken(plaintext)
	if err != nil {
		t.Fatalf("encryptToken: %v", err)
	}
	ivBytes, err := hex.DecodeString(encrypted["iv"])
	if err != nil || len(ivBytes) != 16 {
		t.Fatalf("iv = %q, err = %v", encrypted["iv"], err)
	}
	contentBytes, err := hex.DecodeString(encrypted["content"])
	if err != nil || len(contentBytes) != len([]byte(plaintext)) {
		t.Fatalf("content hex length = %d, want %d", len(contentBytes), len([]byte(plaintext)))
	}
	decrypted, err := client.decryptToken(encrypted["iv"], encrypted["content"])
	if err != nil {
		t.Fatalf("decryptToken: %v", err)
	}
	if decrypted != plaintext {
		t.Fatalf("decrypted = %q, want %q", decrypted, plaintext)
	}
	second, err := client.encryptToken(plaintext)
	if err != nil {
		t.Fatalf("second encryptToken: %v", err)
	}
	if second["iv"] == encrypted["iv"] && second["content"] == encrypted["content"] {
		t.Fatal("two encryptions reused the same IV")
	}
}

func TestEncryptEmptyAndDecryptNull(t *testing.T) {
	env, _, _, _, _, _, _ := newTestFixture()
	client := New(env)
	encrypted, err := client.encryptToken("")
	if err != nil {
		t.Fatalf("encrypt empty: %v", err)
	}
	if encrypted["iv"] != "" || encrypted["content"] != "" {
		t.Fatalf("empty encryption = %#v", encrypted)
	}
	decrypted, err := client.decryptToken("", "")
	if err != nil || decrypted != "" {
		t.Fatalf("decrypt empty = %q, %v", decrypted, err)
	}
}

func TestTokenEncryptionAES256CTRFixture(t *testing.T) {
	env, _, _, _, _, _, _ := newTestFixture()
	env.Vars = mapVarsWith("SECRET_KEY", "fixture-secret")
	client := New(env)
	const (
		ivHex      = "000102030405060708090a0b0c0d0e0f"
		contentHex = "ab6ec025b9984b6f7b014fda31269159692cde3807"
		plaintext  = "token-😀-中文-e\u0301"
	)
	decrypted, err := client.decryptToken(ivHex, contentHex)
	if err != nil {
		t.Fatalf("decryptToken fixture: %v", err)
	}
	if decrypted != plaintext {
		t.Fatalf("decrypted fixture = %q, want %q", decrypted, plaintext)
	}
	iv, err := hex.DecodeString(ivHex)
	if err != nil {
		t.Fatalf("decode fixture iv: %v", err)
	}
	encrypted, err := client.encryptTokenWithIV(plaintext, iv)
	if err != nil {
		t.Fatalf("encryptTokenWithIV fixture: %v", err)
	}
	if encrypted["iv"] != ivHex || encrypted["content"] != contentHex {
		t.Fatalf("encrypted fixture = %#v", encrypted)
	}
}

func TestSecretKeyRequires32EncodedBytes(t *testing.T) {
	env, _, _, _, _, _, _ := newTestFixture()
	env.Vars = mapVarsWith("SECRET_KEY", strings.Repeat("中", 11))
	client := New(env)
	if _, err := client.encryptToken("data"); err == nil {
		t.Fatal("expected error for non-32-byte SECRET_KEY")
	}
	env.Vars = mapVarsWith("SECRET_KEY", "")
	client = New(env)
	if _, err := client.encryptToken("data"); err == nil {
		t.Fatal("expected error for empty SECRET_KEY")
	}
}

func mapVarsWith(key, value string) platformVars {
	return platformVars{key: value}
}

type platformVars map[string]string

func (m platformVars) Get(key string) string { return m[key] }
func (m platformVars) Lookup(key string) (string, bool) {
	value, ok := m[key]
	return value, ok
}
