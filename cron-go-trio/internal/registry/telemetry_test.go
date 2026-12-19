package registry

import (
	"testing"
	"time"

	"dimacron/internal/queue"
	"dimacron/internal/usage"
)

func TestWorkerQueuePlans(t *testing.T) {
	// Queue probes have a fixed footprint independent of customer count.
	now := time.Unix(1_800_000_000, 0)
	lists, documents := 0, 0
	for _, w := range All() {
		q := QueueFor(w.Name)
		if q.Pending != "" {
			lists++
			if q.Dead == "" || q.Documents != nil || q.Processing == "" && w.Name != "follow-ledger" {
				t.Error(w.Name)
			}
			switch w.Name {
			case "ai-usage-receipts":
				if q.Pending != usage.ReceiptQueueKey || q.Tail {
					t.Error(w.Name)
				}
			case "ai-usage-backfill":
				if q.Pending != usage.BackfillQueueKey || q.Tail {
					t.Error(w.Name)
				}
			case "stream-memory":
				if q.Processing != queue.StreamMemoryProcessingKey || !q.Tail {
					t.Error(w.Name)
				}
			case "vod-clip-recommender":
				if q.Processing != queue.ClipProcessingKey || !q.Tail {
					t.Error(w.Name)
				}
			case "follow-ledger":
				if q.Pending != queue.JobsQueueKey || !q.Tail {
					t.Error(w.Name)
				}
			default:
				t.Fatal("unexpected list", w.Name)
			}
		}
		if q.Documents != nil {
			documents++
			probes := q.Documents(now)
			if len(probes) == 0 || len(probes) > 3 && w.Name != "domain-events" || len(probes) > 4 {
				t.Fatal(w.Name, "probe budget")
			}
			for _, probe := range probes {
				if probe.Collection == "" || probe.Filter == nil || len(probe.Hint) == 0 {
					t.Fatal(w.Name, "unbounded probe")
				}
				if w.Name == "media-optimize" && (len(probe.Hint) != 3 || probe.Hint[2].Key != "createdAt" || probe.Hint[2].Value != -1) {
					t.Fatal("wrong media index", probe.Hint)
				}
				if probe.Metric != "pending" && probe.Metric != "dead" && probe.Metric != "processing" && probe.Metric != "dead_auth" {
					t.Fatal(w.Name, "unrecognized gauge")
				}
			}
		}
	}
	if lists != 5 || documents != 11 {
		t.Fatalf("queue coverage changed: %d lists, %d document sources", lists, documents)
	}
}
