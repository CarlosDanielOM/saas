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
	envEraseKey  = "GROWTH_ERASE_KEY"
	envDatabase  = "DATABASE_URL"
	envIngestKey = "GROWTH_INGEST_KEY"
	envReadKey   = "GROWTH_READ_KEY"
)

type config struct {
	Experiments                                                 experimentConfig
	ProductKey, BusinessKey, PreferencesKey, SignalsKey, PGCert string
	EraseKey                                                    string
	DatabaseURL                                                 string
	IngestKey                                                   string
	ReadKey                                                     string
}

// loadConfig reads and checks the environment. Errors name variables, never values.
func loadConfig(getenv func(string) string) (config, error) {
	c := config{
		ProductKey: getenv("GROWTH_PRODUCT_KEY"), BusinessKey: getenv("GROWTH_BUSINESS_KEY"),
		PreferencesKey: getenv("GROWTH_PREFERENCES_KEY"), SignalsKey: getenv("GROWTH_SIGNALS_KEY"),
		PGCert:      getenv("GROWTH_PG_CERT_DER"),
		EraseKey:    getenv(envEraseKey),
		DatabaseURL: getenv(envDatabase),
		IngestKey:   getenv(envIngestKey),
		ReadKey:     getenv(envReadKey),
	}
	if c.DatabaseURL == "" {
		return c, errors.New(envDatabase + " is required")
	}
	var keys []string
	for _, pair := range [][2]string{{envIngestKey, c.IngestKey}, {envReadKey, c.ReadKey}, {envEraseKey, c.EraseKey},
		{"GROWTH_PRODUCT_KEY", c.ProductKey}, {"GROWTH_BUSINESS_KEY", c.BusinessKey},
		{"GROWTH_PREFERENCES_KEY", c.PreferencesKey}, {"GROWTH_SIGNALS_KEY", c.SignalsKey}} {
		name, value := pair[0], pair[1]
		if value == "" && name != envIngestKey && name != envReadKey {
			continue
		}
		if err := checkKey(name, value); err != nil {
			return c, err
		}
		for _, previous := range keys {
			if subtle.ConstantTimeCompare([]byte(previous), []byte(value)) == 1 {
				return c, errors.New("growth role keys must differ")
			}
		}
		keys = append(keys, value)
	}
	exp, err := loadExperimentConfig(getenv)
	if err != nil {
		return c, err
	}
	c.Experiments = exp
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
