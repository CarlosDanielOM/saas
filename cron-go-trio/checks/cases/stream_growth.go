package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"dimacron/checks/lab"
	"dimacron/internal/core"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const streamGrowthURL = "http://dima-growth:3212"
const streamHMAC = "🧪🧪🧪🧪🧪🧪🧪🧪"

func streamGrowthVars(commercial bool) map[string]string {
	v := map[string]string{"GROWTH_URL": streamGrowthURL}
	if commercial {
		v["GROWTH_BUSINESS_KEY"] = strings.Repeat("b", 32)
		v["GROWTH_HMAC_KEY"] = streamHMAC
	} else {
		v["GROWTH_INGEST_KEY"] = strings.Repeat("i", 32)
	}
	return v
}

func streamGrowthStart(ctx context.Context, s *lab.Suite, vars map[string]string) error {
	if err := s.Once(ctx); err != nil {
		return err
	}
	bad := maps.Clone(vars)
	bad["GROWTH_PRODUCT_KEY"] = strings.Repeat("p", 32)
	if !errors.Is(s.Injected(ctx, bad, nil), core.ErrStartup) {
		return errors.New("mixed growth roles must fail during setup")
	}
	return streamCount(ctx, s.DB.Collection("growth_health"), bson.M{}, 0, "unconfigured and invalid growth roles must be inert")
}

// Compare the entire event objects, including the absence of private fields.
// A rejected pair must be retried as two singletons in the same pass.
type streamBatch struct {
	events     []map[string]any
	status     int
	duplicates int
}

func streamGrowthPass(ctx context.Context, s *lab.Suite, vars map[string]string, now time.Time, failed bool, want ...streamBatch) error {
	path, token := "/v1/events", vars["GROWTH_INGEST_KEY"]
	if s.Name == "growth-commercial" {
		path, token = "/v1/commercial/events", vars["GROWTH_BUSINESS_KEY"]
	}
	var mu sync.Mutex
	calls := 0
	var mismatch error
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		var body map[string][]map[string]any
		data, err := io.ReadAll(io.LimitReader(r.Body, 65537))
		validRequest := r.Method == "POST" && r.URL.String() == streamGrowthURL+path &&
			r.Header.Get("Authorization") == "Bearer "+token && r.Header.Get("Content-Type") == "application/json"
		if !validRequest || calls > len(want) || err != nil || len(data) > 65536 || json.Unmarshal(data, &body) != nil || len(body) != 1 {
			mismatch = fmt.Errorf("unexpected growth request at call %d", calls)
			w.WriteHeader(503)
			return
		}
		events := body["events"]
		// Runtime claims have no sort after the lease update. Either order is legal.
		if s.Name == "growth-delivery" && calls == 1 && len(want) == 3 && len(want[0].events) == 2 &&
			len(events) == 2 && reflect.DeepEqual(events[0], want[0].events[1]) {
			want[0].events[0], want[0].events[1] = want[0].events[1], want[0].events[0]
			want[1], want[2] = want[2], want[1]
		}
		if !reflect.DeepEqual(events, want[calls-1].events) {
			mismatch = fmt.Errorf("unexpected growth projection at call %d: got %d events, want %d", calls, len(events), len(want[calls-1].events))
			w.WriteHeader(503)
			return
		}
		// Check the claim during the request, before the worker can settle it.
		if s.Name == "growth-delivery" {
			ids := make(bson.A, len(events))
			for i, event := range events {
				ids[i] = event["event_id"]
			}
			if err := streamCount(ctx, s.DB.Collection("growth_outbox"), bson.M{
				"_id": bson.M{"$in": ids}, "lease": bson.M{"$regex": "^[0-9a-f]{32}$"},
				"next_at": now.Add(90 * time.Second), "attempts": bson.M{"$gte": 1, "$type": "int"},
			}, int64(len(events)), "runtime events must be leased before POST"); err != nil {
				mismatch = err
				w.WriteHeader(503)
				return
			}
		}
		batch := want[calls-1]
		w.WriteHeader(batch.status)
		if batch.status == 200 {
			fmt.Fprintf(w, `{"accepted":%d,"deduplicated":%d}`, len(batch.events)-batch.duplicates, batch.duplicates)
		}
	})
	err := s.Injected(ctx, vars, handler, streamAt(now))
	mu.Lock()
	defer mu.Unlock()
	if mismatch != nil {
		return mismatch
	}
	if calls != len(want) {
		return fmt.Errorf("growth requests: got %d, want %d", calls, len(want))
	}
	if failed {
		if !errors.Is(err, core.ErrPassFailed) {
			return errors.New("expected failed growth pass")
		}
		return nil
	}
	return err
}
