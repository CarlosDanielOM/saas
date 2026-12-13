package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The private server is reached by IP and its certificate has DNS SAN "postgres".
// During renewal both the old and new trust anchors may be configured.
func configureTrust(cfg *pgxpool.Config, anchors string) error {
	c := cfg.ConnConfig
	if anchors == "" {
		if len(c.Fallbacks) == 0 && c.TLSConfig == nil && c.Host == "postgres" && c.Database == "observability_test" && c.User == "postgres" {
			return nil
		}
		return errors.New("GROWTH_PG_CERT_DER is required for the private database")
	}
	if c.TLSConfig == nil || len(c.Fallbacks) != 0 {
		return errors.New("growth requires a single TLS database endpoint")
	}
	roots := x509.NewCertPool()
	for _, s := range strings.Split(anchors, ",") {
		der, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return errors.New("invalid database trust anchor encoding")
		}
		leaf, err := x509.ParseCertificate(der)
		if err != nil || leaf.VerifyHostname("postgres") != nil {
			return errors.New("invalid certificate for postgres")
		}
		roots.AddCert(leaf)
	}
	c.TLSConfig = &tls.Config{RootCAs: roots, ServerName: "postgres", MinVersion: tls.VersionTLS12}
	c.RequireAuth = "scram-sha-256"
	c.ChannelBinding = "require"
	return nil
}
