<!-- SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors -->
<!-- SPDX-License-Identifier: MIT -->

# Recovery on 7eb6d8b

The [reliability procedure](../../../reliability/README.md) used 1,000
mappings. The default smoke test capped writes at 50/s. All other runs
used 10,000/s. The runs share the [latest configuration](../latest/datalink.yaml)
or the [ordered configuration](../queued/datalink-mqtt-1000.yaml) with
eight slots per mapping. Each run records its mode in `queued` and
its write rate cap in `limit` in `summary.json`.

Each directory also contains the running image ID, build and fixture
revisions, driver events and raw resource and metric samples in CSV.
Hour-long CSV files are gzip-compressed.

## Hour-long runs

Each attempt used 3,600,000 updates on 1,000 mappings. The first
attempts exceeded the 50 ms maximum input lag. We repeated both modes
once on fresh stacks and retained all four runs. The arrows compare
ten-minute means at the beginning and end. CPU is a percentage of one
core. Growth compares mean working sets. Inspect growth over 10% or
rising backlog. Each run ended with 1,000 matching final values and
no restarts, overflows, failed attempts or duplicate successes.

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
queued values. These windows alone cannot establish a memory leak.

## Recovery and smoke tests

Recovery checks the final 1,000 values
within 60 seconds of restarting the service. It allows losses during
the outage. The outage gap counts unrecovered publications for repository
tests and disconnected slots for broker tests. The scheduled through failed
columns count the subsequent probe separately. Confirmed includes late
values in the one-second grace period. Missing excludes successes after
grace. Queue and overflow counts span the run. The default smoke test
checks convergence under coalescing.

| Run | Result | First unmet | Outage gap | Scheduled | Confirmed | Late | After grace | Missing | Repeat | Failed | Final | Recovery s | Peak queue | Overflow | Restarts |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| [smoke](smoke/summary.json) | pass | — | — | 10000 | 10000 | 1 | 0 | 0 | 0 | 0 | 1000 | — | 0 | 0 | 0 |
| [queued-smoke](queued-smoke/summary.json) | pass | — | — | 10000 | 10000 | 1 | 0 | 0 | 0 | 0 | 1000 | — | 5 | 0 | 0 |
| [default-smoke](default-smoke/summary.json) | pass | — | — | 10000 | 550 | 50 | 925 | 8525 | 0 | 0 | 1000 | — | 0 | 0 | 0 |
| [repository-latest-1](repository-latest-1/summary.json) | pass | — | 29000 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 11.71 | 0 | 0 | 0 |
| [repository-latest-2](repository-latest-2/summary.json) | pass | — | 29000 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 10.70 | 0 | 0 | 0 |
| [repository-latest-3](repository-latest-3/summary.json) | pass | — | 29000 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 11.69 | 0 | 0 | 0 |
| [repository-queued-1](repository-queued-1/summary.json) | pass | — | 21928 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 11.73 | 8000 | 22000 | 0 |
| [repository-queued-2](repository-queued-2/summary.json) | pass | — | 21927 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 11.69 | 8000 | 22000 | 0 |
| [repository-queued-3](repository-queued-3/summary.json) | pass | — | 21947 | 3000 | 3000 | 2 | 0 | 0 | 0 | 0 | 1000 | 11.68 | 8000 | 22000 | 0 |
| [mosquitto-latest-1](mosquitto-latest-1/summary.json) | pass | — | 30000 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 9.57 | 0 | 0 | 0 |
| [mosquitto-latest-2](mosquitto-latest-2/summary.json) | pass | — | 30000 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 9.59 | 0 | 0 | 0 |
| [mosquitto-latest-3](mosquitto-latest-3/summary.json) | fail | final values | 30000 | 3000 | 0 | 0 | 0 | 3000 | 0 | 0 | 0 | 60.31 | 0 | 0 | 0 |
| [mosquitto-queued-1](mosquitto-queued-1/summary.json) | fail | final values | 30000 | 3000 | 0 | 0 | 0 | 3000 | 0 | 0 | 0 | 60.46 | 0 | 0 | 0 |
| [mosquitto-queued-2](mosquitto-queued-2/summary.json) | fail | final values | 30000 | 3000 | 0 | 0 | 0 | 3000 | 0 | 0 | 0 | 60.40 | 0 | 0 | 0 |
| [mosquitto-queued-3](mosquitto-queued-3/summary.json) | pass | — | 30000 | 3000 | 1110 | 1 | 0 | 1890 | 0 | 0 | 1000 | 9.58 | 3 | 0 | 0 |
| [hour-latest](hour-latest/summary.json) | inconclusive | driver | — | 3600000 | 3595000 | 1 | 0 | 5000 | 0 | 0 | 1000 | — | 0 | 0 | 0 |
| [hour-queued](hour-queued/summary.json) | inconclusive | driver | — | 3600000 | 3600000 | 1 | 0 | 0 | 0 | 0 | 1000 | — | 1459 | 0 | 0 |
| [hour-latest-2](hour-latest-2/summary.json) | inconclusive | driver | — | 3600000 | 3597000 | 1 | 0 | 3000 | 0 | 0 | 1000 | — | 0 | 0 | 0 |
| [hour-queued-2](hour-queued-2/summary.json) | inconclusive | driver | — | 3600000 | 3600000 | 1 | 0 | 0 | 0 | 0 | 1000 | — | 3206 | 0 | 0 |

## Loaded handoff

The [five handoffs and raw requests](../../../reliability/results/handoff/README.md)
use the same 7eb6d8b build and Docker image as the two short sweeps.
The reliability runner builds a fresh image for each separate Compose
invocation and checks the running ID recorded in its directory.
