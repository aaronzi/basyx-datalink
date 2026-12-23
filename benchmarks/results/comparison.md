<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Latest and ordered delivery on BaSyx Go

[7eb6d8b](7eb6d8b/README.md) is a pre-merge candidate. The original
[0.3.0 results](https://github.com/eclipse-basyx/basyx-datalink/tree/0c7509e9b6c396a5b7ff89d65ab33e7f60bfe1fd/benchmarks/results/0.3.0)
are the release baseline. [Reproduce the sweeps](fixture/README.md) or
[run the longer tests](../reliability/README.md).

- **One Property at 1,000/s.** In five one-minute trials ordered
  delivery confirmed all 300,000 values in order by grace. Three
  trials missed both latency thresholds. One also exceeded the
  backlog growth limit. This rate remains a target.
- **1,000 Properties at 1 Hz each.** Both modes at the higher limit
  confirmed 8,000/8,000 values across two four-second trials each.
  All four hour-long attempts exceeded the driver lag limit.
- **Recovery.** All five loaded handoffs and six repository recoveries
  passed. Three of six broker recoveries missed the one-minute deadline.

## Test conditions

The December 21–22, 2026 runs used a shared Apple M4 Pro running
Docker Desktop with 14 virtual CPUs. Each mapper had two CPUs and 2 GiB.
The broker was Mosquitto and the backend was BaSyx Go 1.1.7 with
PostgreSQL 18. The two-pod integration fixture uses Go 1.1.6. No Java
repository results enter the comparison.

For each revision, the [pinned Go driver](https://github.com/eclipse-basyx/basyx-datalink/tree/0c7509e9b6c396a5b7ff89d65ab33e7f60bfe1fd/benchmarks)
used a local image override and checked each running DataLink container.
The [manifest](7eb6d8b/run.json) identifies the source, image, configuration
and checks. Separate [latest](7eb6d8b/latest/summary.md) and
[queued](7eb6d8b/queued/summary.md) sweeps used both limits for MQTT.
The latest sweep also ran direct PATCH, Camel and both Node-RED paths.
Camel missed its first canary at 1,000 mappings after 360 attempts, as
in the baseline. This is an unavailable result.

The default mode retains the latest pending value at 50 writes/s.
The higher limit is 10,000/s. Queued mappings include active work
in their capacity of 4,096 for one MQTT mapping or eight per mapping
for multiple mappings and devices. The controller checks response
timestamps against one second of grace and checks for residual traffic.
The original baseline counted the first batch collected after grace.
It lacks the individual rate-test timestamps needed to tighten that
cutoff retrospectively. Small timing differences may reflect this
change or host variability.

## One Property in the short sweep

The 10 Hz columns show median / p95 milliseconds from dispatch to first
success, with 90 samples per payload. In the separate four-second rate
sweep, All/s is the highest tested input rate with every value confirmed
by grace in every valid trial at that rate. First gap/s is the lowest
tested rate with a miss. Peak/s is the highest distinct write rate
before grace. Draining after the four seconds can put All/s above
Peak/s. Rates vary between runs and the adaptive sweep tests different
points.

| Mode · limit/s | 256 B (ms) | 16 KiB (ms) | Matched | All/s | First gap/s | Peak/s | Invalid hot trials |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 0.3.0 · 50 | 3.96 / 9.52 | 6.47 / 10.96 | 180/180 | 50 | 56 | 50.25 | 0 |
| 0.3.0 · 10,000 | 3.68 / 7.98 | 5.71 / 12.16 | 180/180 | 200 | 250 | 1265.00 | 0 |
| latest · 50 | 4.90 / 9.55 | 6.34 / 11.31 | 180/180 | 50 | 56 | 50.25 | 0 |
| latest · 10,000 | 6.94 / 11.02 | 6.10 / 11.83 | 180/180 | 300 | 400 | 1346.75 | 0 |
| queued · 50 | 5.02 / 9.09 | 8.20 / 11.59 | 180/180 | 62 | 68 | 50.25 | 0 |
| queued · 10,000 | 6.43 / 9.46 | 6.35 / 11.25 | 180/180 | 2000 | 2500 | 1624.00 | 0 |

At 1,000/s with the higher limit, latest delivery missed 76 of
4,000 vs 87 in the release. The queue confirmed all 4,000 including
one in grace. These short trials do not check ordering. The table
lists selected rates. Gap is missing at the cutoff. Extra counts
distinct responses later in drain. Late is included in Confirmed.

| Mode · limit/s | Rate/s | Valid trials | Confirmed | Late | Gap | Extra | Repeat | Errors |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 0.3.0 · 50 | 50 | 2 | 400/400 | 0 | 0 | 0 | 0 | 0 |
| 0.3.0 · 50 | 56 | 2 | 404/448 | 2 | 44 | 0 | 0 | 0 |
| 0.3.0 · 10,000 | 50 | 1 | 200/200 | 0 | 0 | 0 | 0 | 0 |
| 0.3.0 · 10,000 | 200 | 1 | 800/800 | 0 | 0 | 0 | 0 | 0 |
| 0.3.0 · 10,000 | 250 | 2 | 1,990/2,000 | 0 | 10 | 0 | 0 | 0 |
| 0.3.0 · 10,000 | 500 | 1 | 1,988/2,000 | 0 | 12 | 0 | 0 | 0 |
| 0.3.0 · 10,000 | 1000 | 1 | 3,913/4,000 | 1 | 87 | 0 | 0 | 0 |
| latest · 50 | 50 | 2 | 400/400 | 0 | 0 | 0 | 0 | 0 |
| latest · 50 | 56 | 2 | 402/448 | 2 | 46 | 0 | 0 | 0 |
| latest · 10,000 | 50 | 1 | 200/200 | 0 | 0 | 0 | 0 | 0 |
| latest · 10,000 | 500 | 1 | 1,998/2,000 | 0 | 2 | 0 | 0 | 0 |
| latest · 10,000 | 1000 | 1 | 3,924/4,000 | 0 | 76 | 0 | 0 | 0 |
| queued · 50 | 50 | 1 | 200/200 | 0 | 0 | 0 | 0 | 0 |
| queued · 10,000 | 50 | 1 | 200/200 | 0 | 0 | 0 | 0 | 0 |
| queued · 10,000 | 500 | 1 | 2,000/2,000 | 0 | 0 | 0 | 0 | 0 |
| queued · 10,000 | 1000 | 1 | 4,000/4,000 | 1 | 0 | 0 | 0 | 0 |

## Mapping scale

Each mapping receives one 256 B MQTT message per second. Counts are
distinct confirmations by grace over two valid four-second trials.
The 50/s limit cannot sustain 1,000/s. Ordered delivery can drain
after the burst, provided the queue does not overflow.

| Mode · limit/s | 1 Property | 10 | 100 | 1,000 |
| --- | ---: | ---: | ---: | ---: |
| 0.3.0 · 50 | 8/8 | 80/80 | 502/800 | 502/8,000 |
| 0.3.0 · 10,000 | 8/8 | 80/80 | 800/800 | 8,000/8,000 |
| latest · 50 | 8/8 | 80/80 | 502/800 | 501/8,000 |
| latest · 10,000 | 8/8 | 80/80 | 800/800 | 8,000/8,000 |
| queued · 50 | 8/8 | 80/80 | 501/800 | 500/8,000 |
| queued · 10,000 | 8/8 | 80/80 | 800/800 | 8,000/8,000 |

For 1,000 mappings, writes/s excludes grace and Missing excludes the
extra responses in drain. CPU is the mean percentage of one logical
core. Idle and mean memory are Docker working sets. Peak is the largest
sample during either trial. At 10,000/s the candidate used less CPU
in both modes than 0.3.0. Mean memory decreased for latest and
increased for ordered.

| Mode · limit/s | Valid trials | Late | Extra | Missing | Writes/s | CPU % | Idle MiB | Mean MiB | Peak MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 0.3.0 · 50 | 2 | 100 | 1818 | 5680 | 50.25 | 9.68 | 136.15 | 157.72 | 167.33 |
| 0.3.0 · 10,000 | 2 | 35 | 0 | 0 | 995.62 | 17.76 | 132.48 | 141.27 | 145.71 |
| latest · 50 | 2 | 100 | 1818 | 5681 | 50.12 | 9.57 | 132.58 | 156.24 | 169.82 |
| latest · 10,000 | 2 | 1 | 0 | 0 | 999.88 | 15.05 | 123.56 | 105.87 | 124.30 |
| queued · 50 | 2 | 100 | 7500 | 0 | 50.00 | 10.55 | 147.38 | 141.59 | 150.91 |
| queued · 10,000 | 2 | 0 | 0 | 0 | 1000.00 | 14.84 | 135.27 | 147.54 | 172.43 |

## One minute of ordered delivery

[These nine trials](https://github.com/eclipse-basyx/basyx-datalink/tree/685cdc73022354842f5244ab276afe13b9e122be/benchmarks/reliability/results/hot)
used the strict PATCH check from [#72](https://github.com/eclipse-basyx/basyx-datalink/pull/72).
Each configuration ran three times in a fresh stack with one Property,
1,000 distinct 256 B messages per second, MQTT QoS 1, two CPUs and 2 GiB.
DataLink used a write limit of 10,000/s. All nine inputs were valid.
Every value arrived in order by the end of one second of grace.

| Configuration | By grace | Backlog checks | CPU % | Mean MiB | Peak MiB | p50 ms | p95 ms | p99 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| DataLink · 4,096 | 180,000/180,000 | 3/3 | 16.32 | 17.73 | 20.36 | 0.779 | 228.839 | 581.467 |
| Camel · 1,024 | 180,000/180,000 | 2/3 | 37.25 | 401.28 | 494.73 | 0.911 | 234.649 | 495.499 |
| Camel · 4,096 | 180,000/180,000 | 1/3 | 37.17 | 411.75 | 489.20 | 0.901 | 688.262 | 1013.013 |

The percentiles pool 180,000 dispatch-to-first-success intervals per
row using nearest rank. CPU is the mean percentage of one logical core.
Mean memory averages the three trial means of Docker working set and
peak memory is the largest sample. The backlog check allows an increase
of at most ten values between the first and last ten-second means.

DataLink used less CPU and memory in these trials. Default Camel had
the lower pooled p99. All 4,497 DataLink delays above 500 ms occurred
in a single run, whose peak backlog reached 716. The host was shared.
Three trials per setting cannot isolate the effect of queue size.
DataLink counts active work toward its limit. Camel counts waiting
evaluations and merges a trigger into the newest one when full.
Preliminary runs used a different observer and are excluded.

## Ordered trials after the latency and handoff changes

The same strict procedure ran five times per revision. See
[the stage profiles and each latency trial](../reliability/results/latency/README.md)
and [the handoff build trials](../reliability/results/handoff/README.md).
The final five rows in the latter report are the 7eb6d8b trials.
The table uses the same pooled method as the nine trials above.

| Configuration | By grace | Backlog checks | CPU % | Mean MiB | Peak MiB | p50 ms | p95 ms | p99 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| d6f6de6 | 300,000/300,000 | 3/5 | 15.51 | 19.16 | 21.94 | 0.736 | 35.134 | 153.070 |
| 7eb6d8b | 300,000/300,000 | 4/5 | 15.92 | 19.13 | 22.24 | 0.754 | 90.628 | 211.407 |

The final build's nine responses during grace brought all five trials
to 60,000/60,000. The final GETs matched. There were no inversions,
duplicates, failed writes, overflows, replacements or restarts.
Pooled p95 and p99 rose from d6f6de6 to 7eb6d8b. In the second trial
on 7eb6d8b the backlog reached 455 and p99 reached 418.840 ms.
The final two trials met the latency and backlog targets. All five
would have to pass to meet the goal.

## Sustained load and recovery

The 10-second smoke tests at the higher limit each confirmed 10,000
values. At the default 50/s, latest delivery confirmed 550 by grace.
The following hour-long runs used the higher limit. The arrows compare
the first and last ten-minute means. Each attempt had zero restarts,
zero repeat successes and 1,000 correct final values. The first attempts in both modes
exceeded the 50 ms maximum driver lag. Both modes ran again.

| Mode / attempt | Result | Confirmed | Late | Missing | Max lag ms | CPU % | Mean MiB | Growth | Pending | Queued | Oldest writer ms | Oldest queue ms |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| latest | inconclusive | 3,595,000 | 1 | 5,000 | 81.11 | 16.36 → 16.01 | 137.76 → 214.43 | +55.7% | 13.27 → 22.02 | 0.00 → 0.00 | 11.09 → 22.30 | 0.00 → 0.00 |
| latest-2 | inconclusive | 3,597,000 | 1 | 3,000 | 69.03 | 15.95 → 15.78 | 166.05 → 210.36 | +26.7% | 10.12 → 10.74 | 0.00 → 0.00 | 7.93 → 8.59 | 0.00 → 0.00 |
| queued | inconclusive | 3,600,000 | 1 | 0 | 81.07 | 15.71 → 15.90 | 151.73 → 222.71 | +46.8% | 7.54 → 18.04 | 8.29 → 19.70 | 5.32 → 16.06 | 6.87 → 18.31 |
| queued-2 | inconclusive | 3,600,000 | 1 | 0 | 85.92 | 15.71 → 15.75 | 141.44 → 194.35 | +37.4% | 33.69 → 35.96 | 43.11 → 39.50 | 34.59 → 33.72 | 41.72 → 37.95 |

All four hour-long inputs are inconclusive. Maximum send lag ranged
from 69.03 to 85.92 ms, above the 50 ms limit. Both ordered runs
confirmed every value, and the latest runs missed 5,000 and 3,000.
These observations cannot establish the 99.9% delivery target. All
four runs warrant investigation. Mean working set increased by
26.7% to 55.7%, above the 10% threshold, and the mean number of pending
writes rose in every run. The first ordered run also showed a rise in
queued values. These windows alone cannot establish a memory leak. Later
[runs over eight hours](../reliability/results/memory/README.md) found the
cause, transparent huge pages, and no leak.

After 30 seconds offline, the repository recovered in all six trials.
The ordered runs filled the 8,000 aggregate slots and counted 22,000
overflows each. After a broker interruption two of three latest and
one of three ordered runs reached the correct final values within
60 seconds. One successful ordered recovery confirmed only 1,110 of
3,000 fresh readings by grace. Convergence alone cannot show whether
every reading arrived. See [the outage gaps, probes, first unmet
criteria and raw series](7eb6d8b/recovery/README.md).

The [extended handoff test](../reliability/results/handoff/README.md)
observed 39 repeated successes in one run on d6f6de6. On 7eb6d8b
all five runs had zero repeats across 2,810 successful PATCHes. One
additional attempt returned HTTP 502 during scale-down. No steady
phase added a target GET. The longest stop and freeze takeovers were
7.277 and 23.301 seconds. All 20 outputs converged each time. The
five device commands arrived once each in order. A read before writing
cannot ensure exactly-once execution across ambiguous failures.

## Simulated devices

These 50/s profiles show matched / sent and median / p95 milliseconds.
The [full tables](7eb6d8b/latest/summary.md) also count repeated polls.
The results describe these simulators and polling intervals.

| Protocol | 0.3.0 | Latest | Queued |
| --- | ---: | ---: | ---: |
| bacnet | 90/90 · 92.64 / 117.22 | 90/90 · 76.67 / 125.82 | 90/90 · 71.30 / 126.42 |
| can | 90/90 · 3.69 / 13.64 | 90/90 · 4.40 / 18.03 | 90/90 · 3.76 / 11.06 |
| enip | 90/90 · 54.53 / 122.12 | 90/90 · 90.35 / 128.83 | 90/90 · 79.95 / 121.93 |
| http | 90/90 · 56.45 / 102.80 | 90/90 · 61.60 / 108.63 | 90/90 · 60.77 / 115.42 |
| iolink | 90/90 · 110.23 / 135.50 | 90/90 · 77.15 / 111.15 | 90/90 · 72.29 / 113.24 |
| modbus | 90/90 · 53.04 / 97.84 | 90/90 · 57.19 / 105.91 | 90/90 · 68.25 / 118.81 |
| mtconnect | 90/90 · 78.07 / 98.33 | 90/90 · 82.14 / 121.90 | 90/90 · 88.18 / 121.18 |
| opcua | 90/90 · 58.01 / 103.48 | 90/90 · 55.90 / 104.21 | 90/90 · 63.68 / 108.30 |
| s7 | 90/90 · 62.84 / 109.59 | 90/90 · 71.17 / 123.79 | 90/90 · 74.57 / 122.96 |
| snmp | 90/90 · 60.94 / 106.44 | 90/90 · 71.20 / 121.15 | 90/90 · 87.69 / 138.66 |
| sparkplug | 90/90 · 14.30 / 38.04 | 90/90 · 18.42 / 42.64 | 90/90 · 15.28 / 35.90 |

## Earlier evidence and integration

- [7b8d564](7b8d564/README.md) preserves the three short trials that
  motivated the ordered throughput work. The original [recovery series](../reliability/results/README.md)
  includes an inconclusive hour and 14 duplicate handoff successes.
- [685cdc7](685cdc7/README.md) includes the repeat sweeps and
  [recovery tests](685cdc7/recovery/README.md). Its valid latest hour
  confirmed 3,588,741/3,600,000 values, below 99.9%. Three loaded
  trials recorded 8, 10 and 6 repeated successes.
- [d6f6de6](d6f6de6/README.md) covers the latency changes before
  replica handoff initialization.
- [7eb6d8b](7eb6d8b/README.md) includes all six implementation layers.
  Repeat the comparison on the integrated commit after merge. Keep
  each run separate and use a release name only for a tested release.
