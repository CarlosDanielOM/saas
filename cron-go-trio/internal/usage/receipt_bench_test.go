package usage

import (
	"testing"
	"time"
)

// Profile the CPU-only work separately from the MongoDB and Valkey round trips.
func BenchmarkQueuedReceipt(b *testing.B) {
	raw := QueuedReceipt{
		Transaction: Transaction{ID: "entry-1", OccurredAt: "2026-12-19T13:00:00.123Z", Credits: 0.125, Category: "tts", EntryKind: "usage", Provider: "fish", Operation: "synthesize", Itemized: true},
		ChannelID:   "604", CustomerID: "lab",
	}.QueueJSON(time.Unix(1_800_000_000, 0))
	b.ReportAllocs()
	for b.Loop() {
		r, ok := ParseQueuedReceipt(raw)
		if !ok {
			b.Fatal("bad fixture")
		}
		if _, _, _, err := receiptDocument(r, TierPremium); err != nil {
			b.Fatal(err)
		}
	}
}
