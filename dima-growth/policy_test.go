package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDatabaseTrust(t *testing.T) {
	certificate := func(host string) (string, *x509.Certificate) {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		c := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
		der, err := x509.CreateCertificate(rand.Reader, c, c, pub, key)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(der), parsed
	}
	a, first := certificate("postgres")
	b, second := certificate("postgres")
	wrong, _ := certificate("wrong")
	cfg, err := poolConfig("postgres://growth@db/growth?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "garbage", wrong, a + ","} {
		if configureTrust(cfg, bad) == nil {
			t.Fatal("accepted invalid trust")
		}
	}
	for _, anchors := range []string{a, a + "," + b} {
		if err := configureTrust(cfg, anchors); err != nil {
			t.Fatal(err)
		}
		c := cfg.ConnConfig.TLSConfig
		if c.InsecureSkipVerify || cfg.ConnConfig.ChannelBinding != "require" {
			t.Fatal("unverified database")
		}
		opts := x509.VerifyOptions{Roots: c.RootCAs, DNSName: c.ServerName}
		if _, err := first.Verify(opts); err != nil {
			t.Fatal(err)
		}
		if _, err := second.Verify(opts); (err == nil) == (anchors == a) {
			t.Fatal("rotation failed")
		}
	}
}

func TestPreferencesShape(t *testing.T) {
	p := preferences{Analytics: true, Same: true}
	good, _ := json.Marshal(p)
	if parsed, err := parsePreferences(strings.NewReader(string(good))); err != nil || parsed != p {
		t.Fatal(err)
	}
	for _, bad := range []string{"{}", string(good) + "{}", strings.Replace(string(good), "true", "null", 1),
		strings.Replace(string(good), "true", "false", 1), strings.Replace(string(good), "0", "1.5", 1),
		`{"version":1,` + string(good[1:]), `{"extra":true,` + string(good[1:])} {
		if _, err := parsePreferences(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted invalid preferences")
		}
	}
	cfg := config{ReadKey: testReadKey, IngestKey: testIngestKey}
	w := httptest.NewRecorder()
	newServer(cfg, &fakeStore{}).routes().ServeHTTP(w, httptest.NewRequest("GET", "/v1/signals", nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}

func TestStorePreferences(t *testing.T) {
	s, ctx := testStore(t)
	pool := s.pool.Load()
	creator := ref('c')
	var seq int
	add := func(when time.Time) Event {
		seq++
		e := Event{ID: fmt.Sprintf("%032x", seq), OccurredAt: when, CreatorRef: creator, Type: "product_action", eventDetails: eventDetails{ProductAction: "voice_selected"}}
		e.fingerprint = fingerprint(&e)
		if _, err := s.ingest(ctx, []Event{e}); err != nil {
			t.Fatal(err)
		}
		return e
	}
	count := func(want int) {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_signals WHERE creator_ref=$1 AND purpose='same_product_offers'`, creator).Scan(&n); err != nil || n != want {
			t.Fatalf("expected %d, got %d: %v", want, n, err)
		}
	}
	set := func(p preferences) preferences {
		t.Helper()
		out, err := setPreferences(ctx, pool, creator, p)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	now := time.Now()
	old := add(now.Add(-time.Hour))
	skew := add(now.Add(2 * time.Minute))
	count(0)
	initial := preferences{Analytics: true, Wrapped: true, Same: true}
	p := set(initial)
	if p.Version != 1 {
		t.Fatal(p)
	}
	// Simulate clock catch-up without sleeping. A future timestamp from before
	// the grant must still fail the receipt-time condition.
	if _, err := pool.Exec(ctx, `UPDATE growth_product_events SET occurred_at=clock_timestamp() WHERE event_id=$1`, skew.ID); err != nil {
		t.Fatal(err)
	}
	add(now.Add(-time.Minute))
	count(0)
	add(time.Now())
	count(1)
	if set(initial) != p {
		t.Fatal("retry changed grant")
	}
	p.Cross = true
	p = set(p)
	count(1)
	if _, err := setPreferences(ctx, pool, creator, initial); err == nil {
		t.Fatal("stale preferences accepted")
	}
	p.Same = false
	p = set(p)
	add(time.Now())
	count(0)
	p.Same = true
	p = set(p)
	count(0)
	add(time.Now())
	count(1)
	if _, err := s.ingest(ctx, []Event{old}); err != nil {
		t.Fatal(err)
	}
	count(1)
	if _, err := s.cleanup(ctx, now.AddDate(6, 0, 0)); err != nil {
		t.Fatal(err)
	}
	count(0)
	add(time.Now())
	if err := s.erase(ctx, creator); err != nil {
		t.Fatal(err)
	}
	if _, err := setPreferences(ctx, pool, creator, initial); err == nil {
		t.Fatal("erased preferences restored")
	}
	if _, err := s.ingest(ctx, []Event{old}); err == nil {
		t.Fatal("erased event accepted")
	}
	var n int
	if err := pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM growth_product_events)+(SELECT count(*) FROM growth_preferences)").Scan(&n); err != nil || n != 0 {
		t.Fatal(err, n)
	}
}
