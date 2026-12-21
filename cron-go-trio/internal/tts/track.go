package tts

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"dimacron/internal/billing"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type ProviderCost struct {
	Backend, GenerationID string
	Bytes                 int
}

type TrackOptions struct {
	ChannelID, CustomerID, Provider, Text string
	// Supply the original count if known. New lines default to Unicode code points.
	Characters                                           *int
	DimaFXBits                                           int
	RequireDurableUsage                                  bool
	ProviderCost                                         *ProviderCost
	EntryID, RequestID, Source, ResourceType, ResourceID string
	Receipt                                              map[string]any
}

func newEntryID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	return fmt.Sprintf("aiu_%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func (o TrackOptions) line(now time.Time) (Pending, Price) {
	provider := o.Provider
	if provider != "fish" && provider != "minimax" {
		provider = "kokoro"
	}
	var characters int
	if o.Characters != nil {
		characters = *o.Characters
	} else {
		characters = utf8.RuneCountInString(o.Text)
	}
	p := CalculateUsage(provider, characters)
	if provider == "fish" && o.Source == "dimafx" {
		p = price(characters, DimaFXFishCoverage(characters, o.DimaFXBits).NetCredits)
	}
	receipt := copyReceipt(o.Receipt)
	cost := ProviderCost{Backend: provider, Bytes: len(o.Text)}
	if o.ProviderCost != nil {
		cost = *o.ProviderCost
		receipt["model"] = cost.Backend
	}
	usage := map[string]any{"provider": provider, "quantity": characters, "unit": "characters", "receipt": receipt}
	for key, v := range map[string]string{"source": o.Source, "resourceType": o.ResourceType, "resourceId": o.ResourceID, "requestId": o.RequestID} {
		if v != "" {
			usage[key] = v
		}
	}
	entryID := o.EntryID
	if entryID == "" {
		entryID = newEntryID()
	}
	return Pending{
		EntryID: entryID, ChannelID: o.ChannelID, CustomerID: o.CustomerID, Provider: provider, Backend: cost.Backend,
		GenerationID: cost.GenerationID, Bytes: cost.Bytes, Characters: characters, Credits: p.CreditsConsumed, Usage: usage,
		OccurredAt: now, NextAttemptAt: now.Add(FirstLookupDelay), CreatedAt: now, UpdatedAt: now,
	}, p
}

func countLine(ctx context.Context, env *core.Env, line Pending) error {
	cache, err := env.Redis.Client(ctx, "Messages")
	if err != nil {
		return err
	}
	key := line.ChannelID + ":tts:usage"
	now := line.OccurredAt
	// The counters keep the list price, as the TypeScript producer does.
	credits := line.Credits
	if line.ListCredits != nil {
		credits = *line.ListCredits
	}
	// Preserve the production counter's day-30 cutoff and operation order.
	seconds := (30-now.Day())*86400 - now.Hour()*3600 - now.Minute()*60 - now.Second()
	pipe := cache.Pipeline()
	pipe.HIncrBy(ctx, key, line.Provider+"_characters", int64(line.Characters))
	pipe.HIncrBy(ctx, key, line.Provider+"_credits", int64(credits))
	pipe.HIncrBy(ctx, key, line.Provider+"_cost", int64(credits))
	pipe.Expire(ctx, key, time.Duration(seconds)*time.Second)
	pipe.HIncrBy(ctx, key, "total_characters", int64(line.Characters))
	pipe.HIncrBy(ctx, key, "total_credits", int64(credits))
	_, err = pipe.Exec(ctx)
	return err
}

type recorder interface {
	RecordUsage(context.Context, string, float64, string) bool
	Ingest(context.Context, billing.Usage) (billing.Result, error)
}

func deliver(ctx context.Context, line Pending, client recorder, park func(Pending) error, durable bool) error {
	if line.CustomerID == "" || line.Characters <= 0 {
		return nil
	}
	if line.GenerationID != "" {
		if err := park(line); err == nil || mongo.IsDuplicateKeyError(err) {
			if line.Credits > 0 {
				client.RecordUsage(ctx, line.ChannelID, line.Credits, line.EntryID)
			}
			return nil
		}
	}
	result, err := client.Ingest(ctx, line.Event(ListPriceCostUSD(line.Provider, line.Backend, line.Bytes)))
	if err != nil && durable && !(line.Usage["source"] == "dimafx" && result.Queued) {
		return errors.New("TTS usage recording unavailable")
	}
	return nil
}

// TrackUsage is the producer path. Pending delivery never re-enters it. The
// returned Price stays the list price (growth); the line carries the logo
// banner discount read now, when it was spoken.
func TrackUsage(ctx context.Context, env *core.Env, o TrackOptions) (Price, error) {
	line, p := o.line(env.Clock.Now())
	if line.CustomerID != "" && billing.DiscountCanSave(line.Credits) {
		if cache, err := env.Redis.Client(ctx, "Messages"); err == nil {
			line.applyBrandBanner(billing.BrandBannerEligible(ctx, cache, line.ChannelID))
		}
	}
	if err := countLine(ctx, env, line); err != nil {
		env.Log.Error("Failed to count voice usage", core.Fields{"channelID": line.ChannelID, "provider": line.Provider})
	}
	park := func(row Pending) error {
		db, err := env.Mongo.Database(ctx, "trackTtsUsage")
		if err == nil {
			_, err = db.Collection(PendingCollection).InsertOne(ctx, row)
		}
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			env.Log.Error("Could not park voice usage, sending it with the list price", core.Fields{"channelID": row.ChannelID, "provider": row.Provider})
		}
		return err
	}
	return p, deliver(ctx, line, billing.New(env), park, o.RequireDurableUsage)
}
