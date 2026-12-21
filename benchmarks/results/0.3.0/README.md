<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# DataLink 0.3.0 baseline

[Summary](summary.md) · [Workload, host and versions](run.json) · [DataLink configuration](datalink.yaml) · [Method](../../README.md)

From this directory, regenerate the summary using just Python 3.9 or later.

```sh
python3 ../../report.py . > /tmp/datalink-0.3.0.md
diff -u summary.md /tmp/datalink-0.3.0.md
```

The samples cover 2,790 inputs across 93 latency trials. MQTT rate
points use separate inputs. Read the input validity and late columns
alongside the number of successes. The baseline counted the first batch
collected after a one-second grace period. Scheduling and collection
overhead could extend that window. The raw rate totals lack individual
timestamps, so we cannot retrospectively enforce a nanosecond cutoff.
The current driver applies the cutoff to each recorded response.
In the baseline, the driver checked for unrelated values in the main
batch. It did not reject residual writes between trials or during
recovery. The new checks apply to future runs.

| Raw data | Contents |
| --- | --- |
| [samples.csv](samples.csv) | Per-reading send and first successful response times in Unix nanoseconds. |
| [points.csv](points.csv) | Per-trial input checks, matching counts, late and repeated writes, HTTP errors, final check and pending counts. Timing columns use ns. |
| [drain.csv](drain.csv) | Additional writes after incomplete observation windows and remaining gaps. |
| [devices.csv](devices.csv) | Per-protocol counts including duplicate polls and final checks. |
| [resources.csv](resources.csv) | Container clock and cumulative CPU in ns, working set in bytes. |
| [idle.csv](idle.csv) | Warm idle window boundaries in Unix ns. |
| [unavailable.csv](unavailable.csv) | Mapping counts that failed startup checks. |

Camel did not confirm the first canary at 1,000 mappings. Its memory
change in the report uses the measured range from one to 100. The
normalized number is sensitive to JVM startup and heap allocation.
It cannot tell you how much memory a 1,000-mapping deployment needs.
In the 1,000-mapping Node-RED run, all 772 values missing at the end
of the grace period arrived during the drain check. Direct PATCH
missed its input timing targets in both 1,000-mapping trials.

The recorded run used separate stacks for the explicit Node-RED
single-mapping run and the generated flow. We repeated the former
after detecting writes carried over from overloaded trials and local
connection errors in preliminary runs. Only the replacement run appears
in the main tables.

On December 21, 2026 we ran the tests on an Apple M4 Pro with Docker Desktop, Linux ARM64,
14 virtual CPUs and 23.4 GiB. Docker Engine was 29.10.1 and Compose
5.8.1. Other containers were active on this shared host. Camel ran
Temurin 25.0.5.1+2-LTS, image
`sha256:940950b426388d96ad38e881eb58a89c197960451b16f37c9d5492dbcabef54b`.
The upstream build uses moving JRE and Maven tags. npm can resolve
different transitive dependencies. Check the recorded runtime on each
rerun. All numbers are local observations with simulated devices and
no authentication or TLS.
