package main

import (
	"crypto/subtle"
	"errors"
	"fmt"
)

const (
	listenAddr   = ":3212"
	minKeyBytes  = 32
	maxKeyBytes  = 512
	envDatabase  = "DATABASE_URL"
	envIngestKey = "GROWTH_INGEST_KEY"
	envReadKey   = "GROWTH_READ_KEY"
)

type config struct {
	DatabaseURL string
	IngestKey   string
	ReadKey     string
}

// loadConfig reads and checks the environment. Errors name variables, never values.
func loadConfig(getenv func(string) string) (config, error) {
	c := config{
		DatabaseURL: getenv(envDatabase),
		IngestKey:   getenv(envIngestKey),
		ReadKey:     getenv(envReadKey),
	}
	if c.DatabaseURL == "" {
		return c, errors.New(envDatabase + " is required")
	}
	if err := checkKey(envIngestKey, c.IngestKey); err != nil {
		return c, err
	}
	if err := checkKey(envReadKey, c.ReadKey); err != nil {
		return c, err
	}
	if subtle.ConstantTimeCompare([]byte(c.IngestKey), []byte(c.ReadKey)) == 1 {
		return c, errors.New(envIngestKey + " and " + envReadKey + " must be different")
	}
	return c, nil
}

func checkKey(name, v string) error {
	if len(v) < minKeyBytes || len(v) > maxKeyBytes {
		return fmt.Errorf("%s must be %d to %d bytes", name, minKeyBytes, maxKeyBytes)
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return fmt.Errorf("%s must be printable ASCII without spaces", name)
		}
	}
	return nil
}
