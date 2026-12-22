<!-- SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors -->
<!-- SPDX-License-Identifier: MIT -->

# Recovery on 685cdc7

The [reliability procedure](../../../reliability/README.md) used 1,000
mappings. The default smoke test capped writes at 50/s. All other runs
used 10,000/s. Ordered runs used eight slots per mapping. Each directory
contains the running image ID, build and fixture revisions, configuration,
summary, driver events and raw resource and metric samples in CSV. Hour-long CSV files are gzip-compressed.

The hour with latest delivery was **fail**. Input validity was
`true`. The observer confirmed
3,588,741 of 3,600,000 values by grace
against a 99.9% target. The working set changed by
+29.4% between ten-minute means.

| Window | CPU % of one core | Working set MiB | Pending writes | Oldest write ms |
| --- | ---: | ---: | ---: | ---: |
| First | 17.36 | 147.79 | 31.18 | 29.925 |
| Last | 15.80 | 191.18 | 10.97 | 8.958 |

Repository recovery passed 6/6 times and broker recovery
passed 4/6 times. Recovery checks the final 1,000 values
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
| [queued-smoke](queued-smoke/summary.json) | pass | — | — | 10000 | 10000 | 127 | 0 | 0 | 0 | 0 | 1000 | — | 425 | 0 | 0 |
| [default-smoke](default-smoke/summary.json) | pass | — | — | 10000 | 551 | 50 | 925 | 8524 | 0 | 0 | 1000 | — | 0 | 0 | 0 |
| [repository-latest-1](repository-latest-1/summary.json) | pass | — | 29000 | 3000 | 3000 | 4 | 0 | 0 | 0 | 0 | 1000 | 11.84 | 0 | 0 | 0 |
| [repository-latest-2](repository-latest-2/summary.json) | pass | — | 29000 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 13.81 | 0 | 0 | 0 |
| [repository-latest-3](repository-latest-3/summary.json) | pass | — | 29000 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 13.95 | 0 | 0 | 0 |
| [repository-queued-1](repository-queued-1/summary.json) | pass | — | 21921 | 3000 | 3000 | 101 | 0 | 0 | 0 | 0 | 1000 | 12.75 | 8000 | 22000 | 0 |
| [repository-queued-2](repository-queued-2/summary.json) | pass | — | 21972 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 13.78 | 8000 | 22000 | 0 |
| [repository-queued-3](repository-queued-3/summary.json) | pass | — | 21954 | 3000 | 3000 | 1 | 0 | 0 | 0 | 0 | 1000 | 14.80 | 8000 | 22000 | 0 |
| [mosquitto-latest-1](mosquitto-latest-1/summary.json) | fail | final values | 30000 | 3000 | 741 | 15 | 0 | 2259 | 0 | 0 | 741 | 60.19 | 0 | 0 | 0 |
| [mosquitto-latest-2](mosquitto-latest-2/summary.json) | fail | final values | 30000 | 3000 | 0 | 0 | 0 | 3000 | 0 | 0 | 0 | 60.67 | 0 | 0 | 0 |
| [mosquitto-latest-3](mosquitto-latest-3/summary.json) | pass | — | 30000 | 3000 | 2694 | 440 | 306 | 0 | 0 | 0 | 1000 | 12.55 | 0 | 0 | 0 |
| [mosquitto-queued-1](mosquitto-queued-1/summary.json) | pass | — | 30000 | 3000 | 2595 | 1 | 0 | 405 | 0 | 0 | 1000 | 10.45 | 4 | 0 | 0 |
| [mosquitto-queued-2](mosquitto-queued-2/summary.json) | pass | — | 30000 | 3000 | 2207 | 1 | 0 | 793 | 0 | 0 | 1000 | 10.52 | 7 | 0 | 0 |
| [mosquitto-queued-3](mosquitto-queued-3/summary.json) | pass | — | 30000 | 3000 | 3000 | 84 | 0 | 0 | 0 | 0 | 1000 | 10.51 | 23 | 0 | 0 |
| [hour-latest](hour-latest/summary.json) | fail | delivery | — | 3600000 | 3588741 | 1 | 0 | 11259 | 0 | 0 | 1000 | — | 0 | 0 | 0 |

## Loaded handoff

The [test log](handoff.txt) includes the Docker image ID, observed pod
digest and results for each fresh namespace. The imported image revision
label matched the tested commit.

The new owner arrived within the 20 s stop and 45 s freeze budgets each
time. All three trials failed the duplicate check. Each repeat was
another accepted PATCH for the held value `b`.

| Run | Stop s | Freeze s | Attempts | 2xx | Repeated 2xx |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 | 7.270 | 24.341 | 528 | 528 | 8 |
| 2 | 7.281 | 21.282 | 570 | 570 | 10 |
| 3 | 7.222 | 21.283 | 521 | 521 | 6 |
