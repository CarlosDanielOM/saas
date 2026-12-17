package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"dimacron/checks/lab"
)

func init() {
	lab.Register("growth-commercial", streamGrowthCommercialCase)
	lab.Register("growth-delivery", streamGrowthDeliveryCase)
}

const (
	streamGrowthBusinessText = "Growth commercial: Polar billing journal and AI credit receipts to the private growth engine (read only)"
	streamGrowthDeliveryText = "Growth delivery: leased runtime events to the private growth engine"
)

func streamSeedGrowthSentinel(ctx context.Context, s *lab.Suite) error {
	if err := s.Redis.Set(ctx, "stream:growth:sentinel", "sentinel-é😀", 0).Err(); err != nil {
		return fmt.Errorf("seed growth redis sentinel: %w", err)
	}
	if err := streamInsert(ctx, s, streamGrowthOutboxCollection, bson.M{
		"_id":        "preexisting-outbox-row",
		"body":       `{"type":"visit","platform":"twitch","anon_ref":"` + strings.Repeat("a", 64) + `","event_id":"` + strings.Repeat("b", 32) + `"}`,
		"attempts":   int64(0),
		"next_at":    time.Now().UTC().Add(time.Hour),
		"expires_at": time.Now().UTC().Add(48 * time.Hour),
		"lease":      nil,
	}, "seed growth outbox sentinel"); err != nil {
		return err
	}
	return nil
}

func streamRequireGrowthSentinels(ctx context.Context, s *lab.Suite, label string) error {
	value, err := s.Redis.Get(ctx, "stream:growth:sentinel").Result()
	if err != nil {
		return fmt.Errorf("%s: read redis sentinel: %w", label, err)
	}
	if value != "sentinel-é😀" {
		return fmt.Errorf("%s: redis sentinel changed to %q", label, value)
	}
	doc, err := streamRequireFound(ctx, s, streamGrowthOutboxCollection, bson.M{"_id": "preexisting-outbox-row"}, label+" outbox sentinel")
	if err != nil {
		return err
	}
	if streamStringValue(doc["body"]) != `{"type":"visit","platform":"twitch","anon_ref":"`+strings.Repeat("a", 64)+`","event_id":"`+strings.Repeat("b", 32)+`"}` {
		return fmt.Errorf("%s: preexisting outbox body changed: %#v", label, doc["body"])
	}
	if err := streamRequireIntField(doc, "attempts", 0, label+" outbox sentinel attempts"); err != nil {
		return err
	}
	return nil
}

func streamRequireGrowthDryRunText(ctx context.Context, s *lab.Suite, env map[string]string, want, label string) error {
	res, err := s.RunDryRun(ctx, env)
	if err != nil {
		return fmt.Errorf("%s: framework error: %w", label, err)
	}
	if err := streamRequireOK(res, nil, label); err != nil {
		return err
	}
	if err := streamRequireUTF8(res.Stdout, label+" stdout"); err != nil {
		return err
	}
	if got := strings.TrimSpace(res.Stdout); got != want {
		return fmt.Errorf("%s: stdout = %q, want %q", label, got, want)
	}
	if err := streamRequireCount(ctx, s, streamGrowthCommercialStateCollection, bson.M{}, 0, label+" state"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{}, 0, label+" health"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, label+" outbox"); err != nil {
		return err
	}
	return streamRequireGrowthSentinels(ctx, s, label)
}

func streamGrowthCommercialCase(ctx context.Context, s *lab.Suite) error {
	if err := streamSeedGrowthSentinel(ctx, s); err != nil {
		return err
	}
	if err := streamRequireGrowthDryRunText(ctx, s, nil, streamGrowthBusinessText, "growth-commercial dry-run"); err != nil {
		return err
	}
	// Dry-run runs before credential validation and service setup.
	dryRunInvalidEnv := map[string]string{
		"GROWTH_BUSINESS_KEY": "stream-fixture-business-key-0000000000",
	}
	if err := streamRequireGrowthDryRunText(ctx, s, dryRunInvalidEnv, streamGrowthBusinessText, "growth-commercial dry-run invalid setup"); err != nil {
		return err
	}

	// An empty/absent BUSINESS key is inert even when other growth keys exist.
	inertEnv := map[string]string{
		"GROWTH_URL":          "http://127.0.0.1:3212",
		"GROWTH_HMAC_KEY":     "stream-fixture-hmac-key-00000000000000000000",
		"GROWTH_INGEST_KEY":   "stream-fixture-ingest-key-000000000000000000",
		"GROWTH_BUSINESS_KEY": "",
	}
	res, err := s.RunOnceWithTimeout(ctx, inertEnv, 20*time.Second)
	if err != nil {
		return fmt.Errorf("growth-commercial inert: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "growth-commercial inert"); err != nil {
		return err
	}
	if strings.TrimSpace(res.Stdout) != "" {
		return fmt.Errorf("growth-commercial inert wrote unexpected stdout: %q", streamClip(res.Stdout))
	}
	if strings.TrimSpace(res.Stderr) != "" {
		return fmt.Errorf("growth-commercial inert wrote unexpected stderr: %q", streamClip(res.Stderr))
	}
	if err := streamRequireCount(ctx, s, streamGrowthCommercialStateCollection, bson.M{}, 0, "growth-commercial inert state"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{}, 0, "growth-commercial inert health"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, "growth-commercial inert outbox"); err != nil {
		return err
	}
	if err := streamRequireGrowthSentinels(ctx, s, "growth-commercial inert"); err != nil {
		return err
	}

	// Invalid credential combinations fail startup without touching storage.
	invalidCases := []struct {
		label string
		env   map[string]string
	}{
		{
			label: "missing url hmac",
			env: map[string]string{
				"GROWTH_BUSINESS_KEY": "stream-fixture-business-key-0000000000",
			},
		},
		{
			label: "short business token",
			env: map[string]string{
				"GROWTH_URL":          "http://127.0.0.1:3212",
				"GROWTH_HMAC_KEY":     "stream-fixture-hmac-key-00000000000000000000",
				"GROWTH_BUSINESS_KEY": "short-business-key-000000000000",
			},
		},
		{
			label: "role key present with loopback url",
			env: map[string]string{
				"GROWTH_URL":          "http://127.0.0.1:3212",
				"GROWTH_HMAC_KEY":     "stream-fixture-hmac-key-00000000000000000000",
				"GROWTH_BUSINESS_KEY": "stream-fixture-business-key-0000000000",
				"GROWTH_INGEST_KEY":   "stream-fixture-ingest-key-000000000000000000",
			},
		},
	}
	for _, tc := range invalidCases {
		res, err := s.RunOnceWithTimeout(ctx, tc.env, 20*time.Second)
		if err != nil {
			return fmt.Errorf("growth-commercial invalid (%s): framework error: %w", tc.label, err)
		}
		if err := streamRequireExit(res, nil, 1, "growth-commercial invalid ("+tc.label+")"); err != nil {
			return err
		}
		if err := streamRequireUTF8(res.Stderr, "growth-commercial invalid stderr"); err != nil {
			return err
		}
		if err := streamRequireContains(res.Stderr, "invalid growth commercial credentials", "growth-commercial invalid ("+tc.label+")"); err != nil {
			return err
		}
		if err := streamRequireCount(ctx, s, streamGrowthCommercialStateCollection, bson.M{}, 0, "growth-commercial invalid state"); err != nil {
			return err
		}
		if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{}, 0, "growth-commercial invalid health"); err != nil {
			return err
		}
		if err := streamRequireGrowthSentinels(ctx, s, "growth-commercial invalid ("+tc.label+")"); err != nil {
			return err
		}
	}

	// Lab child-process endpoint policy stays strict: the private growth host is
	// still rejected before launch. The configured private URL path is covered
	// separately below IN-PROCESS with a fake HTTP Doer, not by this CLI check.
	if err := streamGrowthRequireLabPrivateURLRejected(ctx, s, map[string]string{
		"GROWTH_URL":          streamGrowthInProcessURL,
		"GROWTH_BUSINESS_KEY": streamGrowthInProcessBusinessKey,
		"GROWTH_HMAC_KEY":     streamGrowthInProcessHMACKey,
	}, "growth-commercial lab private URL"); err != nil {
		return err
	}
	// Complementary IN-PROCESS integration checks (not CLI invocations): the
	// worker runs in this process against shared lab Mongo/Redis with a fake
	// HTTP Doer, fake clock and env only.
	return streamGrowthInProcessCommercial(ctx, s)
}

func streamGrowthDeliveryCase(ctx context.Context, s *lab.Suite) error {
	if err := streamSeedGrowthSentinel(ctx, s); err != nil {
		return err
	}
	if err := streamRequireGrowthDryRunText(ctx, s, nil, streamGrowthDeliveryText, "growth-delivery dry-run"); err != nil {
		return err
	}
	dryRunInvalidEnv := map[string]string{
		"GROWTH_INGEST_KEY": "stream-fixture-ingest-key-000000000000000000",
	}
	if err := streamRequireGrowthDryRunText(ctx, s, dryRunInvalidEnv, streamGrowthDeliveryText, "growth-delivery dry-run invalid setup"); err != nil {
		return err
	}

	// No URL and no INGEST key means inert regardless of unrelated role keys.
	inertEnv := map[string]string{
		"GROWTH_HMAC_KEY":     "stream-fixture-hmac-key-00000000000000000000",
		"GROWTH_BUSINESS_KEY": "stream-fixture-business-key-0000000000",
	}
	res, err := s.RunOnceWithTimeout(ctx, inertEnv, 20*time.Second)
	if err != nil {
		return fmt.Errorf("growth-delivery inert: framework error: %w", err)
	}
	if err := streamRequireOK(res, nil, "growth-delivery inert"); err != nil {
		return err
	}
	if strings.TrimSpace(res.Stdout) != "" {
		return fmt.Errorf("growth-delivery inert wrote unexpected stdout: %q", streamClip(res.Stdout))
	}
	if strings.TrimSpace(res.Stderr) != "" {
		return fmt.Errorf("growth-delivery inert wrote unexpected stderr: %q", streamClip(res.Stderr))
	}
	if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, "growth-delivery inert outbox"); err != nil {
		return err
	}
	if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{}, 0, "growth-delivery inert health"); err != nil {
		return err
	}
	if err := streamRequireGrowthSentinels(ctx, s, "growth-delivery inert"); err != nil {
		return err
	}

	invalidCases := []struct {
		label string
		env   map[string]string
	}{
		{
			label: "ingest without url",
			env: map[string]string{
				"GROWTH_INGEST_KEY": "stream-fixture-ingest-key-000000000000000000",
			},
		},
		{
			label: "loopback url with ingest and hmac",
			env: map[string]string{
				"GROWTH_URL":        "http://127.0.0.1:3212",
				"GROWTH_INGEST_KEY": "stream-fixture-ingest-key-000000000000000000",
				"GROWTH_HMAC_KEY":   "stream-fixture-hmac-key-00000000000000000000",
			},
		},
		{
			label: "loopback url without ingest",
			env: map[string]string{
				"GROWTH_URL": "http://127.0.0.1:3212",
			},
		},
	}
	for _, tc := range invalidCases {
		res, err := s.RunOnceWithTimeout(ctx, tc.env, 20*time.Second)
		if err != nil {
			return fmt.Errorf("growth-delivery invalid (%s): framework error: %w", tc.label, err)
		}
		if err := streamRequireExit(res, nil, 1, "growth-delivery invalid ("+tc.label+")"); err != nil {
			return err
		}
		if err := streamRequireUTF8(res.Stderr, "growth-delivery invalid stderr"); err != nil {
			return err
		}
		if err := streamRequireContains(res.Stderr, "invalid growth delivery credentials", "growth-delivery invalid ("+tc.label+")"); err != nil {
			return err
		}
		if err := streamRequireCount(ctx, s, streamGrowthOutboxCollection, bson.M{}, 1, "growth-delivery invalid outbox"); err != nil {
			return err
		}
		if err := streamRequireCount(ctx, s, streamGrowthHealthCollection, bson.M{}, 0, "growth-delivery invalid health"); err != nil {
			return err
		}
		if err := streamRequireGrowthSentinels(ctx, s, "growth-delivery invalid ("+tc.label+")"); err != nil {
			return err
		}
	}

	// Lab child-process endpoint policy stays strict: the private growth host is
	// still rejected before launch. The configured private URL path is covered
	// separately below IN-PROCESS with a fake HTTP Doer, not by this CLI check.
	if err := streamGrowthRequireLabPrivateURLRejected(ctx, s, map[string]string{
		"GROWTH_URL":        streamGrowthInProcessURL,
		"GROWTH_INGEST_KEY": streamGrowthInProcessIngestKey,
	}, "growth-delivery lab private URL"); err != nil {
		return err
	}
	// Complementary IN-PROCESS integration checks (not CLI invocations): the
	// worker runs in this process against shared lab Mongo/Redis with a fake
	// HTTP Doer, fake clock and env only.
	return streamGrowthInProcessDelivery(ctx, s)
}
