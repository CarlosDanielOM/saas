package twitch

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestTokenCipherRoundTripMultibyte(t *testing.T) {
	h := newHarness(t)
	for _, plain := range []string{"ascii-token-0123456789", "ñandú 🐻 日本語 — más de dieciséis bytes", "x"} {
		enc, err := h.c.EncryptToken(Secret(plain))
		if err != nil {
			t.Fatal(err)
		}
		if len(enc.IV) != 32 || len(enc.Content) != 2*len(plain) {
			t.Fatalf("iv %d hex, content %d hex for %d bytes", len(enc.IV), len(enc.Content), len(plain))
		}
		got, err := h.c.DecryptToken(enc)
		if err != nil || got.Reveal() != plain {
			t.Fatalf("round trip %q -> %q (%v)", plain, got.Reveal(), err)
		}
	}
	enc, err := h.c.EncryptToken("")
	if err != nil || enc != (EncryptedToken{}) {
		t.Fatalf("empty token encrypts to %+v, %v", enc, err)
	}
	if got, err := h.c.DecryptToken(EncryptedToken{}); err != nil || got != "" {
		t.Fatalf("empty token decrypts to %q, %v", got.Reveal(), err)
	}
}

func TestTokenCipherUsesCounterModeAcrossBlocks(t *testing.T) {
	tc, err := newTokenCipher(testSecretKey, bytes.NewReader(make([]byte, 16)))
	if err != nil {
		t.Fatal(err)
	}
	plain := strings.Repeat("A", 40)
	enc, err := tc.encrypt(plain)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := hex.DecodeString(enc.Content)
	// CTR: different keystream per block even for identical plaintext blocks.
	if bytes.Equal(raw[:16], raw[16:32]) {
		t.Fatal("blocks share a keystream")
	}
	if enc.IV != strings.Repeat("00", 16) {
		t.Fatalf("iv %s", enc.IV)
	}
}

func TestTokenCipherKeyRules(t *testing.T) {
	// padEnd(32) counts code points and the UTF-8 key must be 32 bytes, so
	// only ASCII keys of up to 32 characters work, as in Node.
	cases := map[string]bool{
		"":                            false,
		"short":                       true,
		testSecretKey:                 true,
		testSecretKey + "x":           false,
		strings.Repeat("é", 16):       false, // 32 bytes, 16 code points: padded to 48 bytes
		strings.Repeat("a", 30) + "é": false, // 31 code points + 1 space = 33 bytes
		strings.Repeat("a", 28) + "日": false, // 29 code points + 3 spaces = 34 bytes
	}
	for key, ok := range cases {
		_, err := newTokenCipher(key, bytes.NewReader(nil))
		if (err == nil) != ok {
			t.Errorf("key %q: err=%v, want ok=%v", key, err, ok)
		}
	}
}

func TestNodeHexAndUTF8(t *testing.T) {
	if got := nodeHex("0a0Bzz0c"); !bytes.Equal(got, []byte{0x0a, 0x0b}) {
		t.Fatalf("stops at invalid pair: %x", got)
	}
	if got := nodeHex("abc"); !bytes.Equal(got, []byte{0xab}) {
		t.Fatalf("drops odd tail: %x", got)
	}
	if got := nodeUTF8([]byte{'a', 0xff, 0xfe, 'b'}); got != "a\uFFFD\uFFFDb" {
		t.Fatalf("invalid bytes: %q", got)
	}
	if got := nodeUTF8([]byte("ñ🐻")); got != "ñ🐻" {
		t.Fatalf("valid text changed: %q", got)
	}
	tc, _ := newTokenCipher(testSecretKey, bytes.NewReader(nil))
	if _, _, err := tc.decrypt("00ff", "abcd"); err == nil {
		t.Fatal("short iv must fail like createDecipheriv")
	}
}

func TestJavaScriptTextHelpers(t *testing.T) {
	if got := jsTrim("\ufeff\u3000 hola \u2028\u00a0"); got != "hola" {
		t.Fatalf("jsTrim %q", got)
	}
	if got := jsTrim("\u0085x\u0085"); got != "\u0085x\u0085" {
		t.Fatalf("NEL is not JavaScript whitespace: %q", got)
	}
	if got := runePrefix("ñandú🐻xyz", 6); got != "ñandú🐻" {
		t.Fatalf("runePrefix %q", got)
	}
	if got := runePrefix("ab", 5); got != "ab" {
		t.Fatalf("runePrefix short %q", got)
	}
	for in, want := range map[string]float64{" 1700000000": 1700000000, "-5x": -5, "+7": 7, "12.9": 12} {
		if got, ok := parseIntJS(in); !ok || got != want {
			t.Errorf("parseInt(%q) = %v %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "abc", "-", " "} {
		if _, ok := parseIntJS(in); ok {
			t.Errorf("parseInt(%q) should be NaN", in)
		}
	}
	for in, want := range map[float64]string{1700007200: "1700007200", 1.5: "1.5", 0: "0", -3: "-3", 1e21: "1e+21", 1e-7: "1e-7"} {
		if got := jsNumberString(in); got != want {
			t.Errorf("String(%v) = %q, want %q", in, got, want)
		}
	}
	if got := scrub("token=abcd1234 again abcd1234", "abcd1234", "", "ab"); got != "token=[redacted] again [redacted]" {
		t.Fatalf("scrub %q", got)
	}
}

func TestSecretNeverFormatsRawValue(t *testing.T) {
	s := Secret("oauth-secret-ñ🐻")
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	logger.Info("x", "token", s)
	raw, _ := json.Marshal(map[string]any{"token": s})
	outputs := []string{
		fmt.Sprint(s), fmt.Sprintf("%s %v %q %x %X %#v %+v", s, s, s, s, s, s, s),
		fmt.Sprintf("%v", struct{ T Secret }{s}), string(raw), buf.String(),
	}
	for _, out := range outputs {
		if strings.Contains(out, "oauth-secret") || strings.Contains(out, hex.EncodeToString([]byte(s))) {
			t.Fatalf("secret leaked: %s", out)
		}
	}
	if s.Reveal() != "oauth-secret-ñ🐻" || s.Len() != 15 {
		t.Fatalf("reveal %q len %d", s.Reveal(), s.Len())
	}
	if fp := s.Fingerprint(); !strings.HasPrefix(fp, "sha256:") || len(fp) != 19 {
		t.Fatalf("fingerprint %q", fp)
	}
	if Secret("").String() != "" || Secret("").Fingerprint() != "" {
		t.Fatal("empty secret should print empty")
	}
}
