package tts

import (
	"maps"
	"time"

	"dimacron/internal/billing"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const PendingCollection = "tts_usage_pending"
const FirstLookupDelay = 30 * time.Second

type Pending struct {
	ID            any            `bson:"_id,omitempty"`
	EntryID       string         `bson:"entryId"`
	ChannelID     string         `bson:"channelID"`
	CustomerID    string         `bson:"customerId"`
	Provider      string         `bson:"provider"`
	Backend       string         `bson:"backend"`
	GenerationID  string         `bson:"generationId"`
	Bytes         int            `bson:"bytes"`
	Characters    int            `bson:"characters"`
	Credits       float64        `bson:"credits"`
	Usage         map[string]any `bson:"usage"`
	OccurredAt    time.Time      `bson:"occurredAt"`
	NextAttemptAt time.Time      `bson:"nextAttemptAt"`
	Attempts      int            `bson:"attempts"`
	Queued        bool           `bson:"queued"`
	LastError     *string        `bson:"lastError"`
	CreatedAt     time.Time      `bson:"created_at"`
	UpdatedAt     time.Time      `bson:"updated_at"`
}

func copyReceipt(v any) map[string]any {
	result := map[string]any{}
	switch m := v.(type) {
	case bson.D:
		for _, e := range m {
			result[e.Key] = e.Value
		}
	case bson.M:
		maps.Copy(result, m)
	case map[string]any:
		maps.Copy(result, m)
	}
	return result
}

// Event preserves the producer's entry ID, debit amount and original character
// count. Ingest owns conversion to cents and idempotent local projection.
func (p Pending) Event(providerCostUSD float64) billing.Usage {
	usage := map[string]any{}
	maps.Copy(usage, p.Usage)
	receipt := copyReceipt(usage["receipt"])
	receipt["costUsd"] = providerCostUSD
	usage["receipt"] = receipt
	polarCostUSD := PolarEventCostUSD(p.Provider, p.Backend, p.Characters, providerCostUSD)
	u := billing.Usage{
		CustomerID: p.CustomerID, ChannelID: p.ChannelID, ExternalID: p.EntryID,
		Reason: "tts_" + p.Provider, Mode: "batch", Cost: polarCostUSD,
		Credits: &p.Credits, Characters: &p.Characters, Usage: usage,
	}
	if polarCostUSD != providerCostUSD {
		u.ProviderCost = &providerCostUSD
	}
	return u
}
