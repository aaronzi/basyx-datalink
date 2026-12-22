<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Loaded replica handoff

[Run the test](../../README.md) · [Acceptance criteria](https://github.com/eclipse-basyx/basyx-datalink/issues/74)

**All five handoffs passed on 7eb6d8b.** The proxy observed 2,811
PATCH attempts, 2,810 successful responses and no repeated successes.
One request for Output18 returned HTTP 502 during scale-down in trial 1.
The proxy cannot determine whether that request took effect. No steady
phase made an extra target GET. The five trials used 423 initialization
reads in total. The slowest stop and freeze takeovers were 7.277 s and
23.301 s. The separate latency goal remains open.

## How to read the tables

Each trial used a fresh namespace, two pods, 20 mappings and simulated
devices. Even-numbered mappings kept the latest value. Odd-numbered
mappings used queues of eight. Each trial used the integration fixture
with BaSyx Go 1.1.6 and PostgreSQL 18. The separate one-minute trials
below used Go 1.1.7.

Stop and freeze show the time to observe the new owner in seconds.
The budgets are 20 and 45 seconds. Each device sequence lists the
commands in order. Each output sequence gives the values checked on all
20 Properties, including held values and a final change back from b to a.

In each phase table the four numbers are PATCH attempts, 2xx responses,
consecutive repeated successes for the same output and initialization
GETs. A failed request alone does not count as a repeat. Only the target
Property GETs are counted. The trial links contain compressed test logs
including timestamps and pod names for every observed target request,
device ownership transitions, output checks and failures. Phase labels
use response completion. Counts of changed values vary because the
sources poll every second while the test changes inputs twice per second.

## Before the change

The [previous image](before74/images.txt) at d6f6de6 ran the extended
test from 26ef335. All 39 [repeated successes](before74/duplicates-1.csv)
were for held values. Nine repeated b on scale-up. Ten repeated d on
return and twenty repeated d during rollout. In 38 cases the two
responses came from different pods. The timestamps in the CSV are Unix
nanoseconds. The old build had no initialization GETs.

| Trial | Stop s | Freeze s | Attempts | 2xx | Repeat | GET | Device | All outputs | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [1](before74/trial-1.txt.gz) | 7.249 | 20.765 | 624 | 624 | 39 | 0 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | fail |

| Trial | Acquire | Steady | Down | Up | Changed | Freeze | Return | Rollout | Revisit |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 32 / 32 / 0 / 0 | 59 / 59 / 0 / 0 | 135 / 135 / 0 / 0 | 9 / 9 / 9 / 0 | 78 / 78 / 0 / 0 | 221 / 221 / 0 / 0 | 10 / 10 / 10 / 0 | 20 / 20 / 20 / 0 | 60 / 60 / 0 / 0 |

## First implementation

[Image and pod digests](after74/images.txt) for 26ef335.

| Trial | Stop s | Freeze s | Attempts | 2xx | Repeat | GET | Device | All outputs | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [1](after74/trial-1.txt.gz) | 7.307 | 21.805 | 531 | 531 | 0 | 84 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [2](after74/trial-2.txt.gz) | 7.265 | 20.75 | 557 | 557 | 0 | 86 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [3](after74/trial-3.txt.gz) | 7.251 | 22.825 | 624 | 624 | 0 | 75 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [4](after74/trial-4.txt.gz) | 7.267 | 21.789 | 510 | 510 | 0 | 91 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [5](after74/trial-5.txt.gz) | 7.259 | 19.255 | 565 | 565 | 0 | 81 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |

| Trial | Acquire | Steady | Down | Up | Changed | Freeze | Return | Rollout | Revisit |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 20 / 20 / 0 / 20 | 60 / 60 / 0 / 0 | 129 / 129 / 0 / 7 | 0 / 0 / 0 / 11 | 79 / 79 / 0 / 0 | 183 / 183 / 0 / 11 | 0 / 0 / 0 / 11 | 0 / 0 / 0 / 24 | 60 / 60 / 0 / 0 |
| 2 | 20 / 20 / 0 / 20 | 58 / 58 / 0 / 0 | 138 / 138 / 0 / 14 | 0 / 0 / 0 / 10 | 80 / 80 / 0 / 0 | 201 / 201 / 0 / 10 | 0 / 0 / 0 / 10 | 0 / 0 / 0 / 22 | 60 / 60 / 0 / 0 |
| 3 | 20 / 20 / 0 / 20 | 59 / 59 / 0 / 0 | 132 / 132 / 0 / 8 | 0 / 0 / 0 / 14 | 79 / 79 / 0 / 0 | 274 / 274 / 0 / 6 | 0 / 0 / 0 / 6 | 0 / 0 / 0 / 21 | 60 / 60 / 0 / 0 |
| 4 | 20 / 20 / 0 / 20 | 59 / 59 / 0 / 0 | 127 / 127 / 0 / 11 | 0 / 0 / 0 / 12 | 78 / 78 / 0 / 0 | 166 / 166 / 0 / 12 | 0 / 0 / 0 / 12 | 0 / 0 / 0 / 24 | 60 / 60 / 0 / 0 |
| 5 | 20 / 20 / 0 / 20 | 59 / 59 / 0 / 0 | 136 / 136 / 0 / 6 | 0 / 0 / 0 / 10 | 80 / 80 / 0 / 0 | 210 / 210 / 0 / 10 | 0 / 0 / 0 / 10 | 0 / 0 / 0 / 25 | 60 / 60 / 0 / 0 |

## After review

[Image and pod digests](reviewed74/images.txt) for 4362078. This revision
protects a restart from an outstanding PATCH on the same pod and
shares one read deadline across direct pairs. A fresh read cannot
guarantee exactly-once execution across overlapping owners or a lost
response.

| Trial | Stop s | Freeze s | Attempts | 2xx | Repeat | GET | Device | All outputs | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [1](reviewed74/trial-1.txt.gz) | 7.285 | 20.763 | 563 | 563 | 0 | 83 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [2](reviewed74/trial-2.txt.gz) | 7.257 | 20.776 | 527 | 527 | 0 | 87 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [3](reviewed74/trial-3.txt.gz) | 7.248 | 20.789 | 544 | 544 | 0 | 84 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [4](reviewed74/trial-4.txt.gz) | 7.27 | 21.799 | 532 | 532 | 0 | 88 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [5](reviewed74/trial-5.txt.gz) | 7.295 | 21.766 | 630 | 630 | 0 | 63 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |

| Trial | Acquire | Steady | Down | Up | Changed | Freeze | Return | Rollout | Revisit |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 20 / 20 / 0 / 20 | 58 / 58 / 0 / 0 | 145 / 145 / 0 / 8 | 0 / 0 / 0 / 10 | 79 / 79 / 0 / 0 | 201 / 201 / 0 / 10 | 0 / 0 / 0 / 10 | 0 / 0 / 0 / 25 | 60 / 60 / 0 / 0 |
| 2 | 20 / 20 / 0 / 20 | 60 / 60 / 0 / 0 | 125 / 125 / 0 / 11 | 0 / 0 / 0 / 11 | 80 / 80 / 0 / 0 | 182 / 182 / 0 / 11 | 0 / 0 / 0 / 11 | 0 / 0 / 0 / 23 | 60 / 60 / 0 / 0 |
| 3 | 20 / 20 / 0 / 20 | 60 / 60 / 0 / 0 | 123 / 123 / 0 / 11 | 0 / 0 / 0 / 10 | 79 / 79 / 0 / 0 | 202 / 202 / 0 / 10 | 0 / 0 / 0 / 10 | 0 / 0 / 0 / 23 | 60 / 60 / 0 / 0 |
| 4 | 20 / 20 / 0 / 20 | 60 / 60 / 0 / 0 | 130 / 130 / 0 / 10 | 0 / 0 / 0 / 11 | 77 / 77 / 0 / 0 | 185 / 185 / 0 / 11 | 0 / 0 / 0 / 11 | 0 / 0 / 0 / 25 | 60 / 60 / 0 / 0 |
| 5 | 20 / 20 / 0 / 20 | 59 / 59 / 0 / 0 | 138 / 138 / 0 / 3 | 0 / 0 / 0 / 6 | 79 / 79 / 0 / 0 | 274 / 274 / 0 / 6 | 0 / 0 / 0 / 6 | 0 / 0 / 0 / 22 | 60 / 60 / 0 / 0 |

## Final handoff test

[Image and pod digests](post74/images.txt) for 7eb6d8b. The writer also
checks earlier PATCH outcomes on repeated polls, handles shared targets
and ties cached values to the resolved registry endpoint.

| Trial | Stop s | Freeze s | Attempts | 2xx | Repeat | GET | Device | All outputs | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [1](post74/trial-1.txt.gz) | 7.238 | 19.243 | 534 | 533 | 0 | 102 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [2](post74/trial-2.txt.gz) | 7.277 | 23.301 | 503 | 503 | 0 | 86 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [3](post74/trial-3.txt.gz) | 7.232 | 19.251 | 596 | 596 | 0 | 85 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [4](post74/trial-4.txt.gz) | 7.254 | 20.284 | 666 | 666 | 0 | 62 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |
| [5](post74/trial-5.txt.gz) | 7.248 | 21.33 | 512 | 512 | 0 | 88 | 1,2,3,4,5 | a,b,b,c,d,d,d,a,b,a | pass |

| Trial | Acquire | Steady | Down | Up | Changed | Freeze | Return | Rollout | Revisit |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 20 / 20 / 0 / 20 | 58 / 58 / 0 / 0 | 139 / 138 / 0 / 14 | 0 / 0 / 0 / 14 | 79 / 79 / 0 / 0 | 178 / 178 / 0 / 14 | 0 / 0 / 0 / 14 | 0 / 0 / 0 / 26 | 60 / 60 / 0 / 0 |
| 2 | 20 / 20 / 0 / 20 | 57 / 57 / 0 / 0 | 140 / 140 / 0 / 8 | 0 / 0 / 0 / 7 | 79 / 79 / 0 / 0 | 147 / 147 / 0 / 13 | 0 / 0 / 0 / 13 | 0 / 0 / 0 / 25 | 60 / 60 / 0 / 0 |
| 3 | 20 / 20 / 0 / 20 | 60 / 60 / 0 / 0 | 134 / 134 / 0 / 12 | 0 / 0 / 0 / 11 | 80 / 80 / 0 / 0 | 242 / 242 / 0 / 9 | 0 / 0 / 0 / 9 | 0 / 0 / 0 / 24 | 60 / 60 / 0 / 0 |
| 4 | 20 / 20 / 0 / 20 | 59 / 59 / 0 / 0 | 139 / 139 / 0 / 7 | 0 / 0 / 0 / 4 | 80 / 80 / 0 / 0 | 308 / 308 / 0 / 4 | 0 / 0 / 0 / 4 | 0 / 0 / 0 / 23 | 60 / 60 / 0 / 0 |
| 5 | 20 / 20 / 0 / 20 | 58 / 58 / 0 / 0 | 130 / 130 / 0 / 10 | 0 / 0 / 0 / 12 | 79 / 79 / 0 / 0 | 165 / 165 / 0 / 12 | 0 / 0 / 0 / 12 | 0 / 0 / 0 / 22 | 60 / 60 / 0 / 0 |

## Matched ordered workload

[One Property at 1,000 updates/s](../../README.md#one-property-at-1000-updates-per-second)
uses the same single-instance configuration as the [previous latency
trials](../latency/README.md). These runs exercise the normal writer
without the Kubernetes lease check. The first set, labelled queued,
uses 26ef335. The reviewed74 rows use 4362078. The last74 rows cover
98497af after the delayed PATCH fixes. The target74 rows cover 8737d1e
after the shared target and registry fixes. The verified74 rows cover
7677a8a with the refusal timer fix. The result74 rows cover 7eb6d8b,
including the endpoint selected during the request. Each folder includes
the image ID, configuration, summary and samples. Keep each revision
separate. Every valid trial must pass both latency limits and the
backlog check. Pooled percentiles use nearest rank over individual
dispatch-to-first-matching-2xx intervals. CPU and mean working set
average trial means. Peak working set is the maximum sample.

| Configuration | By grace | Backlog checks | CPU % | Mean MiB | Peak MiB | p50 ms | p95 ms | p99 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| DataLink · 4,096 | 180,000/180,000 | 3/3 | 16.32 | 17.73 | 20.36 | 0.779 | 228.839 | 581.467 |
| Camel · 1,024 | 180,000/180,000 | 2/3 | 37.25 | 401.28 | 494.73 | 0.911 | 234.649 | 495.499 |
| Camel · 4,096 | 180,000/180,000 | 1/3 | 37.17 | 411.75 | 489.20 | 0.901 | 688.262 | 1013.013 |
| d6f6de6 | 300,000/300,000 | 3/5 | 15.51 | 19.16 | 21.94 | 0.736 | 35.134 | 153.070 |
| 26ef335 | 300,000/300,000 | 4/5 | 15.26 | 18.59 | 22.12 | 0.775 | 21.601 | 66.146 |
| 4362078 | 300,000/300,000 | 4/5 | 15.18 | 18.46 | 21.68 | 0.778 | 12.230 | 57.995 |
| 98497af | 300,000/300,000 | 4/5 | 15.48 | 18.51 | 21.89 | 0.764 | 12.963 | 49.636 |
| 8737d1e | 300,000/300,000 | 3/5 | 15.64 | 17.35 | 21.27 | 0.753 | 26.294 | 91.277 |
| 7677a8a | 300,000/300,000 | 4/5 | 15.45 | 18.19 | 21.66 | 0.740 | 84.623 | 338.687 |
| 7eb6d8b | 300,000/300,000 | 4/5 | 15.92 | 19.13 | 22.24 | 0.754 | 90.628 | 211.407 |

All 30 one-minute inputs were valid. Each build delivered all 300,000
values in order by grace without failed requests or restarts. On
7eb6d8b, nine confirmations used grace. The first three trials missed
both latency thresholds. Trial 1 also exceeded the backlog growth limit.
Trials 4 and 5 passed every check. Relative to d6f6de6, pooled p95 rose
55.494 ms and p99 rose 58.337 ms. Mean CPU rose 0.41 percentage points.
The no-regression criterion is unmet. The host was shared and the runs
varied, so this comparison cannot attribute the increase to a code change.
The first three rows above are the earlier three-trial controls from
[the ordered delivery comparison](../hot/README.md).

| Run | At 60 s | Grace | Later | Missing | Repeat | Inversions | Failed | First 10 s | Last 10 s | Growth | Peak | Drain ms | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [queued-1](queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 12.6 | +11.7 | 85 | 0.862 | fail (backlog growth) |
| [queued-2](queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 6.3 | 1 | -5.3 | 61 | 0.751 | pass |
| [queued-3](queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 3.9 | 3.8 | -0.1 | 83 | 0.946 | pass |
| [queued-4](queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 41.4 | 1 | -40.4 | 273 | 1.221 | fail (p99 latency) |
| [queued-5](queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.4 | 1 | -0.4 | 75 | 0.851 | pass |
| [reviewed74-queued-1](reviewed74-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 21.6 | +20.7 | 131 | 0.833 | fail (backlog growth) |
| [reviewed74-queued-2](reviewed74-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1 | 4.2 | +3.2 | 71 | 1.055 | pass |
| [reviewed74-queued-3](reviewed74-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1 | +0.1 | 81 | 0.884 | pass |
| [reviewed74-queued-4](reviewed74-queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 4.2 | 7.7 | +3.5 | 118 | 1.092 | pass |
| [reviewed74-queued-5](reviewed74-queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1.3 | +0.4 | 148 | 0.768 | pass |
| [last74-queued-1](last74-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 19.3 | +18.4 | 128 | 0.935 | fail (backlog growth) |
| [last74-queued-2](last74-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1 | +0.1 | 81 | 0.756 | pass |
| [last74-queued-3](last74-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1 | +0.1 | 56 | 1.000 | pass |
| [last74-queued-4](last74-queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 5.5 | 2.7 | -2.8 | 59 | 0.713 | pass |
| [last74-queued-5](last74-queued-5/summary.json) | 59993 | 7 | 0 | 0 | 0 | 0 | 0 | 1.3 | 1.6 | +0.3 | 55 | 4.019 | pass |
| [target74-queued-1](target74-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 3.5 | 5.2 | +1.7 | 69 | 0.996 | pass |
| [target74-queued-2](target74-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1.7 | +0.8 | 71 | 0.815 | pass |
| [target74-queued-3](target74-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 2.9 | 1 | -1.9 | 81 | 1.535 | pass |
| [target74-queued-4](target74-queued-4/summary.json) | 59958 | 42 | 0 | 0 | 0 | 0 | 0 | 16.3 | 27.7 | +11.4 | 149 | 28.512 | fail (backlog growth) |
| [target74-queued-5](target74-queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.1 | 32 | +30.9 | 250 | 1.099 | fail (backlog growth) |
| [verified74-queued-1](verified74-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 5.1 | 7.8 | +2.7 | 178 | 1.127 | fail (p95 latency) |
| [verified74-queued-2](verified74-queued-2/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1 | +0.1 | 264 | 0.857 | fail (p95 latency) |
| [verified74-queued-3](verified74-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 2.8 | 2.7 | -0.1 | 102 | 0.875 | pass |
| [verified74-queued-4](verified74-queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 3.9 | 1 | -2.9 | 133 | 0.893 | pass |
| [verified74-queued-5](verified74-queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1 | 181.5 | +180.5 | 417 | 1.638 | fail (backlog growth) |
| [result74-queued-1](result74-queued-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 7 | 25.6 | +18.6 | 149 | 0.797 | fail (backlog growth) |
| [result74-queued-2](result74-queued-2/summary.json) | 59995 | 5 | 0 | 0 | 0 | 0 | 0 | 11.9 | 1.9 | -10.0 | 455 | 2.656 | fail (p95 latency) |
| [result74-queued-3](result74-queued-3/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 0.9 | 1 | +0.1 | 221 | 1.246 | fail (p95 latency) |
| [result74-queued-4](result74-queued-4/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.1 | 1 | -0.1 | 232 | 1.162 | pass |
| [result74-queued-5](result74-queued-5/summary.json) | 59999 | 1 | 0 | 0 | 0 | 0 | 0 | 1.2 | 5.7 | +4.5 | 119 | 1.046 | pass |

The last five columns below are source replacements, sink replacements,
unchanged values, limiter delays and overflows. Queue and age are sampled
maxima. Peak above is the exact backlog at dispatch.

| Run | p50 / p95 / p99 ms | Max lag ms | CPU % | Mean MiB | Peak MiB | Queue | Age (s) | Source | Sink | Unchanged | Delayed | Overflow |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| queued-1 | 0.778 / 34.318 / 65.143 | 8.248 | 15.66 | 17.02 | 19.32 | 79 | 0.07888 | 0 | 0 | 0 | 0 | 0 |
| queued-2 | 0.786 / 5.961 / 33.590 | 9.206 | 15.44 | 19.49 | 21.53 | 34 | 0.03325 | 0 | 0 | 0 | 0 | 0 |
| queued-3 | 0.784 / 32.581 / 68.487 | 7.304 | 15.37 | 19.68 | 22.12 | 69 | 0.06855 | 0 | 0 | 0 | 0 | 0 |
| queued-4 | 0.768 / 31.494 / 247.117 | 6.124 | 15.34 | 19.65 | 21.95 | 250 | 0.24959 | 0 | 0 | 0 | 0 | 0 |
| queued-5 | 0.760 / 3.826 / 43.792 | 7.423 | 14.51 | 17.09 | 19.16 | 55 | 0.05461 | 0 | 0 | 0 | 0 | 0 |
| reviewed74-queued-1 | 0.793 / 38.532 / 101.842 | 6.017 | 15.19 | 17.52 | 19.78 | 121 | 0.12069 | 0 | 0 | 0 | 0 | 0 |
| reviewed74-queued-2 | 0.778 / 7.682 / 38.953 | 4.210 | 15.44 | 19.86 | 21.68 | 50 | 0.04924 | 0 | 0 | 0 | 0 | 0 |
| reviewed74-queued-3 | 0.783 / 15.212 / 50.025 | 4.581 | 15.47 | 19.42 | 21.19 | 68 | 0.06797 | 0 | 0 | 0 | 0 | 0 |
| reviewed74-queued-4 | 0.780 / 10.503 / 39.749 | 4.334 | 15.06 | 16.63 | 19.63 | 109 | 0.10811 | 0 | 0 | 0 | 0 | 0 |
| reviewed74-queued-5 | 0.756 / 3.140 / 45.765 | 20.431 | 14.76 | 18.90 | 21.12 | 112 | 0.08979 | 0 | 0 | 0 | 0 | 0 |
| last74-queued-1 | 0.776 / 38.087 / 104.212 | 6.667 | 15.71 | 18.51 | 21.57 | 111 | 0.11059 | 0 | 0 | 0 | 0 | 0 |
| last74-queued-2 | 0.767 / 10.367 / 47.566 | 7.138 | 15.38 | 18.33 | 21.57 | 63 | 0.06286 | 0 | 0 | 0 | 0 | 0 |
| last74-queued-3 | 0.746 / 6.290 / 34.502 | 6.033 | 15.13 | 19.28 | 21.89 | 48 | 0.04757 | 0 | 0 | 0 | 0 | 0 |
| last74-queued-4 | 0.762 / 16.796 / 44.782 | 10.162 | 15.54 | 16.89 | 19.65 | 45 | 0.04439 | 0 | 0 | 0 | 0 | 0 |
| last74-queued-5 | 0.766 / 6.003 / 32.342 | 6.731 | 15.63 | 19.53 | 21.78 | 45 | 0.04464 | 0 | 0 | 0 | 0 | 0 |
| target74-queued-1 | 0.782 / 19.786 / 48.930 | 7.785 | 15.98 | 17.66 | 20.32 | 62 | 0.06138 | 0 | 0 | 0 | 0 | 0 |
| target74-queued-2 | 0.777 / 14.182 / 41.190 | 5.345 | 15.73 | 17.06 | 20.63 | 53 | 0.05275 | 0 | 0 | 0 | 0 | 0 |
| target74-queued-3 | 0.715 / 10.304 / 42.207 | 10.128 | 15.33 | 18.92 | 21.27 | 54 | 0.05357 | 0 | 0 | 0 | 0 | 0 |
| target74-queued-4 | 0.749 / 56.609 / 136.650 | 10.184 | 15.98 | 17.08 | 19.70 | 138 | 0.13771 | 0 | 0 | 0 | 0 | 0 |
| target74-queued-5 | 0.737 / 46.913 / 175.496 | 10.827 | 15.21 | 16.02 | 19.20 | 206 | 0.20601 | 0 | 0 | 0 | 0 | 0 |
| verified74-queued-1 | 0.769 / 104.676 / 158.543 | 9.038 | 15.91 | 18.98 | 21.49 | 162 | 0.16108 | 0 | 0 | 0 | 0 | 0 |
| verified74-queued-2 | 0.735 / 145.171 / 238.256 | 9.539 | 15.67 | 19.20 | 21.66 | 241 | 0.24112 | 0 | 0 | 0 | 0 | 0 |
| verified74-queued-3 | 0.739 / 29.963 / 84.240 | 12.942 | 15.22 | 17.06 | 18.90 | 95 | 0.09437 | 0 | 0 | 0 | 0 | 0 |
| verified74-queued-4 | 0.717 / 7.747 / 65.100 | 9.640 | 14.53 | 16.24 | 19.02 | 63 | 0.06291 | 0 | 0 | 0 | 0 | 0 |
| verified74-queued-5 | 0.750 / 338.687 / 393.750 | 36.228 | 15.90 | 19.48 | 21.51 | 409 | 0.40878 | 0 | 0 | 0 | 0 | 0 |
| result74-queued-1 | 0.795 / 90.679 / 128.372 | 35.750 | 17.19 | 19.56 | 21.92 | 130 | 0.12930 | 0 | 0 | 0 | 0 | 0 |
| result74-queued-2 | 0.776 / 179.157 / 418.840 | 23.140 | 16.15 | 19.57 | 21.56 | 445 | 0.44441 | 0 | 0 | 0 | 0 | 0 |
| result74-queued-3 | 0.745 / 147.843 / 196.017 | 19.209 | 16.09 | 19.59 | 22.24 | 204 | 0.20081 | 0 | 0 | 0 | 0 | 0 |
| result74-queued-4 | 0.730 / 23.496 / 92.447 | 15.359 | 15.14 | 19.27 | 21.41 | 216 | 0.21693 | 0 | 0 | 0 | 0 | 0 |
| result74-queued-5 | 0.754 / 18.518 / 58.102 | 6.404 | 15.03 | 17.68 | 21.19 | 115 | 0.11475 | 0 | 0 | 0 | 0 | 0 |
