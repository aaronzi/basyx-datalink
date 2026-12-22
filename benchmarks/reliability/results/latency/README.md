<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Ordered latency on one Property

[Method](../../README.md#one-property-at-1000-updates-per-second) ·
[Acceptance criteria](https://github.com/eclipse-basyx/basyx-datalink/issues/73) ·
[Earlier trials](../hot/README.md)

**The final candidate missed the target.** On d6f6de6, all five
valid trials delivered 60,000 values in order by grace with correct
final reads. Two trials passed every check. The first missed backlog
growth and both latency thresholds. The second missed p99. The fifth
missed backlog growth. Neither the pooled result nor a faster earlier
revision establishes the per-trial guarantee.

The first five rows (`queued`) measure 3e7310e. The next five
(`final73`) measure 2d8615a with the reservation and benchmark fixes.
The last five (`direct73`) measure d6f6de6 with direct pair reuse.
No trials were discarded.

## Uninstrumented trials

Use the reported commit for each run. Each fresh stack used BaSyx Go
1.1.7 with PostgreSQL 18, one 256 B MQTT QoS 1 publication per millisecond,
two CPUs, 2 GiB and a 10,000/s write limit. The queue holds 4,096 updates
including the one being evaluated. Warm-up is separate. By grace means
within one second of the scheduled minute. All attempts are included.
The first unmet criterion determines the result. Driver failures are
inconclusive. Each valid trial needs p95 below 50 ms and p99 below 100 ms.

| Run | At 60 s | Grace | Later | Missing | Repeat | Inversions | Failed | First 10 s | Last 10 s | Growth | Peak | Drain ms | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [queued-1](queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 7.2 | 12.7 | +5.5 | 109 | 1.199 | pass |
| [queued-2](queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.9 | 1 | -0.9 | 70 | 1.251 | pass |
| [queued-3](queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1 | +0.1 | 72 | 0.806 | pass |
| [queued-4](queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 6.4 | 4.4 | -2.0 | 97 | 0.914 | pass |
| [queued-5](queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1 | 2.2 | +1.2 | 58 | 0.710 | pass |
| [final73-queued-1](final73-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.3 | 7.2 | +5.9 | 225 | 1.130 | fail (p99 latency) |
| [final73-queued-2](final73-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 2.9 | 3.7 | +0.8 | 85 | 0.784 | pass |
| [final73-queued-3](final73-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 2.9 | 2.6 | -0.3 | 47 | 0.943 | pass |
| [final73-queued-4](final73-queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1 | 1 | +0.0 | 74 | 0.837 | pass |
| [final73-queued-5](final73-queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 2 | 9.1 | +7.1 | 69 | 1.110 | pass |
| [direct73-queued-1](direct73-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.4 | 77.2 | +75.8 | 214 | 1.139 | fail (backlog growth) |
| [direct73-queued-2](direct73-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 5 | 4.5 | -0.5 | 150 | 1.552 | fail (p99 latency) |
| [direct73-queued-3](direct73-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1 | +0.1 | 105 | 0.958 | pass |
| [direct73-queued-4](direct73-queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 2.2 | 1 | -1.2 | 106 | 1.984 | pass |
| [direct73-queued-5](direct73-queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.1 | 14 | +12.9 | 58 | 1.109 | fail (backlog growth) |

The first and last means use ten one-second backlog samples each.
Peak counts dispatched values without a matching success at every
dispatch. Queue and age are sampled gauges. Age is the maximum across
the runner and writer. The final five columns are changes in source
replacements, sink replacements, unchanged values, rate-limit delays
and overflows. CPU is a percentage of one logical core. Memory is the
Docker working set. Trial summaries include the final GET, failure and
refusal counters, restarts and input checks.

| Run | p50 / p95 / p99 ms | Max lag ms | CPU % | Mean MiB | Peak MiB | Queue | Age (s) | Source | Sink | Unchanged | Delayed | Overflow |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| queued-1 | 0.773 / 33.336 / 70.254 | 6.530 | 15.83 | 16.35 | 19.43 | 86 | 0.08613 | 0 | 0 | 0 | 0 | 0 |
| queued-2 | 0.757 / 20.164 / 39.608 | 6.395 | 15.77 | 19.19 | 21.41 | 42 | 0.04171 | 0 | 0 | 0 | 0 | 0 |
| queued-3 | 0.729 / 7.661 / 46.490 | 6.025 | 15.35 | 18.92 | 21.81 | 70 | 0.06974 | 0 | 0 | 0 | 0 | 0 |
| queued-4 | 0.741 / 34.450 / 58.740 | 10.119 | 15.40 | 16.99 | 19.32 | 71 | 0.07018 | 0 | 0 | 0 | 0 | 0 |
| queued-5 | 0.727 / 10.598 / 30.586 | 6.198 | 15.10 | 19.45 | 21.48 | 27 | 0.02643 | 0 | 0 | 0 | 0 | 0 |
| final73-queued-1 | 0.755 / 41.624 / 171.696 | 7.604 | 16.18 | 17.75 | 19.52 | 219 | 0.21902 | 0 | 0 | 0 | 0 | 0 |
| final73-queued-2 | 0.709 / 14.272 / 64.038 | 5.730 | 15.57 | 19.59 | 21.66 | 70 | 0.06960 | 0 | 0 | 0 | 0 | 0 |
| final73-queued-3 | 0.730 / 9.754 / 34.575 | 6.545 | 15.15 | 17.14 | 19.74 | 46 | 0.04559 | 0 | 0 | 0 | 0 | 0 |
| final73-queued-4 | 0.722 / 7.017 / 46.026 | 5.583 | 15.32 | 19.24 | 22.06 | 60 | 0.05847 | 0 | 0 | 0 | 0 | 0 |
| final73-queued-5 | 0.721 / 14.382 / 49.078 | 5.859 | 15.32 | 16.02 | 18.89 | 62 | 0.06202 | 0 | 0 | 0 | 0 | 0 |
| direct73-queued-1 | 0.750 / 153.070 / 192.724 | 6.723 | 16.11 | 19.07 | 21.94 | 208 | 0.20768 | 0 | 0 | 0 | 0 | 0 |
| direct73-queued-2 | 0.716 / 23.946 / 120.313 | 7.678 | 15.41 | 19.17 | 21.59 | 121 | 0.12058 | 0 | 0 | 0 | 0 | 0 |
| direct73-queued-3 | 0.732 / 36.409 / 76.063 | 6.461 | 15.67 | 19.28 | 21.41 | 94 | 0.09137 | 0 | 0 | 0 | 0 | 0 |
| direct73-queued-4 | 0.732 / 7.204 / 44.393 | 6.096 | 15.36 | 19.13 | 21.34 | 105 | 0.10269 | 0 | 0 | 0 | 0 | 0 |
| direct73-queued-5 | 0.751 / 19.105 / 43.316 | 6.779 | 15.03 | 19.17 | 21.68 | 55 | 0.05428 | 0 | 0 | 0 | 0 | 0 |

## Across valid trials

Pool individual actual dispatch to first matching 2xx intervals per
configuration, including grace. Percentiles use nearest rank. CPU and
mean memory average trial means. Peak memory is the largest sample.
The [three previous configurations](../hot/README.md) each ran three
times. Camel counts waiting evaluations. DataLink also counts active work.

| Configuration | By grace | Backlog checks | CPU % | Mean MiB | Peak MiB | p50 ms | p95 ms | p99 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| DataLink · 4,096 | 180,000/180,000 | 3/3 | 16.32 | 17.73 | 20.36 | 0.779 | 228.839 | 581.467 |
| Camel · 1,024 | 180,000/180,000 | 2/3 | 37.25 | 401.28 | 494.73 | 0.911 | 234.649 | 495.499 |
| Camel · 4,096 | 180,000/180,000 | 1/3 | 37.17 | 411.75 | 489.20 | 0.901 | 688.262 | 1013.013 |
| 3e7310e | 300,000/300,000 | 5/5 | 15.49 | 18.18 | 21.81 | 0.744 | 19.404 | 56.386 |
| 2d8615a | 300,000/300,000 | 5/5 | 15.51 | 17.95 | 22.06 | 0.727 | 17.488 | 61.402 |
| d6f6de6 | 300,000/300,000 | 3/5 | 15.51 | 19.16 | 21.94 | 0.736 | 35.134 | 153.070 |

Compared with the #72 DataLink trials, d6f6de6 used 0.81 percentage
points less CPU and 1.43 MiB more mean memory. Both remained below
both Camel means. The earlier DataLink and Camel rows use the same
procedure on this shared host at different times.

## Where time went

The following three **instrumented** trials on 685cdc7 are separate.
They use the earlier delivery and backlog checks. A pass in their
summary does not assess either new latency threshold.

| Run | At 60 s | Grace | Later | Missing | Repeat | Inversions | Failed | First 10 s | Last 10 s | Growth | Peak | Drain ms | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [stage-queued-1](stage-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 3.4 | 1 | -2.4 | 220 | 0.685 | pass |
| [stage-queued-2](stage-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1.3 | +0.4 | 125 | 0.846 | pass |
| [stage-queued-3](stage-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 12.6 | 2 | -10.6 | 61 | 1.485 | pass |

| Run | p50 / p95 / p99 ms | Max lag ms | CPU % | Mean MiB | Peak MiB | Queue | Age (s) | Source | Sink | Unchanged | Delayed | Overflow |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| stage-queued-1 | 0.761 / 80.067 / 179.862 | 6.074 | 16.00 | 20.75 | 24.53 | 189 | 0.18798 | 0 | 0 | 0 | 0 | 0 |
| stage-queued-2 | 0.750 / 18.745 / 49.612 | 5.392 | 15.57 | 21.17 | 24.24 | 49 | 0.04856 | 0 | 0 | 0 | 0 | 0 |
| stage-queued-3 | 0.772 / 18.865 / 51.943 | 9.580 | 15.67 | 22.53 | 26.39 | 54 | 0.05334 | 0 | 0 | 0 | 0 | 0 |

Mean elapsed time in microseconds per value, grouped by sequence.
The last two rows show 1,000-value groups in the first profile.
The total ends at the observer, before the return to DataLink.

| Trial / IDs | MQTT | Decode | Queue | Eval | Writer | Prepare | Send | To observer | Observer | Forward | Return | Total |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 122.57 | 5.09 | 11773.28 | 4.61 | 3.81 | 8.19 | 6.87 | 30.21 | 7.74 | 639.67 | 41.95 | 12602.05 |
| 2 | 121.69 | 4.90 | 2381.64 | 4.58 | 3.58 | 8.19 | 6.75 | 29.62 | 7.22 | 608.79 | 40.38 | 3176.96 |
| 3 | 118.87 | 4.87 | 2392.85 | 4.66 | 3.50 | 8.58 | 6.84 | 29.75 | 7.27 | 629.79 | 40.03 | 3206.98 |
| 1 / 41000–41999 | 202.20 | 7.81 | 58421.90 | 4.95 | 7.79 | 11.26 | 10.05 | 44.40 | 13.92 | 1019.55 | 62.52 | 59743.82 |
| 1 / 42000–42999 | 162.38 | 6.63 | 174320.45 | 4.11 | 6.50 | 8.52 | 8.53 | 36.05 | 11.08 | 776.75 | 51.51 | 175341.01 |

During group 41, the observer's reverse proxy alone averaged more than
the 1 ms input interval. This includes the network, repository, database
and proxy response handling. These timestamps cannot separate those
costs. The next group spent an average 174 ms waiting for earlier
writes despite lower service times. All 180,000 requests reused a connection.
There were no failed writes, rate-limit delays or cgroup throttling.
Total mapper GC pauses since warm-up were 18.62, 16.88 and 18.04 ms
over the respective minutes.

The earlier [serial control](../hot/README.md) used the same observer
and one active PATCH without MQTT. Median service was 0.643–0.652 ms.
Waiting for the previous response delayed dispatch by up to 127, 65 and
54 ms, making all three inputs inconclusive. The short response times
exclude that wait.

### Change and limitations

There is little time to save in scheduling compared with forwarding.
To reduce per-write work without overlapping retries, DataLink now
avoids constructing unused tracing and logging attributes and sizes
the sink slice once. A local benchmark isolated the ordered handoff
with a stub PATCH and a 1 ns limiter interval. On an M4 Pro with Go
1.27.5 and GOMAXPROCS=2, the median of five samples fell from
1,704 to 1,534 ns/op, 1,688 to 1,280 B/op and 23 to 18 allocations/op.
The review build took 1,554 ns/op with the same allocation counts.
See the [before](before.txt), [initial](after.txt) and [reviewed](reviewed.txt)
samples. To repeat,
use the same benchmark file on each checkout with tracing disabled.

```sh
GOMAXPROCS=2 go test ./internal/writer -run '^$' -bench '^BenchmarkOrderedWrite$' -count 5
```

In d6f6de6 direct mappings pass through an existing map when only one
pair is fresh. In the isolated evaluation benchmark this reduced the
median from 73.41 to 7.081 ns/op and eliminated both allocations
(336 B/op). See the [earlier](before-direct.txt) and [new](after-direct.txt)
runs of `BenchmarkDirectEvaluation` in `./internal/runtime` with the
same flags.

These savings cannot compensate for sustained service above 1 ms.
Keeping one PATCH in flight preserves per-Property order even when
the first request needs a retry. The shared host and varying repository
times limit attribution of differences between runs.

### Reproduce the profile

Apply [stage.patch](stage.patch) only to a disposable checkout of
685cdc7, with `git apply --unidiff-zero`. Run
`benchmarks/reliability/run.sh hot queued 10000` three times. This probe
assumes one source and sink and the fixture's exact payload. It adds
a fixed timestamp array, HTTP trace callbacks, buffered CSV output,
and memory and cgroup sampling every 1,000 writes. Mean CPU across
the three profiles was 15.75% and mean memory 21.48 MiB, compared
with 16.32% and 17.73 MiB previously. The extra measurements perturb
the run and do not provide a controlled estimate of profiling cost.

Each folder has versions, configuration, running image ID, resource
samples, summary and gzip-compressed driver events. For the profiles,
skip the warm-up row after the header in `timing.csv.gz`. Match ID and
dispatch timestamp with the driver input and join the observer triples
in response order, checking their last element against the response
timestamp. Subtract consecutive Unix nanosecond timestamps in this order.

1. Dispatch, MQTT callback, admission, evaluation start, enqueue and selection.
2. HTTP connection acquired, request written, observer entry, proxy start,
   observer completion and PATCH return.

Event timestamps on separate goroutines can overlap. The per-group
means in `groups.csv` divide each difference by 1,000. The final column
uses observer completion minus dispatch. Each `gc.txt` line starts with
STAGE, write count after warm-up, completion time, cumulative GC count,
pause nanoseconds, allocated bytes and the cgroup CPU counters.
