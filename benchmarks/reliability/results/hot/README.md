<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# One Property at 1,000 updates per second

[Run the test](../../README.md#one-property-at-1000-updates-per-second) ·
[Target and checks](https://github.com/eclipse-basyx/basyx-datalink/issues/71)

All three ordered trials confirmed **60,000/60,000 in order** within
one second of grace. Four of the 180,000 confirmations used grace.
No requests failed or repeated. Each final GET matched. This result
covers three minutes of input on one shared host. Tail latency varied
widely. For example, in the second trial half the values arrived within
0.78 ms but the slowest 1% took about 674 ms or more.

All six Camel trials had valid inputs. Each confirmed 59,999 values
during the minute and one in grace, in order. Backlog grew by more
than ten in one of the three default trials and two of the three
trials at 4,096. There is too much variation to attribute a difference
to capacity alone.

In latest mode the mapper confirmed 59,298 values. The 57 source and
645 sink replacements account for the 702 gaps. All three serial
controls caught up by grace, but peak dispatch lag exceeded 50 ms
each time. Exclude these from capacity estimates.

## How to read the trials

Each row schedules 60,000 distinct 256 B messages to one mapping at
1 ms intervals after a separate warm-up. The MQTT runs use QoS 1.
The serial control sends direct PATCHes with one request in flight.
All paths cross the same observer and use BaSyx Go 1.1.7 with PostgreSQL
18. Each mapper has two CPUs and 2 GiB. Only one workload ran at a time
on an Apple M4 Pro with Docker Desktop.

DataLink used 10,000 writes/s with latest delivery or an ordered
capacity of 4,096 including the active update. Camel used a 1 GiB
heap and compact headers. Its [serial lane](https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.core/src/main/java/dk/aau/smartproductionlab/dmp/core/execution/SerialLane.java)
counts only waiting evaluations. At capacity, it merges a trigger
into the newest waiting item. DataLink rejects an incoming update
at capacity and counts it. The numbers below measure the gap seen
by the observer. They cannot establish where Camel lost a value.

Grace and later count additional distinct confirmations. Missing counts
those never observed. First and last are the means of ten samples of
sent minus distinct successes, one per second. Growth above ten fails
the stability check. Peak measures the largest gap at dispatch. Drain
measures time after the scheduled end until all values were accepted.
A dash indicates missing data or a metric that does not apply.

| Run | At 60 s | Grace | Later | Missing | Repeat | Inversions | Failed | First 10 s | Last 10 s | Growth | Peak | Drain ms | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [queued-1](queued-1/summary.json) | 59998 | 2 | 0 | 0 | 0 | 0 | 0 | 1 | 1.1 | +0.1 | 389 | 1.327 | pass |
| [queued-2](queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 24.9 | 5.8 | -19.1 | 716 | 0.971 | pass |
| [queued-3](queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 3.5 | 3.6 | +0.1 | 60 | 0.728 | pass |
| [camel-1](camel-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 44.3 | 127.2 | +82.9 | 364 | 0.997 | fail (backlog growth) |
| [camel-2](camel-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 113.9 | 4.8 | -109.1 | 649 | 0.966 | pass |
| [camel-3](camel-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 47.5 | 1.3 | -46.2 | 229 | 1.234 | pass |
| [camel4096-1](camel4096-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 67.6 | 414 | +346.4 | 1142 | 0.904 | fail (backlog growth) |
| [camel4096-2](camel4096-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 112.5 | 5.5 | -107.0 | 534 | 1.003 | pass |
| [camel4096-3](camel4096-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 53.1 | 475.6 | +422.5 | 1023 | 0.889 | fail (backlog growth) |
| [latest-1](latest-1/summary.json) | 59297 | 1 | 0 | 702 | 0 | 0 | 0 | 72.3 | 688 | +615.7 | 704 | — | fail (replacement) |
| [serial-1](serial-1/summary.json) | 60000 | 0 | 0 | 0 | 0 | 0 | 0 | 0.2 | 0 | -0.2 | 1 | 0.000 | inconclusive (driver) |
| [serial-2](serial-2/summary.json) | 59998 | 2 | 0 | 0 | 0 | 0 | 0 | 0.1 | 0.3 | +0.2 | 1 | 1.914 | inconclusive (driver) |
| [serial-3](serial-3/summary.json) | 60000 | 0 | 0 | 0 | 0 | 0 | 0 | 0.1 | 0.1 | +0.0 | 1 | 0.000 | inconclusive (driver) |

### Preliminary delivery

| Run | At 60 s | Grace | Later | Missing | Repeat | Inversions | Failed | First 10 s | Last 10 s | Growth | Peak | Drain ms | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [profile71](profile71/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 11 | +10.1 | 100 | 0.698 | fail (backlog growth) |
| [initial-queued-1](initial-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 551.5 | +550.6 | 1500 | 0.824 | fail (backlog growth) |
| [initial-queued-2](initial-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.2 | 1 | -0.2 | 392 | 0.744 | pass |
| [initial-queued-3](initial-queued-3/summary.json) | 59973 | 27 | 0 | 0 | 0 | 0 | 0 | 1 | 10.2 | +9.2 | 219 | 26.979 | pass |
| [initial-serial-1](initial-serial-1/summary.json) | 60000 | 0 | 0 | 0 | 0 | 0 | 0 | 0.4 | 0 | -0.4 | 1 | 0.000 | inconclusive (driver) |
| [initial-latest-1](initial-latest-1/summary.json) | 58567 | 1 | 0 | 1432 | 0 | 0 | 0 | 71.1 | 1282 | +1210.9 | 1435 | — | fail (replacement) |
| [initial-camel-1](initial-camel-1/summary.json) | 59696 | 1 | 0 | 303 | 0 | 0 | 0 | 59.1 | 305.8 | +246.7 | 1328 | — | fail (delivery) |

## Latency and resources

Latency runs from dispatch to first success. Max lag measures dispatch
against the schedule. CPU is percent of a logical core. Memory is the
Docker working set. For the direct control both refer to the repository.
Queue and age are the largest sampled admission count and oldest age
across the runner and writer. The last five columns are changes to
the source and sink replacement, unchanged, delayed and overflow
counters. Each summary includes the input checks and restart count.

| Run | p50 / p95 / p99 ms | Max lag ms | CPU % | Mean MiB | Peak MiB | Queue | Age (s) | Source | Sink | Unchanged | Delayed | Overflow |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| queued-1 | 0.825 / 229.161 / 361.982 | 24.328 | 17.12 | 17.77 | 20.21 | 367 | 0.36654 | 0 | 0 | 0 | 0 | 0 |
| queued-2 | 0.778 / 549.003 / 674.333 | 13.595 | 16.35 | 17.80 | 20.36 | 705 | 0.70482 | 0 | 0 | 0 | 0 | 0 |
| queued-3 | 0.763 / 18.775 / 37.558 | 6.429 | 15.50 | 17.62 | 19.27 | 47 | 0.04691 | 0 | 0 | 0 | 0 | 0 |
| camel-1 | 0.868 / 207.159 / 338.995 | 6.796 | 36.38 | 423.54 | 494.73 | — | — | — | — | — | — | — |
| camel-2 | 1.019 / 394.522 / 566.284 | 8.258 | 37.85 | 396.62 | 484.37 | — | — | — | — | — | — | — |
| camel-3 | 0.957 / 94.712 / 201.609 | 10.138 | 37.52 | 383.68 | 443.67 | — | — | — | — | — | — | — |
| camel4096-1 | 1.215 / 856.302 / 1103.728 | 7.660 | 38.25 | 407.75 | 486.57 | — | — | — | — | — | — | — |
| camel4096-2 | 0.866 / 322.272 / 513.118 | 10.450 | 36.98 | 426.16 | 489.20 | — | — | — | — | — | — | — |
| camel4096-3 | 0.862 / 839.920 / 1011.019 | 12.334 | 36.27 | 401.35 | 480.33 | — | — | — | — | — | — | — |
| latest-1 | 0.757 / 1.339 / 2.120 | 5.096 | 15.14 | 17.71 | 19.59 | 0 | 0.00264 | 57 | 645 | 0 | 0 | 0 |
| serial-1 | 0.652 / 1.007 / 1.387 | 126.670 | 39.03 | 23.93 | 31.67 | — | — | — | — | — | — | — |
| serial-2 | 0.650 / 0.943 / 1.321 | 64.593 | 38.74 | 24.39 | 26.41 | — | — | — | — | — | — | — |
| serial-3 | 0.643 / 0.936 / 1.280 | 54.162 | 39.04 | 24.13 | 33.36 | — | — | — | — | — | — | — |

### Preliminary resources and latency

| Run | p50 / p95 / p99 ms | Max lag ms | CPU % | Mean MiB | Peak MiB | Queue | Age (s) | Source | Sink | Unchanged | Delayed | Overflow |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| profile71 | 0.804 / 32.796 / 72.123 | 10.096 | 16.95 | 16.10 | 18.32 | 84 | 0.08345 | 0 | 0 | 0 | 0 | 0 |
| initial-queued-1 | 0.856 / 1324.435 / 1490.222 | 17.082 | 17.46 | 18.94 | 21.42 | 1492 | 1.49145 | 0 | 0 | 0 | 0 | 0 |
| initial-queued-2 | 0.815 / 306.811 / 378.280 | 6.947 | 16.62 | 18.71 | 22.03 | 379 | 0.37891 | 0 | 0 | 0 | 0 | 0 |
| initial-queued-3 | 0.754 / 118.671 / 208.663 | 8.033 | 16.12 | 17.99 | 21.44 | 210 | 0.20954 | 0 | 0 | 0 | 0 | 0 |
| initial-serial-1 | 0.627 / 1.030 / 1.477 | 422.026 | 39.31 | 26.42 | 28.23 | — | — | — | — | — | — | — |
| initial-latest-1 | 0.748 / 1.718 / 2.417 | 14.311 | 15.69 | 17.02 | 19.73 | 0 | 0.00816 | 135 | 1297 | 0 | 0 | 0 |
| initial-camel-1 | 0.866 / 986.994 / 1193.869 | 9.939 | 37.57 | 411.49 | 540.09 | — | — | — | — | — | — | — |

## Evidence

Each result links to its summary. The adjacent `events.jsonl.gz` holds
dispatch and independent receipt times, observer matches in response
order, statuses, metrics and the final check. Use `gzip -dc` to read it.
`resources.jsonl` holds Docker samples. `versions.txt` records the build
and dependencies. `running.txt` records the measured service's image ID.

The ordered runs, latest control, first serial control and first
default Camel trial used 4f190db. The remaining controls used 89264b7,
which adds the second Camel configuration and JVM checks. The hot
driver, observer and DataLink implementation are identical. Each Camel
trial has a `jvm.txt` from the running Java process. The first was
captured separately using the same process arguments and environment
checks. The default has no queue override. The larger setting adds
`-Ddmp.pendingEvaluations=4096`.

The earlier runs used the original observer, which could normalize a
whole-Property PUT. They did not check DataLink's failed and refused
counters. Keep them separate from the strict PATCH results. The
`initial-` runs used ac917f8. The `profile71` run used an instrumented
7b8d564 checkout with the new driver. Its [profile](profile71/profile.txt)
includes warm-up. HTTP tracing measured connection reuse, connection
acquisition, request send and response times. Allocation counts include
the whole process. All 60,000 attempts in the last trace sample used
an existing connection. Mean writer wait was 4.2 µs and the mean
response took 743 µs. The serial writer could keep up in the three
strict trials, so the runner still waits for each update's sinks.
