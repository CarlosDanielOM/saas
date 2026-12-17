package widgets

import (
	"context"
	"strings"
	"testing"

	"dimacron/internal/platform"
)

func overlayHarness(secret string) (*Client, *fakeStore) {
	store := newFakeStore()
	store.premium["123"] = true
	store.premium["456"] = true
	env := &platform.Env{Vars: platform.MapVars{"SECRET_KEY": secret}}
	client := newClientWithDeps(env, store, nil, nil, &testRandom{}, newTestClock(1000))
	return client, store
}

func TestOverlayTokenLifecycle(t *testing.T) {
	ctx := context.Background()
	client, store := overlayHarness("0123456789abcdef0123456789abcdef")
	initial, err := client.OverlayTokenState(ctx, "123")
	if err != nil {
		t.Fatal(err)
	}
	if initial.Token != nil || initial.Exists || initial.Version != nil {
		t.Fatalf("initial token state = %+v", initial)
	}
	created, err := client.UpdateOverlayToken(ctx, "123", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if created.Token == nil || len(*created.Token) != 43 || !created.Exists || created.Version == nil || *created.Version != overlayTokenHash(*created.Token) {
		t.Fatalf("created = %+v", created)
	}
	token := *created.Token
	doc := store.doc("123")
	if doc.Revision != 1 || doc.TokenHash == nil || *doc.TokenHash != overlayTokenHash(token) || doc.OverlayToken == nil || doc.OverlayToken.IV == "" || doc.OverlayToken.Content == "" {
		t.Fatalf("stored token doc = %+v", doc)
	}
	state, err := client.OverlayTokenState(ctx, "123")
	if err != nil {
		t.Fatal(err)
	}
	if state.Token == nil || *state.Token != token || !state.Exists || state.Version == nil || *state.Version != overlayTokenHash(token) {
		t.Fatalf("reread = %+v want token %q", state, token)
	}
	again, err := client.UpdateOverlayToken(ctx, "123", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Token == nil || *again.Token != token || store.doc("123").Revision != 1 {
		t.Fatalf("idempotent retrieve = %+v revision=%d", again, store.doc("123").Revision)
	}

	rotated, err := client.UpdateOverlayToken(ctx, "123", map[string]any{"rotate": true, "version": *created.Version})
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Token == nil || *rotated.Token == token || len(*rotated.Token) != 43 || store.doc("123").Revision != 2 {
		t.Fatalf("rotated = %+v revision=%d", rotated, store.doc("123").Revision)
	}
	newToken := *rotated.Token
	for _, body := range []map[string]any{
		{"rotate": true, "version": "wrong"},
		{"rotate": true, "version": *created.Version},
		{"rotate": true},
	} {
		_, err := client.UpdateOverlayToken(ctx, "123", body)
		if testErrorCode(err) != "overlay_link_conflict" {
			t.Fatalf("rotate conflict %v error = %v", body, err)
		}
		if widgetErr, ok := err.(*WidgetError); !ok || widgetErr.Status != 409 {
			t.Fatalf("rotate conflict status = %#v", err)
		}
	}
	if _, err := client.UpdateOverlayToken(ctx, "123", map[string]any{"token": token}); testErrorCode(err) != "overlay_link_invalid" {
		t.Fatalf("old token save error = %v", err)
	}
	restored, err := client.UpdateOverlayToken(ctx, "123", map[string]any{"token": newToken})
	if err != nil {
		t.Fatal(err)
	}
	if restored.Token == nil || *restored.Token != newToken || store.doc("123").Revision != 2 {
		t.Fatalf("restore = %+v revision=%d", restored, store.doc("123").Revision)
	}
	rotatedAgain, err := client.RotateToken(ctx, "123")
	if err != nil {
		t.Fatal(err)
	}
	if rotatedAgain == newToken || len(rotatedAgain) != 43 {
		t.Fatalf("rotateToken = %q", rotatedAgain)
	}
	allowed, err := client.AuthorizeOverlay(ctx, "123", rotatedAgain)
	if err != nil || !allowed {
		t.Fatalf("authorize valid = %v err=%v", allowed, err)
	}
	if allowed, err := client.AuthorizeOverlay(ctx, "123", "c"+strings.Repeat("d", 42)); err != nil || allowed {
		t.Fatalf("authorize wrong token = %v err=%v", allowed, err)
	}
	if allowed, _ := client.AuthorizeOverlay(ctx, "123", "short"); allowed {
		t.Fatal("short token authorized")
	}
	if allowed, _ := client.AuthorizeOverlay(ctx, "bad", rotatedAgain); allowed {
		t.Fatal("bad channel authorized")
	}
	store.premium["123"] = false
	if allowed, _ := client.AuthorizeOverlay(ctx, "123", rotatedAgain); allowed {
		t.Fatal("non-premium authorized")
	}
	if _, err := client.OverlayTokenState(ctx, "123"); testErrorCode(err) != "premium_required" {
		t.Fatalf("non-premium state error = %v", err)
	}
}

func TestOverlayTokenInvalidInputsRecoveryAndSecrets(t *testing.T) {
	ctx := context.Background()
	client, store := overlayHarness("0123456789abcdef0123456789abcdef")
	for index, input := range []any{
		nil,
		[]any{},
		"token",
		map[string]any{"unknown": true},
		map[string]any{"rotate": "yes"},
		map[string]any{"rotate": true, "token": "A" + strings.Repeat("b", 42)},
		map[string]any{"token": "short"},
		map[string]any{"token": strings.Repeat("!", 43)},
		map[string]any{"token": nil},
	} {
		if _, err := client.UpdateOverlayToken(ctx, "123", input); testErrorCode(err) != "invalid" {
			t.Fatalf("invalid input %d error = %v", index, err)
		}
	}
	if _, err := client.UpdateOverlayToken(ctx, "bad", map[string]any{}); testErrorCode(err) != "invalid" {
		t.Fatalf("invalid channel error = %v", err)
	}

	legacyToken := "A" + strings.Repeat("b", 42)
	legacyHash := overlayTokenHash(legacyToken)
	store.premium["456"] = true
	store.put("456", &Stored{Revision: 3, TokenHash: ptrString(legacyHash)})
	legacyState, err := client.OverlayTokenState(ctx, "456")
	if err != nil {
		t.Fatal(err)
	}
	if legacyState.Token != nil || !legacyState.Exists || legacyState.Version == nil || *legacyState.Version != legacyHash {
		t.Fatalf("legacy state = %+v", legacyState)
	}
	_, err = client.UpdateOverlayToken(ctx, "456", map[string]any{})
	if testErrorCode(err) != "overlay_link_recovery_required" {
		t.Fatalf("recovery required error = %v", err)
	}
	if widgetErr, ok := err.(*WidgetError); !ok || widgetErr.Status != 409 {
		t.Fatalf("recovery status = %#v", err)
	}
	recovered, err := client.UpdateOverlayToken(ctx, "456", map[string]any{"token": legacyToken})
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Token == nil || *recovered.Token != legacyToken || store.doc("456").Revision != 3 {
		t.Fatalf("recovered = %+v revision=%d", recovered, store.doc("456").Revision)
	}
	reread, err := client.OverlayTokenState(ctx, "456")
	if err != nil || reread.Token == nil || *reread.Token != legacyToken {
		t.Fatalf("legacy reread = %+v err=%v", reread, err)
	}

	store.put("456", &Stored{
		Revision:     0,
		TokenHash:    ptrString(legacyHash),
		OverlayToken: &EncryptedOverlayToken{IV: "zz", Content: "zz"},
	})
	corrupt, err := client.OverlayTokenState(ctx, "456")
	if err != nil {
		t.Fatal(err)
	}
	if corrupt.Token != nil || !corrupt.Exists || corrupt.Version == nil || *corrupt.Version != legacyHash {
		t.Fatalf("corrupt state = %+v", corrupt)
	}

	noSecretStore := newFakeStore()
	noSecretStore.premium["123"] = true
	noSecret := newClientWithDeps(&platform.Env{Vars: platform.MapVars{}}, noSecretStore, nil, nil, &testRandom{}, newTestClock(1000))
	if _, err := noSecret.UpdateOverlayToken(ctx, "123", map[string]any{}); err == nil || !errorContains(err, "SECRET_KEY is not set") {
		t.Fatalf("missing secret error = %v", err)
	}
	badKey := "0123456789abcdef0123456789abcdefñ"
	badKeyClient := newClientWithDeps(&platform.Env{Vars: platform.MapVars{"SECRET_KEY": badKey}}, newFakeStore(), nil, nil, &testRandom{}, newTestClock(1000))
	badKeyClient.store.(*fakeStore).premium["123"] = true
	if _, err := badKeyClient.UpdateOverlayToken(ctx, "123", map[string]any{}); err == nil || !errorContains(err, "32 bytes") {
		t.Fatalf("bad secret bytes error = %v", err)
	}
}
