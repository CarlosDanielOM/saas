# Domain event pipeline benchmark

Run from the repository root on an otherwise idle host. Record the tested revision. Hold the workload, MongoDB image ID, host conditions, limits and milestone list constant when comparing implementations. See [the run conditions and stop record](run.json), [verified measurements](baseline.jsonl) and [recovery check](recovery.json).

## MongoDB baseline from 2026-12-21

| Events | Deliveries | Pipeline seconds | Events/s | CPU seconds | Sampled peak anonymous MiB | MongoDB commands |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1,000 | 2,600 | 6.87 | 145.6 | 13.1 | 144.0 | 22,075 |
| 10,000 | 26,000 | 70.42 | 142.0 | 132.7 | 207.5 | 220,750 |
| 50,000 | 130,000 | 355.54 | 140.6 | 673.5 | 341.7 | 1,103,750 |

The host stopped the test after ten minutes during the 100,000 stage. The last progress line showed 80,000 events. The largest verified milestone was 50,000. Compare that milestone first, then check whether 100,000 passes within the same budget. The runner now enforces the time limit itself. The timed workload is unchanged.

## Measurement protocol

The synthetic workload inserts events in successive 1,000-event windows into one initially empty MongoDB database. Each window journals with 16 writers, dispatches through the 15-consumer registry and drains consumers in parallel. The fixture mixes Polar, custom goal and Twitch events with an independently specified fanout of 52 deliveries per 20 events. Handlers only check and record delivery. The Go driver connects over container loopback. The run excludes production data, real business handlers, external services, Valkey notifications, idle polling and worker IPC. One Go process shares a client pool. Dispatch and drain run in separate phases, so their times add together. Production can overlap them.

Each completed milestone verifies event and delivery counts, pending and succeeded states, the count of consumer checkpoints, expected fanout and handler calls. Duplicate or unexpected calls, missing deliveries and skipped, retried, dead or deferred results fail the run. The separate recovery scenario crashes after a durable claim, checks that a live lease is respected, then checks recovery after expiry and that the completed sibling is not repeated. The final idle pass counts commands for one dispatcher check and one drain per consumer without the scheduler.

Milestone JSONL records cumulative journal, dispatch and drain time, CPU, sampled anonymous memory, database storage and index sizes, MongoDB command counts and handler latency percentiles. The HandlerP fields pool every delivery to date and measure elapsed time from the start of its window to handler invocation. CPU and memory cover MongoDB and Go together. Memory is sampled after each window. Storage figures reflect WiredTiger allocation at sampling time and can lag writes. Timed work and command counts exclude fixture generation, setup and milestone checks. These measurements do not represent real handler or end-to-end production performance.

## Queue comparison from 2026-12-21

These are cumulative measurements of one run per backend using the same synthetic windows.

| Events | MongoDB time | Valkey time | MongoDB events/s | Valkey events/s | Valkey run CPU seconds | Valkey run peak sampled anonymous MiB |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1,000 | 6.87 s | 8.21 s | 145.6 | 121.9 | 7.3 | 128.8 |
| 10,000 | 70.42 s | 80.99 s | 142.0 | 123.5 | 74.3 | 176.7 |
| 50,000 | 355.54 s | 402.21 s | 140.6 | 124.3 | 372.0 | 329.0 |

The Valkey run logged 74,000 processed events in full windows at the ten-minute cutoff. The MongoDB run logged at least 80,000. Both reached 50,000 as their largest independently verified milestone.

At 50,000 events both queues completed 130,000 deliveries and encountered 130,000 already-completed deliveries during history scans. The Valkey run took 13.1% longer and consumed 44.8% less combined CPU time. Of 1,103,750 client commands, 320,250 went to MongoDB and 783,500 went to Valkey. The count excludes commands internal to scripts. MongoDB handled all 1,103,750 commands in the original run.

The runner now deduplicates receipt IDs during scan verification and checks that MongoDB delivery and checkpoint collections remain empty. These extra checks were added after the timed run.

Valkey retained all receipts for the run, using 102.5 MiB and a 317.6 MiB append-only file at 50,000 events. The 2 GB Valkey limit may constrain larger workloads. The test does not model long-term retention, TTL cleanup or compaction.

In the separate crash check, the replacement worker finished 18 ms after its 60-second lease expired. The completed sibling stayed at one attempt. A single idle pass issued 16 MongoDB reads and 30 Valkey commands. The original issued 46 MongoDB reads.

## Valkey queue protocol

Set `QUEUE_BACKEND=valkey` to move delivery receipts and consumer checkpoints to a benchmark-only Valkey adapter. Event journaling remains in MongoDB. The workload, registry, milestone list, ten-minute budget and total container limits stay the same. MongoDB, Valkey and Go share the four CPUs and 6 GB memory limit. The adapter adds JSON serialization and translates the queue operations through Valkey scripts. It supports the successful delivery and worker crash recovery paths exercised here. It does not implement every production queue behavior or run actual business handlers. Recovery tests a worker crash and lease expiry, with both servers left running. It does not test server crash durability.

Valkey uses a 2 GB maximum, `noeviction` and AOF with `appendfsync always`. The live cache uses an every-second AOF sync. Automatic AOF rewrite and snapshots are disabled for this test. The runner uses a pinned local Valkey image and extracts its server executable into the same isolated container as MongoDB and the benchmark.

Compare identical verified milestone records and the same elapsed budget, including the combined resource caps and adapter overhead. Progress now appears every 1,000 events, while the earlier baseline reported every 10,000. Progress is not a verified checkpoint. See [Valkey measurements](valkey.jsonl), [Valkey recovery](valkey-recovery.json) and [Valkey run conditions](valkey-run.json).

After the build and host checks described below, run the same milestones and recovery scenario with the Valkey backend.

```bash
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=valkey benchmarks/domain-events/run.sh 1000 10000 50000 100000 250000 500000 750000 1000000 > tmp/domain-events-valkey.jsonl
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=valkey benchmarks/domain-events/run.sh recovery > tmp/domain-events-valkey-recovery.json
```

## Production persistence comparison

### Results from 2026-12-21

In 600 seconds, the existing queue completed 290,000 events in full windows. The optimized queue completed 723,000, or 2.49 times as many. The largest milestones with full database checks were 250,000 and 500,000, respectively. Neither reached 750,000. The earlier always-sync run used a different persistence policy, so the control for this comparison is the every-second run.

| Verified events | Existing queue seconds | Optimized queue seconds | Existing events/s | Optimized events/s |
| ---: | ---: | ---: | ---: | ---: |
| 1,000 | 2.17 | 0.83 | 461.7 | 1,205.4 |
| 10,000 | 20.47 | 8.17 | 488.4 | 1,223.5 |
| 50,000 | 105.49 | 41.19 | 474.0 | 1,214.0 |
| 100,000 | 208.10 | 81.72 | 480.5 | 1,223.7 |
| 250,000 | 508.46 | 202.28 | 491.7 | 1,235.9 |
| 500,000 | Budget reached | 398.72 | — | 1,254.0 |

At 250,000 events both runs verified 650,000 successful deliveries. The optimized queue avoided 650,000 repeat checks of completed deliveries. Client commands fell from 5,518,750 to 1,623,000, including a drop in MongoDB commands from 1,601,250 to 304,250. A Valkey script counts as one request regardless of how much work it performs. The 95th percentile from window start to handler invocation fell from 1,835 ms to 759 ms.

| At 250,000 events | Existing | Optimized |
| --- | ---: | ---: |
| Journal | 36.30 s | 37.44 s |
| Dispatch | 177.34 s | 64.96 s |
| Delivery | 294.82 s | 99.88 s |
| Combined CPU time | 1,295.8 s | 526.6 s |
| Sampled peak anonymous memory | 930.0 MiB | 910.9 MiB |
| Valkey memory | 504.8 MiB | 504.8 MiB |

The ten-minute budget includes full verification at milestones. The pipeline times in the tables exclude those checks. This is a single run per configuration. The control was built before the optimized path was added. Both used the same production sources, test data recipe, and timed control logic. The later build also checks the configured memory limit and uses the maximum event ID to validate each checkpoint.

Both workers resumed the interrupted delivery once after the 60-second lease expired and left the completed sibling alone. The control finished 16 ms after lease expiry and the optimized queue finished 14 ms after expiry. Each issued 16 MongoDB reads in one idle pass. The control used 30 Valkey commands and the optimized path used 45, since the fallback checks the ready set once more for each consumer. These idle checks are outside the timed workload.

### Protocol

Run two ten-minute tests with the same revision, images, workload, milestones and host conditions. `everysec` is the control using the existing Valkey adapter. `native` adds a benchmark-only optimized queue with batched enqueue and journal reads and combined completion and checkpoint updates. The optimized path advances the checkpoint when the queue becomes empty and keeps a final history check. It reuses the loaded receipt before the atomic lease claim. It holds up to 100 journal entries per consumer at a time. The checkpoint represents a completed event ID in a fully dispatched window. Concurrent producers and a lost ready set would need additional recovery logic. It assumes an empty database and a fixed registry. It has no general replay or reconciliation after Valkey data loss and is only a benchmark prototype.

Both modes use the persistence settings read from the live cache, including AOF with `appendfsync everysec`, snapshots and automatic AOF rewrite. A Valkey server failure can lose a recent write that has not yet been synced. Both tests limit Valkey to 2 GB with `noeviction`. Production uses `volatile-lru`. MongoDB, Valkey and the benchmark share four CPUs and 6 GB. These settings isolate the queue comparison while retaining the stated eviction difference.

Compare the same verified milestones, elapsed budget, throughput, combined CPU and memory, storage and command counts. A progress line records work observed in the log and does not verify a checkpoint. The recovery runs exercise a worker crash and lease expiry while the servers remain running. They do not establish recovery or durability after a Valkey server crash.

Record the artifacts as [everysec measurements](everysec.jsonl), [native measurements](native.jsonl), [everysec recovery](everysec-recovery.json), [native recovery](native-recovery.json) and [comparison run conditions](comparison-run.json).

After the build and host checks below, run each command separately and retain its exit status and image IDs. Each timed run has the default 600-second budget. Run the recovery checks separately.

```bash
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=everysec benchmarks/domain-events/run.sh 1000 10000 50000 100000 250000 500000 750000 1000000 > tmp/domain-events-everysec.jsonl
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=native benchmarks/domain-events/run.sh 1000 10000 50000 100000 250000 500000 750000 1000000 > tmp/domain-events-native.jsonl
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=everysec benchmarks/domain-events/run.sh recovery > tmp/domain-events-everysec-recovery.json
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=native benchmarks/domain-events/run.sh recovery > tmp/domain-events-native-recovery.json
```

## Optimized Valkey with synchronous disk writes

### Results from 2026-12-21

Over ten minutes the optimized queue reached 216,000 events in completed windows with every-write sync and 723,000 with every-second sync. The last fully checked milestones were 100,000 and 500,000, respectively. Each configuration ran once. The timed workload was unchanged.

| At 100,000 verified events | Every second | Every write |
| --- | ---: | ---: |
| Events per second | 1,223.7 | 361.5 |
| Pipeline time | 81.72 s | 276.60 s |
| Journal | 14.59 s | 14.23 s |
| Dispatch | 26.63 s | 28.21 s |
| Delivery | 40.50 s | 234.16 s |
| CPU time | 215.40 s | 275.19 s |
| Sampled peak anonymous memory | 479.3 MiB | 478.4 MiB |
| 95th percentile wait | 765 ms | 2,464 ms |
| Successful deliveries | 260,000 | 260,000 |
| Client commands | 649,200 | 649,200 |

Both runs used the same request mix with zero repeat checks of completed deliveries. The every-write configuration still processed 360.1 events per second at 50,000, the largest milestone shared with the original MongoDB benchmark at 140.6 events per second. It trades throughput for a shorter interval between writing the queue log and syncing it to disk.

Both the worker-only crash and the combined worker and Valkey process crash recovered the interrupted delivery 15 ms after the 60-second lease expired. The completed sibling stayed at one attempt. On restart the test checked the delivery rows, identity mappings, lease schedule and checkpoint before consulting MongoDB history. This verifies recovery for the two synthetic records in the probe.

### Native sync protocol

Compare `native-sync` with `native` using the same revision, images, workload, milestones, host conditions, 600-second budget and resource caps described above. Both use the native queue and the production snapshot and automatic AOF rewrite settings. `native-sync` uses `appendfsync always` and `native` uses `appendfsync everysec`. The earlier `valkey` always-sync baseline also disabled snapshots and automatic AOF rewrite and used the existing adapter.

After the build and host checks below, run each command separately and retain its exit status and image IDs. The worker recovery check exercises a crash after a claim and lease expiry. The server recovery check also kills the isolated Valkey process and restarts it from its AOF before resuming the worker. It covers an isolated process crash. It does not establish durability after host power loss or disk loss.

```bash
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=native-sync benchmarks/domain-events/run.sh 1000 10000 50000 100000 250000 500000 750000 1000000 > tmp/domain-events-native-sync.jsonl
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=native-sync benchmarks/domain-events/run.sh recovery > tmp/domain-events-native-sync-recovery.json
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=native-sync benchmarks/domain-events/run.sh server-recovery > tmp/domain-events-native-sync-server-recovery.json
```

Record [measurements](native-sync.jsonl), [run conditions](native-sync-run.json), [worker recovery](native-sync-recovery.json) and [server recovery](native-sync-server-recovery.json).

## Optimized MongoDB and Valkey restart comparison

### Results from 2026-12-21

The ten-minute run reached 223,000 events in complete windows. The largest fully verified milestone was 100,000 events, with 260,000 successful deliveries. At the common 50,000-event checkpoint, optimized MongoDB processed 371.7 events/s, compared with 140.6 for the original MongoDB pipeline. It issued 326,950 client commands, down from 1,103,750. One bulk write counts as one client command even when it performs many upserts. All 130,000 expected deliveries succeeded, with zero repeat checks of completed deliveries.

| At 100,000 verified events | Optimized MongoDB | Optimized Valkey, sync every write | Optimized Valkey, sync every second |
| --- | ---: | ---: | ---: |
| Processing time | 268.87 s | 276.60 s | 81.72 s |
| Events per second | 371.9 | 361.5 | 1,223.7 |
| Combined CPU time | 595.71 s | 275.19 s | 215.40 s |
| Sampled peak anonymous memory | 497.5 MiB | 478.4 MiB | 479.3 MiB |
| 95th percentile wait | 2,392 ms | 2,464 ms | 765 ms |
| Client commands | 653,900 | 649,200 | 649,200 |

MongoDB retained the production delivery indexes and used journaled writes (`w: 1, j: true`) for events, deliveries and checkpoints. Valkey with every-write sync is the closest comparison for durability. The two use different indexing and persistence mechanisms. A single run per configuration cannot establish a dependable speed difference of a few percent. The 600-second limit includes database verification. Pipeline times exclude verification, including full receipt scans.

The MongoDB worker resumed the interrupted delivery 15 ms after the 60-second lease expired and left the completed sibling alone. The extra ready check before the history fallback raised the cost of an idle pass from 46 to 61 reads. This prototype targets throughput under load. It still needs an idle polling strategy.

In the separate planned restart test, the disposable Valkey server was offline for 60.067 seconds. MongoDB accepted 1,200 events directly. All 3,120 expected deliveries ran after restart. The previously claimed delivery resumed and the completed one did not repeat. Dispatch and drain took 797 ms with synthetic handlers, excluding restart, connection and verification time. Two of 120 follows reached their handler at least 60 seconds after occurrence, past the [follow moderation deadline](../../cron-go-trio/internal/defense/events.go). No real moderation ran.

### Protocol

Run `mongo-native` with the same ten-minute budget, milestones, images, workload and resource caps as the comparison above. It keeps receipts and checkpoints in standalone MongoDB and uses the benchmark's optimized ready scan and checkpoint path. Each 1,000-event window journals, dispatches and drains in separate phases. One writer per consumer and fully dispatched windows are assumptions of this prototype, so the test does not establish behavior with concurrent producers or overlapping phases. A standalone MongoDB checkpoint is an independent journaled write after delivery completion. A crash between those writes leaves history for the fallback scan. The worker recovery scenario exercises a claim and lease expiry with MongoDB running, and does not prove server or power-loss durability.

Run the `native` outage scenario separately from throughput and worker recovery. It stops the isolated Valkey process cleanly for at least one minute and restarts it. While it is offline, a synthetic producer inserts 1,200 events directly into MongoDB at 20 per second without consulting Valkey. After restart the test checks the earlier completed and leased receipts, dispatches the offline events and verifies catch-up delivery state. It records follow events at least 60 seconds old as a measure of delayed actions. Synthetic journal acceptance and eventual delivery do not establish that real providers could ingest events during an outage, or that time-sensitive business actions would still be useful. Missed or stale actions are distinct from lost journal data. This clean restart does not test an abrupt Valkey crash or power loss.

After the build and host checks below, run each command separately and retain its exit status and image IDs.

```bash
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=mongo-native benchmarks/domain-events/run.sh 1000 10000 50000 100000 250000 500000 750000 1000000 > tmp/domain-events-mongo-native.jsonl
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=mongo-native benchmarks/domain-events/run.sh recovery > tmp/domain-events-mongo-native-recovery.json
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 env QUEUE_BACKEND=native benchmarks/domain-events/run.sh outage > tmp/domain-events-native-outage.json
```

Record [Mongo-native measurements](mongo-native.jsonl), [run conditions](mongo-native-run.json), [worker recovery](mongo-native-recovery.json) and [native outage](native-outage.json).

## Reproduce

Before each heavy command, check `uptime`, `free -m` and `ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head`. Run one heavy job at a time. Follow the root [host safety rules](../../AGENTS.md#host-resource-safety), including load at most 8, enough available memory for the job plus 3 GB, and stopping at overload. The runner also requires at least 9 GB available and more than 15 GB free disk, monitors host safety and cleans up its disposable container. It uses the locally available `mongo:8.2.6` image, no external network, four CPUs, 6 GB memory and a 2 GB WiredTiger cache. The build requires the local Go toolchain at `tmp/cron-go-lab/go/bin/go` or a Go 1.25 toolchain selected with GO_BIN, plus cached dependencies.

```bash
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 benchmarks/domain-events/build.sh
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 benchmarks/domain-events/run.sh 1000 10000 50000 100000 250000 500000 750000 1000000 > tmp/domain-events-run.jsonl
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 benchmarks/domain-events/run.sh recovery > tmp/domain-events-recovery.json
```

The default budget is 600 seconds per run. `BENCH_SECONDS` may set a shorter positive budget up to 600 seconds. Recovery needs more than the 60-second lease. A future run that reaches the budget exits 124. Its last completed JSONL record is the verified checkpoint. Progress messages on stderr alone do not verify a milestone. Record the exit status and retain the output and image ID with each comparison.
