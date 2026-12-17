package lab

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"dimacron/internal/core"
)

const mongoBase = "mongodb://mongo:27017/"
const mongoURI = mongoBase + "cron_trio_lab"

func required() core.MapVars {
	return core.MapVars{
		"SAAS_TARGET":            "cron-trio-lab",
		"MONGO_URI":              mongoURI,
		"DRAGONFLY_HOST":         "redis",
		"DRAGONFLY_PORT":         "6379",
		"PATH":                   "/usr/local/bin:/usr/bin:/bin",
		"HOME":                   "/home/cron",
		"TZ":                     "UTC",
		"GOMAXPROCS":             "1",
		"OBSERVABILITY_DISABLED": "true",
	}
}

func guard(get func(string) string) error {
	for key, expected := range required() {
		if get(key) != expected {
			return fmt.Errorf("refusing to run outside disposable lab: incorrect %s", key)
		}
	}
	return nil
}

// Run owns its process. Even libraries using os.Getenv must never pick up
// credentials or proxy settings from the launch environment.
func isolate() error {
	if err := guard(os.Getenv); err != nil {
		return err
	}
	os.Clearenv()
	for k, v := range required() {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return nil
}

func dbName(name string) string {
	return "cron_trio_lab_" + strings.ReplaceAll(name, "-", "_")
}

var variable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

func loopbackURL(value string) bool {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Hostname() != "127.0.0.1" {
		return false
	}
	port, err := strconv.ParseUint(u.Port(), 10, 16)
	return err == nil && port > 0 && u.Host == "127.0.0.1:"+u.Port()
}

func environment(name string, overrides map[string]string) (core.MapVars, error) {
	return settings(name, overrides, false)
}

func settings(name string, overrides map[string]string, injected bool) (core.MapVars, error) {
	if !slices.Contains(workers[:], name) {
		return nil, errors.New("unknown lab worker")
	}
	if injected && name == "domain-events" {
		return nil, errors.New("domain-events must run through the candidate binary")
	}
	fakeGrowth := injected && (name == "growth-delivery" || name == "growth-commercial")
	v := required()
	v["MONGO_URI"] = mongoBase + dbName(name)
	v["CRON_SUPERVISOR"] = "true"
	v["CRON_WORKER_NAME"] = name
	for key, value := range overrides {
		_, fixed := v[key]
		if fixed || !variable.MatchString(key) || strings.ContainsRune(value, 0) ||
			strings.HasPrefix(key, "MONGO") || strings.HasPrefix(key, "REDIS") ||
			strings.HasPrefix(key, "DRAGONFLY") || strings.HasPrefix(key, "SAAS_") ||
			strings.HasPrefix(key, "LD_") || strings.HasPrefix(key, "CRON_") ||
			strings.HasSuffix(key, "PROXY") || key == "GODEBUG" || key == "GOTOOLCHAIN" ||
			strings.HasPrefix(key, "PYTHON") || key == "TMPDIR" || key == "BASH_ENV" || key == "ENV" {
			return nil, errors.New("unsafe fixture environment override")
		}
		if fakeGrowth && key == "GROWTH_URL" && value == "http://dima-growth:3212" {
			// Only the in-memory transport sees this exact private origin.
		} else if strings.HasSuffix(key, "_HOST") {
			if value != "127.0.0.1" {
				return nil, fmt.Errorf("non-loopback host in %s", key)
			}
		} else if strings.Contains(value, "://") || strings.HasSuffix(key, "_URL") ||
			strings.HasSuffix(key, "_URI") || strings.HasSuffix(key, "_ENDPOINT") {
			if !loopbackURL(value) {
				return nil, fmt.Errorf("unsafe fixture URL in %s", key)
			}
		}
		v[key] = value
	}
	if fakeGrowth {
		// Leave deliberately conflicting role keys intact for rejection tests.
		return v, nil
	}
	// Match resolveWorkerLaunch credential separation even with fixture keys.
	if name != "growth-commercial" {
		delete(v, "GROWTH_BUSINESS_KEY")
	}
	if name == "growth-delivery" {
		delete(v, "GROWTH_HMAC_KEY")
	} else {
		delete(v, "GROWTH_INGEST_KEY")
		if name != "growth-commercial" {
			delete(v, "GROWTH_URL")
		}
	}
	return v, nil
}
