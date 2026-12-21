// Standalone synthetic benchmark. Compiled in a disposable copy of dimacron
// with its own registry.go. No business handler packages are linked.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dimacron/internal/core"
	"dimacron/internal/domain"
	"github.com/redis/go-redis/v9"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/event"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const window = 1000

var ctx = context.Background()

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func assert(b bool, args ...any) {
	if !b {
		panic(fmt.Sprint(args...))
	}
}

type observer struct{}

func (observer) Report(string, *domain.Lease) {}
func (observer) Lost(e error)                 { panic(e) }

type row struct {
	domain.Event `bson:",inline"`
	Pending      bool `bson:"dispatchPending"`
}

// The expected fanout below is independent of Mongo's evaluation of the registry.
func fixture(i int, now time.Time) (row, []string) {
	id := strconv.Itoa(i + 1)
	ch := strconv.Itoa(1000 + (i/20)%128)
	e := domain.Event{ID: bson.NewObjectID(), SchemaVersion: 1, SourceEventID: id, OccurredAt: now, JournaledAt: now, ExpiresAt: now.Add(90 * 24 * time.Hour), Metadata: bson.M{}}
	var want string
	n := i % 20
	switch {
	case n < 9 || n == 18 || n == 19:
		e.Source, e.Topic = "polar-webhook", "domain"
		e.Subject = bson.M{"provider": "polar", "kind": "customer", "id": ch}
		p := bson.M{"customerId": ch}
		e.Payload = p
		switch n {
		case 18:
			e.Type, e.Metadata["originalEventType"] = "billing.subscription.updated", "subscription.updated"
			p["subscriptionId"], p["productId"], p["status"], p["cadence"] = id, "plan", "active", "monthly"
			want = "polar-plan"
		case 19:
			e.Type, e.Metadata["originalEventType"] = "billing.order.paid", "order.paid"
			p["orderId"], p["paid"], p["status"], p["productId"] = id, true, "paid", "6e0c530d-affc-44be-a51b-e11453ef1fa7"
			want = "polar-plan polar-rewards polar-gifts"
		default:
			e.Type, e.Metadata["originalEventType"] = "billing.customer.state.changed", "customer.state_changed"
			p["meters"] = bson.A{bson.M{"meter_id": "fixture", "balance": 50}}
			want = "polar-plan polar-credits"
		}
	case n < 12:
		e.Source, e.Topic, e.Type, e.ChannelID = "goals-custom", "domain", "goal.item.added", ch
		e.Subject = bson.M{"provider": e.Source, "kind": "streaming-account", "id": ch}
		e.Payload = bson.M{"itemKey": "test", "quantity": 1}
		want = "goal-custom-contributions"
	default:
		e.Source, e.Topic, e.ChannelID = "twitch-eventsub", "channel", ch
		e.Subject = bson.M{"provider": "twitch", "kind": "streaming-account", "id": ch}
		v := bson.M{"broadcaster_user_id": ch}
		var original string
		switch n {
		case 12, 13:
			e.Type, original = "channel.follow.received", "channel.follow"
			e.Metadata["durableChatHandled"], e.Metadata["durableDefenseHandled"] = true, true
			v["user_id"], v["followed_at"] = id, now.Format(time.RFC3339Nano)
			want = "stream-timeline channel-goals widget-actions follow-defense stream-analytics chat-announcements"
		case 14:
			e.Type, original = "channel.raid.received", "channel.raid"
			e.Metadata["durableDefenseHandled"] = true
			v["to_broadcaster_user_id"], v["from_broadcaster_user_id"], v["viewers"] = ch, "999", 100
			want = "raid-history stream-timeline widget-actions follow-defense stream-analytics"
		case 15:
			e.Type, original = "channel.ad_break.began", "channel.ad_break.begin"
			v["started_at"], v["duration_seconds"] = now.Format(time.RFC3339Nano), 30
			want = "overlay-interactions"
		case 16:
			e.Type, original = "stream.started", "stream.online"
			e.StreamID, v["id"], e.Metadata["durableChatHandled"] = id, id, true
			want = "widget-actions stream-analytics stream-operations chat-announcements account-health-notifications"
		case 17:
			e.Type, original = "stream.ended", "stream.offline"
			e.Metadata["durableChatHandled"] = true
			want = "widget-actions stream-analytics stream-operations chat-announcements"
		}
		e.Metadata["originalEventType"] = original
		e.Payload = bson.M{"subscription": bson.M{"type": original}, "event": v}
	}
	e.EventKey = e.Source + ":" + id + ":" + e.Type
	return row{e, true}, strings.Fields(want)
}

var commands sync.Map
var measuring atomic.Bool

func count(_ context.Context, e *event.CommandStartedEvent) {
	if measuring.Load() {
		v, ok := commands.Load(e.CommandName)
		if !ok {
			v, _ = commands.LoadOrStore(e.CommandName, new(atomic.Int64))
		}
		v.(*atomic.Int64).Add(1)
	}
}
func parallel(n int, f func(int)) {
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { f(i) })
	}
	wg.Wait()
}
func usage() (int64, int64) {
	stat, err := os.ReadFile("/sys/fs/cgroup/cpu.stat")
	check(err)
	cpu, err := strconv.ParseInt(strings.Fields(string(stat))[1], 10, 64)
	check(err)
	stat, err = os.ReadFile("/sys/fs/cgroup/memory.stat")
	check(err)
	f := strings.Fields(string(stat))
	for i, k := range f {
		if k == "anon" {
			mem, err := strconv.ParseInt(f[i+1], 10, 64)
			check(err)
			return cpu, mem
		}
	}
	panic("missing cgroup counters")
}

type totals struct {
	Hinted                                    int64 `json:",omitempty"`
	ValkeyRewrites, ValkeySnapshots           int   `json:",omitempty"`
	ValkeyBytes                               int64 `json:",omitempty"`
	ValkeyAOFBytes                            int64 `json:",omitempty"`
	Events, Deliveries, AlreadyComplete       int
	JournalSec, DispatchSec, DrainSec, CPUSec float64
	PeakAnonBytes, StorageBytes, IndexBytes   int64
	HandlerP50ms, HandlerP95ms, HandlerP99ms  int64
	Commands                                  map[string]int64
}

func main() {
	assert(os.Getenv("SYNTHETIC_ISOLATED") == "yes", "isolated runner required")
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27017/?directConnection=true").SetMonitor(&event.CommandMonitor{Started: count}).SetServerSelectionTimeout(10 * time.Second))
	check(err)
	defer client.Disconnect(ctx)
	db := client.Database("synthetic_domain")
	env := core.NewEnv(nil)
	base := domain.Open(db, env, 100, 5, 60*time.Second)
	var store pipeline = base
	var vk *redis.Client
	backend := os.Getenv("QUEUE_BACKEND")
	var sched *scheduler
	durable := true
	journal := db.Collection("domain_events", options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &durable}))
	if len(os.Args) == 2 && os.Args[1] == "offline" {
		journalOffline(journal)
		return
	}
	catchup := len(os.Args) == 2 && os.Args[1] == "catchup"
	var split *completionLog
	if backend == "split" {
		opts := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &durable})
		split = &completionLog{Collection: db.Collection("domain_event_deliveries", opts)}
	}
	optimized := backend == "native" || backend == "native-sync" || split != nil
	if backend == "valkey" || backend == "everysec" || optimized {
		vk = install(db, base, optimized, catchup || len(os.Args) == 2 && os.Args[1] == "resume", split)
		defer vk.Close()
	}
	if optimized {
		store = &nativeQueue{Store: base, journal: journal, client: vk, split: split}
	} else if backend == "mongo-native" || backend == "hybrid" {
		opts := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: 1, Journal: &durable})
		deliveries := db.Collection("domain_event_deliveries", opts)
		base.BenchmarkQueues(mongoDeliveries{deliveries}, db.Collection("domain_event_checkpoints", opts))
		if backend == "hybrid" {
			c := openValkey(len(os.Args) == 2 && os.Args[1] == "resume")
			defer c.Close()
			check(publishIDs.Load(ctx, c).Err())
			sched = &scheduler{c: c}
		}
		store = &nativeQueue{Store: base, journal: journal, deliveries: deliveries, scheduler: sched}
	}
	if catchup {
		catchUp(store, journal, vk)
		return
	}
	if len(os.Args) == 2 && (os.Args[1] == "crash" || os.Args[1] == "resume") {
		recoverClaim(os.Args[1], db, store, journal, vk)
		return
	}
	names, err := db.ListCollectionNames(ctx, bson.M{})
	check(err)
	assert(len(names) == 0, "requires empty lab")
	check(store.EnsureIndexes(ctx))
	if len(os.Args) == 2 && os.Args[1] == "failover" {
		if split != nil {
			splitFailover(store.(*nativeQueue))
		} else {
			failover(store.(*nativeQueue))
		}
		return
	}
	defs := registry()
	assert(len(defs) == 15, "registry changed")
	ids := map[string]int{}
	for j, d := range defs {
		ids[d.ID] = j
	}
	tails := map[string]bson.ObjectID{}
	var t totals
	var latencies []int64
	t.Commands = map[string]int64{}
	for _, arg := range os.Args[1:] {
		limit, err := strconv.Atoi(arg)
		check(err)
		assert(limit > t.Events && limit%window == 0, "invalid milestone")
		for t.Events < limit {
			batch := make([]row, window)
			var start time.Time
			times := make([][]int64, len(defs))
			expected := make([]map[bson.ObjectID]bool, len(defs))
			for j := range defs {
				expected[j] = map[bson.ObjectID]bool{}
				defs[j].Handler = func(_ context.Context, _ *core.Env, e domain.Event) error {
					if !expected[j][e.ID] {
						return fmt.Errorf("duplicate/unexpected event for %s", defs[j].ID)
					}
					times[j] = append(times[j], time.Since(start).Milliseconds())
					delete(expected[j], e.ID)
					return nil
				}
			}
			now := time.Now().UTC().Truncate(time.Millisecond)
			for i := range batch {
				rec, want := fixture(i+t.Events, now)
				batch[i] = rec
				for _, name := range want {
					j, ok := ids[name+"-v1"]
					assert(ok, name)
					expected[j][rec.ID] = true
					prev := tails[defs[j].ID]
					if bytes.Compare(rec.ID[:], prev[:]) > 0 {
						tails[defs[j].ID] = rec.ID
					}
				}
			}
			before, _ := usage()
			measuring.Store(true)
			start = time.Now()
			parallel(16, func(j int) {
				for i := j; i < window; i += 16 {
					_, err := journal.InsertOne(ctx, batch[i])
					check(err)
				}
			})
			inserted := time.Now()
			for n := 0; n < window; {
				m, err := store.Dispatch(ctx, defs)
				check(err)
				assert(m > 0, "dispatch stopped")
				n += m
			}
			dispatched := time.Now()
			results := make([]domain.DrainResult, len(defs))
			parallel(len(defs), func(j int) {
				for {
					r, err := store.Drain(ctx, defs[j], observer{})
					check(err)
					assert(r.Skipped+r.Retried+r.Dead+r.Deferred == 0, defs[j].ID, r)
					results[j].Succeeded += r.Succeeded
					results[j].AlreadyComplete += r.AlreadyComplete
					if r.Ready < 100 && r.Scanned < 100 {
						break
					}
				}
				assert(len(expected[j]) == 0, "missing ", defs[j].ID)
			})
			ended := time.Now()
			measuring.Store(false)
			after, mem := usage()
			t.CPUSec += float64(after-before) / 1e6
			t.PeakAnonBytes = max(t.PeakAnonBytes, mem)
			t.JournalSec += inserted.Sub(start).Seconds()
			t.DispatchSec += dispatched.Sub(inserted).Seconds()
			t.DrainSec += ended.Sub(dispatched).Seconds()
			t.Events += window
			for j, r := range results {
				latencies = append(latencies, times[j]...)
				t.Deliveries += r.Succeeded
				t.AlreadyComplete += r.AlreadyComplete
			}
			if t.Events%10000 == 0 || vk != nil || backend == "mongo-native" || sched != nil {
				fmt.Fprintln(os.Stderr, time.Now().UTC(), "processed", t.Events)
			}
		}
		for _, q := range []struct {
			name   string
			filter bson.M
			n      int
		}{
			{"domain_events", bson.M{}, t.Events}, {"domain_events", bson.M{"dispatchPending": true}, 0},
			{"domain_event_deliveries", bson.M{}, t.Deliveries}, {"domain_event_deliveries", bson.M{"status": "succeeded"}, t.Deliveries},
			{"domain_event_checkpoints", bson.M{}, len(defs)},
		} {
			if vk != nil && q.name != "domain_events" {
				continue
			}
			got, err := db.Collection(q.name).CountDocuments(ctx, q.filter)
			check(err)
			assert(int(got) == q.n, q.name, got, q.n)
		}
		if split != nil {
			split.verify(&t, defs, tails)
		} else if vk != nil {
			checkMongoQueuesEmpty(db)
			verifyQueues(vk, t.Deliveries, defs, tails, &t, "")
		} else if backend == "mongo-native" || sched != nil {
			verifyMongo(db, tails, defs)
			if sched != nil {
				sched.verify(defs, &t)
			}
		}
		assert(t.Deliveries == limit*52/20 && len(latencies) == t.Deliveries, "wrong fanout")
		slices.Sort(latencies)
		t.HandlerP50ms, t.HandlerP95ms, t.HandlerP99ms = latencies[len(latencies)/2-1], latencies[len(latencies)*95/100-1], latencies[len(latencies)*99/100-1]
		var stats struct {
			Storage int64 `bson:"storageSize"`
			Index   int64 `bson:"indexSize"`
		}
		check(db.RunCommand(ctx, bson.D{{Key: "dbStats", Value: 1}}).Decode(&stats))
		t.StorageBytes, t.IndexBytes = stats.Storage, stats.Index
		commands.Range(func(k, v any) bool { t.Commands[k.(string)] = v.(*atomic.Int64).Load(); return true })
		check(json.NewEncoder(os.Stdout).Encode(t))
	}
}
