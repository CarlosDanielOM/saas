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

## Reproduce

Before each heavy command, check `uptime`, `free -m` and `ps -eo pid,etime,pcpu,rss,args --sort=-pcpu | head`. Run one heavy job at a time. Follow the root [host safety rules](../../AGENTS.md#host-resource-safety), including load at most 8, enough available memory for the job plus 3 GB, and stopping at overload. The runner also requires at least 9 GB available and more than 15 GB free disk, monitors host safety and cleans up its disposable container. It uses the locally available `mongo:8.2.6` image, no external network, four CPUs, 6 GB memory and a 2 GB WiredTiger cache. The build requires the local Go toolchain at `tmp/cron-go-lab/go/bin/go` or a Go 1.25 toolchain selected with GO_BIN, plus cached dependencies.

```bash
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 benchmarks/domain-events/build.sh
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 benchmarks/domain-events/run.sh 1000 10000 50000 100000 250000 500000 750000 1000000 > tmp/domain-events-run.jsonl
systemd-run --user --scope --quiet -p MemoryMax=6G -p CPUQuota=400% nice -n 10 benchmarks/domain-events/run.sh recovery > tmp/domain-events-recovery.json
```

The default budget is 600 seconds per run. `BENCH_SECONDS` may set a shorter positive budget up to 600 seconds. Recovery needs more than the 60-second lease. A future run that reaches the budget exits 124. Its last completed JSONL record is the verified checkpoint. Progress messages on stderr alone do not verify a milestone. Record the exit status and retain the output and image ID with each comparison.
