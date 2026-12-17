package lab

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	disposableMongoHost = "mongo"
	disposableMongoPort = "27017"
	disposableRedisHost = "redis"
	disposableRedisPort = "6379"

	defaultPathValue = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

var (
	envNameRE = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	dbNameRE  = regexp.MustCompile(`^cron_go_lab(_[a-z0-9_]+)?$`)

	// Reserved names are owned by lab and cannot be overridden by a test.
	reservedEnv = map[string]struct{}{
		"PATH":               {},
		"HOME":               {},
		"LANG":               {},
		"LC_ALL":             {},
		"TZ":                 {},
		"NODE_ENV":           {},
		"SAAS_TARGET":        {},
		"MONGO_URI":          {},
		"DRAGONFLY_HOST":     {},
		"DRAGONFLY_PORT":     {},
		"DRAGONFLY_USERNAME": {},
		"DRAGONFLY_PASSWORD": {},
		"CRON_SUPERVISOR":    {},
		"CRON_WORKER_NAME":   {},
	}

	// infrastructureEnv names are validated by their dedicated validators instead of
	// the provider endpoint validator.
	infrastructureEnv = map[string]struct{}{
		"MONGO_URI":          {},
		"DRAGONFLY_HOST":     {},
		"DRAGONFLY_PORT":     {},
		"DRAGONFLY_USERNAME": {},
		"DRAGONFLY_PASSWORD": {},
		"SAAS_TARGET":        {},
	}
)

// fixtureConfig is the validated, sanitized infrastructure configuration read
// from the check runner's allowlisted process environment.
type fixtureConfig struct {
	mongoURI      *url.URL // canonical base URI; database path is validated
	mongoHostPort string   // always mongo:27017
	dragonflyHost string   // always redis
	redisAddr     string   // always redis:6379
}

type lookupFunc func(string) (string, bool)

// loadFixtureConfig reads only allowlisted infrastructure variables. No other
// process environment is inherited or inspected.
func loadFixtureConfig(lookup lookupFunc) (fixtureConfig, error) {
	if lookup == nil {
		return fixtureConfig{}, fmt.Errorf("nil environment lookup")
	}
	var cfg fixtureConfig

	target, _ := lookup("SAAS_TARGET")
	if target != Target {
		return cfg, fmt.Errorf("SAAS_TARGET must be exactly %q (got %q)", Target, target)
	}

	rawMongo, ok := lookup("MONGO_URI")
	if !ok || strings.TrimSpace(rawMongo) == "" {
		return cfg, fmt.Errorf("MONGO_URI is required")
	}
	baseURI, err := parseMongoURI(rawMongo)
	if err != nil {
		return cfg, fmt.Errorf("MONGO_URI: %w", err)
	}
	cfg.mongoURI = baseURI
	cfg.mongoHostPort = net.JoinHostPort(disposableMongoHost, disposableMongoPort)

	rawHost, ok := lookup("DRAGONFLY_HOST")
	if !ok {
		return cfg, fmt.Errorf("DRAGONFLY_HOST is required")
	}
	host, err := validateRedisHost(rawHost)
	if err != nil {
		return cfg, fmt.Errorf("DRAGONFLY_HOST: %w", err)
	}
	cfg.dragonflyHost = host

	rawPort, _ := lookup("DRAGONFLY_PORT")
	port, err := validateRedisPort(rawPort)
	if err != nil {
		return cfg, fmt.Errorf("DRAGONFLY_PORT: %w", err)
	}
	cfg.redisAddr = net.JoinHostPort(host, port)

	if username, _ := lookup("DRAGONFLY_USERNAME"); strings.TrimSpace(username) != "" {
		return cfg, fmt.Errorf("DRAGONFLY_USERNAME is not allowed: disposable redis has no credentials")
	}
	if password, _ := lookup("DRAGONFLY_PASSWORD"); password != "" {
		return cfg, fmt.Errorf("DRAGONFLY_PASSWORD is not allowed: disposable redis has no credentials")
	}
	return cfg, nil
}

// parseMongoURI validates the base Mongo URI and returns a canonical sanitized
// copy: mongodb://mongo:27017/<validated-db> (plus any non-credential query).
func parseMongoURI(raw string) (*url.URL, error) {
	if strings.TrimSpace(raw) != raw || raw == "" {
		return nil, fmt.Errorf("must be a non-empty URI without surrounding whitespace")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if u.Scheme != "mongodb" {
		return nil, fmt.Errorf("scheme must be exactly mongodb (not %q; mongodb+srv is forbidden)", u.Scheme)
	}
	if u.Opaque != "" {
		return nil, fmt.Errorf("opaque URI form is not allowed")
	}
	if u.User != nil {
		return nil, fmt.Errorf("credentials are not allowed in MONGO_URI")
	}
	if u.Fragment != "" {
		return nil, fmt.Errorf("fragments are not allowed in MONGO_URI")
	}
	if strings.ToLower(u.Hostname()) != disposableMongoHost {
		return nil, fmt.Errorf("host must be exactly %q (got %q)", disposableMongoHost, u.Hostname())
	}
	port := u.Port()
	if port == "" {
		port = disposableMongoPort
	}
	if port != disposableMongoPort {
		return nil, fmt.Errorf("port must be %s (got %q)", disposableMongoPort, port)
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	if dbName == "" {
		return nil, fmt.Errorf("database name is required")
	}
	if strings.Contains(dbName, "/") {
		return nil, fmt.Errorf("database name must not contain '/': %q", dbName)
	}
	if err := validateTestDBName(dbName); err != nil {
		return nil, err
	}
	clean := &url.URL{
		Scheme:   "mongodb",
		Host:     net.JoinHostPort(disposableMongoHost, disposableMongoPort),
		Path:     "/" + dbName,
		RawQuery: u.RawQuery,
	}
	return clean, nil
}

func validateTestDBName(name string) error {
	if !strings.HasPrefix(name, TestDBPrefix) {
		return fmt.Errorf("test database %q must start with %q", name, TestDBPrefix)
	}
	if !dbNameRE.MatchString(name) {
		return fmt.Errorf("test database %q must match %s", name, dbNameRE.String())
	}
	return nil
}

func validateRedisHost(raw string) (string, error) {
	host := strings.TrimSpace(raw)
	if host == "" {
		return "", fmt.Errorf("is required")
	}
	if host != disposableRedisHost {
		return "", fmt.Errorf("must be exactly %q for the disposable redis:6379 fixture (got %q)", disposableRedisHost, host)
	}
	return host, nil
}

func validateRedisPort(raw string) (string, error) {
	port := strings.TrimSpace(raw)
	if port == "" {
		return disposableRedisPort, nil
	}
	n, err := strconv.Atoi(port)
	if err != nil || n != 6379 {
		return "", fmt.Errorf("must be %s (got %q)", disposableRedisPort, raw)
	}
	return disposableRedisPort, nil
}

// testDatabaseName returns the deterministic per-worker database name.
func testDatabaseName(worker string) string {
	return TestDBPrefix + "_" + strings.ReplaceAll(worker, "-", "_")
}

// buildMongoURI returns the child URI for one per-test database on the
// validated disposable Mongo endpoint.
func buildMongoURI(base *url.URL, dbName string) (string, error) {
	if base == nil {
		return "", fmt.Errorf("nil base MONGO_URI")
	}
	if err := validateTestDBName(dbName); err != nil {
		return "", err
	}
	u := &url.URL{
		Scheme:   "mongodb",
		Host:     net.JoinHostPort(disposableMongoHost, disposableMongoPort),
		Path:     "/" + dbName,
		RawQuery: base.RawQuery,
	}
	return u.String(), nil
}

// validateEnvEntry checks the key/value shape and UTF-8 validity of one entry.
func validateEnvEntry(key, value string) error {
	if !envNameRE.MatchString(key) {
		return fmt.Errorf("environment variable name %q must match %s", key, envNameRE.String())
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("environment variable %s value is not valid UTF-8", key)
	}
	if strings.ContainsAny(value, "\x00\r\n") {
		return fmt.Errorf("environment variable %s value must not contain NUL, CR or LF", key)
	}
	return nil
}

// validateEndpointValue enforces that provider endpoints and provider hosts are
// loopback-only and carry no credentials. Disposable infrastructure variables
// are checked separately by loadFixtureConfig.
func validateEndpointValue(key, value string) error {
	if value == "" {
		return nil
	}
	if strings.Contains(value, "://") || isURLKey(key) {
		u, err := url.Parse(value)
		if err != nil {
			return fmt.Errorf("environment variable %s must be a valid absolute URL: %w", key, err)
		}
		if u.User != nil {
			return fmt.Errorf("environment variable %s must not contain URL credentials", key)
		}
		if u.Scheme == "" || u.Hostname() == "" {
			return fmt.Errorf("environment variable %s must be an absolute URL with a host", key)
		}
		switch strings.ToLower(u.Scheme) {
		case "http", "https", "ws", "wss", "redis", "rediss":
		default:
			return fmt.Errorf("environment variable %s uses forbidden URL scheme %q", key, u.Scheme)
		}
		if !isLoopbackHost(u.Hostname()) {
			return fmt.Errorf("environment variable %s must target loopback only (got host %q)", key, u.Hostname())
		}
		return nil
	}
	if isHostKey(key) || isEndpointKey(key) {
		host := strings.TrimSpace(value)
		if host == "" {
			return nil
		}
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if strings.ContainsAny(host, "/@ \t") {
			return fmt.Errorf("environment variable %s must be a bare loopback host (got %q)", key, value)
		}
		if !isLoopbackHost(strings.Trim(host, "[]")) {
			return fmt.Errorf("environment variable %s must target loopback only (got %q)", key, value)
		}
	}
	return nil
}

func isURLKey(key string) bool {
	return strings.HasSuffix(key, "_URL") || strings.HasSuffix(key, "_URI")
}

func isHostKey(key string) bool {
	return strings.HasSuffix(key, "_HOST") || strings.HasSuffix(key, "_HOSTNAME")
}

func isEndpointKey(key string) bool {
	return key == "S3_ENDPOINT" || strings.HasSuffix(key, "_ENDPOINT")
}

func isLoopbackHost(host string) bool {
	if host == "" {
		return false
	}
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// baseEnvFor constructs the complete sanitized child environment for one
// invocation. Nothing is inherited from the runner process.
func (s *Suite) baseEnvFor(worker string) map[string]string {
	return map[string]string{
		"PATH":             defaultPathValue,
		"HOME":             "/tmp",
		"LANG":             "C.UTF-8",
		"LC_ALL":           "C.UTF-8",
		"TZ":               "UTC",
		"NODE_ENV":         "production",
		"SAAS_TARGET":      Target,
		"MONGO_URI":        s.mongoURI,
		"DRAGONFLY_HOST":   s.dragonflyHost,
		"DRAGONFLY_PORT":   disposableRedisPort,
		"CRON_SUPERVISOR":  "true",
		"CRON_WORKER_NAME": worker,
	}
}

// mergeEnv validates explicit test environment and overlays it on the base.
func (s *Suite) mergeEnv(worker string, extra map[string]string) (map[string]string, error) {
	base := s.baseEnvFor(worker)
	merged := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		if err := validateEnvEntry(k, v); err != nil {
			return nil, fmt.Errorf("base environment: %w", err)
		}
		merged[k] = v
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := extra[k]
		if _, reserved := reservedEnv[k]; reserved {
			return nil, fmt.Errorf("environment variable %s is managed by lab and cannot be overridden", k)
		}
		if err := validateEnvEntry(k, v); err != nil {
			return nil, err
		}
		merged[k] = v
	}
	allKeys := make([]string, 0, len(merged))
	for k := range merged {
		allKeys = append(allKeys, k)
	}
	sort.Strings(allKeys)
	for _, k := range allKeys {
		if _, infra := infrastructureEnv[k]; infra {
			continue
		}
		if err := validateEndpointValue(k, merged[k]); err != nil {
			return nil, err
		}
	}
	return merged, nil
}

// envList renders an environment map in deterministic sorted KEY=VALUE order.
func envList(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}
