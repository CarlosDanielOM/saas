package growth

import (
	"regexp"

	"dimacron/internal/platform"
)

// ExpectedGrowthURL is the only private engine origin accepted by the growth
// workers and delivery helpers.
const ExpectedGrowthURL = "http://dima-growth:3212"

var growthRoleTokenPattern = regexp.MustCompile(`^[\x21-\x7e]{32,512}$`)

// Roles that never belong to the delivery worker, in the exact order checked by
// growth_delivery.worker.ts.
var deliveryForbiddenRoles = []string{
	"HMAC", "ADMIN_READ", "READ", "BUSINESS", "ERASE", "PREFERENCES", "PRODUCT", "SIGNALS",
}

// ValidRoleToken reports whether a role key matches /^[\x21-\x7e]{32,512}$/.
// The pattern only accepts printable ASCII, so byte and rune lengths agree.
func ValidRoleToken(value string) bool {
	return growthRoleTokenPattern.MatchString(value)
}

// HasRoleKey reports whether GROWTH_<role>_KEY is present and non-empty.
func HasRoleKey(vars platform.Vars, role string) bool {
	return vars != nil && vars.Get("GROWTH_"+role+"_KEY") != ""
}

func deliveryVarsUsable(vars platform.Vars) (inert bool, err error) {
	if vars == nil {
		return true, nil
	}
	url := vars.Get("GROWTH_URL")
	ingest := vars.Get("GROWTH_INGEST_KEY")
	// Keep local and isolated installations with no growth configuration inert.
	if url == "" && ingest == "" {
		return true, nil
	}
	if url != ExpectedGrowthURL || ingest == "" {
		return false, newGrowthError("invalid growth delivery credentials")
	}
	for _, role := range deliveryForbiddenRoles {
		if HasRoleKey(vars, role) {
			return false, newGrowthError("invalid growth delivery credentials")
		}
	}
	return false, nil
}

// ErrGrowthDatabaseUnavailable marks a missing Mongo client/database.
var ErrGrowthDatabaseUnavailable = &GrowthConfigError{message: "growth database unavailable"}

// GrowthConfigError is a fixed, secret-free configuration error.
type GrowthConfigError struct {
	message string
}

func (e *GrowthConfigError) Error() string { return e.message }

func newGrowthError(message string) error { return &GrowthConfigError{message: message} }

// DeliveryEnvConfig is the parsed configuration of the growth-delivery worker.
type DeliveryEnvConfig struct {
	Inert     bool
	URL       string
	IngestKey string
}

// ParseDeliveryEnv validates the delivery worker's role-exclusive environment.
// It returns Inert=true when neither URL nor ingest key is configured.
func ParseDeliveryEnv(vars platform.Vars) (DeliveryEnvConfig, error) {
	inert, err := deliveryVarsUsable(vars)
	if err != nil {
		return DeliveryEnvConfig{}, err
	}
	if inert {
		return DeliveryEnvConfig{Inert: true}, nil
	}
	return DeliveryEnvConfig{
		URL:       vars.Get("GROWTH_URL"),
		IngestKey: vars.Get("GROWTH_INGEST_KEY"),
	}, nil
}
