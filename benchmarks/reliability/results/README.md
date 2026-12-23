<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Delivery and recovery on BaSyx Go

On 21 December 2026 the fresh values reached every Property after every
repository interruption. After a broker interruption, only **two of six**
runs converged within 60 seconds. In the separate replica test all three
handoffs met the takeover deadlines but repeated successful writes.

## Setup

See [how to run the tests](../README.md). Each MQTT run used a fresh
Compose project on a shared arm64 Docker Desktop host. DataLink had
two CPUs and 2 GiB. The driver staggered 1,000 mappings at 1 Hz each
with 256-byte messages. The repository used BaSyx Go 1.1.7 and
PostgreSQL 18. The driver fixture was
[fc1cc5c](https://github.com/eclipse-basyx/basyx-datalink/tree/fc1cc5c1995cc4488932c9e7f5ba5df31c7bd2da/benchmarks).
The limit was 10,000/s except for the default overload check at 50/s.
Queued mappings admitted eight updates each, including work in progress.

The mapper was built from ab85f29 except for `smoke` (18658c9 with the
test harness under development), `queued-smoke`, `default-smoke` and
`repository-queued-1` (3a5dddd). Each run links to its summary. The
adjacent `versions.txt` records the checkout, arguments, dependencies
and mapper image ID on its last line. The runner copies the fixture's
`datalink.yaml` and inserts the queue entries in [control.py](../control.py)
for queued runs.

In each directory `events.jsonl` contains the driver and observer results.
For compactness the resource and Prometheus samples are in `resources.csv`
and `metrics.csv` with the constant `kind` field omitted. The original
`smoke` keeps those records in `resources.jsonl` and `events.jsonl`.
Times are Unix nanoseconds, CPU is cumulative nanoseconds, working set
is bytes and ages are seconds.

## Ten seconds and one hour

Confirmed counts distinct successful writes through the one-second grace
period. Late is the subset confirmed during grace. After grace counts
additional values confirmed by the end of observation. Missing counts
the remainder. Failed requests and repeated successes count attempts.
Final counts Properties with the expected last value out of 1,000.

| Run | Mode | Limit/s | Sent | Confirmed | Late | After grace | Missing | Failed | Repeat | Final | Restarts | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [default-smoke](default-smoke/summary.json) | latest | 50 | 10000 | 551 | 50 | 925 | 8524 | 0 | 0 | 1000 | 0 | pass |
| [smoke](smoke/summary.json) | latest | 10000 | 10000 | 6000 | 638 | 0 | 4000 | 0 | 0 | 1000 | 0 | fail (delivery) |
| [queued-smoke](queued-smoke/summary.json) | queued | 10000 | 10000 | 10000 | 1 | 0 | 0 | 0 | 0 | 1000 | 0 | pass |
| [hour-latest](hour-latest/summary.json) | latest | 10000 | 3600000 | 3586480 | 1 | 0 | 13520 | 0 | 0 | 1000 | 0 | inconclusive (driver) |

The three smoke runs passed the input checks. The default run tests
convergence under overload, with no minimum delivery percentage. The
queued smoke peaked at 80 admitted updates with no overflows. A single
smoke run per configuration cannot establish a capacity difference.

The hour confirmed 99.6244% by grace. The target was 99.9%.
The result is **inconclusive**. Maximum send lag was 57.84 ms against
a 50 ms limit. The driver sent every value and received them all on
its reference subscription. There were 489 dispatches and 22 reference
delays above 20 ms. Exclude this hour from capacity claims.

| Window after warm-up | CPU (cores) | Working set (MiB) | Pending writes | Oldest write (s) | Queue count | Oldest queued (s) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| First 10 minutes | 0.1813 | 107.19 | 58.66 | 0.05883 | 0.00 | 0.00000 |
| Last 10 minutes | 0.1598 | 184.61 | 19.66 | 0.01833 | 0.00 | 0.00000 |

Mean working set changed by +72.22%.
This exceeds the 10% investigation threshold. Mean pending writes and
oldest pending age fell. A working set increase alone cannot establish
a memory leak. See the [resource samples](hour-latest/resources.csv)
and [backlog samples](hour-latest/metrics.csv). Later [runs over eight
hours](memory/README.md) explain the growth.

For context, [the 0.3.0 measurements](https://github.com/eclipse-basyx/basyx-datalink/blob/5adcdea0aef4b5e953fb5de017b41661213c2ded/benchmarks/results/0.3.0/summary.md)
confirmed 4,000/4,000 twice at the higher limit with 35 total in grace,
about 141 MiB and 0.18 CPU cores. The [baseline driver](https://github.com/eclipse-basyx/basyx-datalink/blob/5adcdea0aef4b5e953fb5de017b41661213c2ded/benchmarks/results/0.3.0/README.md)
collected a batch after grace. These runs apply the cutoff to each response.
The four-second baseline gives no measure of hour-long growth or recovery.

## Repository offline for 30 seconds

All 30,000 publishes passed the input checks in each trial. The publisher
and service restart schedule their work independently, so the
last few sends can follow the restore signal. The first two columns count
only values sent before that signal. All were missing at restore. The next
two columns cover the entire 30,000, including the last sends. Each outage
trial recorded 5,000 failed attempts. No fresh sequence had a failed
request, a repeat or a gap. Each converged to 1,000 correct values with
zero DataLink restarts.

| Trial | At restore | Still missing | Recovered of 30k | Missing of 30k | Peak queue | Overflow | Fresh of 3k | Fresh late | Recovery (s) | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [repository-latest-1](repository-latest-1/summary.json) | 29907 | 29000 | 1000 | 29000 | 0 | 0 | 3000 | 1 | 11.75 | pass |
| [repository-latest-2](repository-latest-2/summary.json) | 29943 | 29000 | 1000 | 29000 | 0 | 0 | 3000 | 1 | 11.72 | pass |
| [repository-latest-3](repository-latest-3/summary.json) | 30000 | 29000 | 1000 | 29000 | 0 | 0 | 3000 | 1 | 10.65 | pass |
| [repository-queued-1](repository-queued-1/summary.json) | — | — | 8000 | 22000 | 8000 | 22000 | 3000 | 1 | 11.02 | pass |
| [repository-queued-2](repository-queued-2/summary.json) | 29938 | 21938 | 8000 | 22000 | 8000 | 22000 | 3000 | 128 | 14.84 | pass |
| [repository-queued-3](repository-queued-3/summary.json) | 29931 | 21931 | 8000 | 22000 | 8000 | 22000 | 3000 | 1 | 13.73 | pass |
| [repository-queued-4](repository-queued-4/summary.json) | 29928 | 21928 | 8000 | 22000 | 8000 | 22000 | 3000 | 5 | 13.76 | pass |

The earlier queued trial 1 counts the entire batch and lacks the cutoff
at restore. Trials 2–4 repeat the measurement with that cutoff. All queued
runs reached the aggregate bound of 8,000 and counted the other 22,000 as
overflows. Latest delivery retained the last value on each Property.

## Broker offline for 30 seconds

The publisher was disconnected for all 30,000 scheduled slots in each
trial. It did not enqueue messages for replay. After restart the reference
subscription received every fresh message in all six trials. The driver
sent three rounds to each Property and checked the final values within
60 seconds of the restore signal. The first unmet check in each failure
was the final values. Elapsed time includes the last read. A timeout does
not establish when the mapper resubscribed or what a later send would do.

| Trial | Fresh of 3k | Late | Missing | Peak queue | Final | Elapsed (s) | Result |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [mosquitto-latest-1](mosquitto-latest-1/summary.json) | 836 | 1 | 2164 | 0 | 836 | 60.00 | fail (final values) |
| [mosquitto-latest-2](mosquitto-latest-2/summary.json) | 0 | 0 | 3000 | 0 | 0 | 60.25 | fail (final values) |
| [mosquitto-latest-3](mosquitto-latest-3/summary.json) | 3000 | 37 | 0 | 0 | 1000 | 10.43 | pass |
| [mosquitto-queued-1](mosquitto-queued-1/summary.json) | 3000 | 1 | 0 | 48 | 1000 | 9.56 | pass |
| [mosquitto-queued-2](mosquitto-queued-2/summary.json) | 0 | 0 | 3000 | 0 | 0 | 60.55 | fail (final values) |
| [mosquitto-queued-3](mosquitto-queued-3/summary.json) | 0 | 0 | 3000 | 0 | 0 | 60.33 | fail (final values) |

There were no DataLink restarts, overflows, failed requests, repeated
successes or additional confirmations after grace in the fresh sequences.

## Loaded replica handoff

The [test log excerpts](handoff.txt) cover three runs of ab85f29 with the
kind integration fixture (BaSyx Go 1.1.6 and PostgreSQL 18). The node
resolved `host.docker.internal` for `DATALINK_TEST_HOST_IP`. An earlier
setup using the Docker gateway failed before discovery on Docker Desktop.
The test changed 20 inputs at two rounds per second during each stop and
freeze. All 20 outputs converged within 20 seconds for stop and 45 seconds
for freeze. Device commands arrived once. Each run failed the duplicate
check. All observed output PATCHes returned 2xx.

| Trial | Stop to new owner (s) | Freeze to new owner (s) | Successful PATCHes | Repeated successes |
| --- | ---: | ---: | ---: | ---: |
| 1 | 7.267 | 24.895 | 537 | 1 |
| 2 | 7.266 | 20.376 | 524 | 2 |
| 3 | 7.279 | 20.839 | 516 | 11 |

All 14 repeats were a second success for value `b` on an affected
Property. To reproduce, scale down to one owner, hold the inputs at
`b` and scale back up to two. No continuing feedback loop appeared.
Earlier checks counted repeated attempts only. They also failed in
each run, with 5, 4 and 3 repeats in the first set and 10, 15 and 8
when the owner deadline check was added.
