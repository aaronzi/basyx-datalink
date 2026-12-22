<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# One minute at 1,000 MQTT updates/s to one AAS Property

**Ordered DataLink confirmed every value in sequence in all five valid
trials.** It also used the least CPU and memory. Node-RED PATCH had the
lowest pooled p95 and p99. It confirmed every value, but some confirmations
arrived out of order in each trial. Camel preserved confirmation order and
missed 170 values in its first trial. All 15 final reads matched the last
input. A final read alone would have missed both problems.

## Results across five valid trials per mapper

| Mapper | By grace | Complete in order | Inversions | Final GET | Backlog | Concurrent | CPU % | Mean MiB | Peak MiB | p50 ms | p95 ms | p99 ms |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| DataLink ordered | 300,000/300,000 | 5/5 | 0 | 5/5 | 4/5 | 1 | 15.82 | 18.05 | 21.71 | 0.768 | 95.906 | 268.630 |
| Node-RED PATCH | 300,000/300,000 | 0/5 | 5,862 | 5/5 | 5/5 | 507 | 31.44 | 274.98 | 284.45 | 0.870 | 8.707 | 149.312 |
| AAS-Camel-DMP | 299,830/300,000 | 4/5 | 0 | 5/5 | 3/5 | 1 | 37.37 | 419.87 | 552.75 | 0.874 | 420.785 | 835.323 |

Complete in order counts trials where all 60,000 values had exactly
one successful confirmation in sequence by one second of grace, with
a correct final GET. No valid trial had a failed request, foreign
success, repeated success or restart. DataLink also recorded no queue
overflows or replacements. The backlog and latency tests are separate.

- **Inversions** count adjacent first confirmations whose sequence
  numbers decrease in the observer log. They measure response order.
  They do not establish database commit order or downstream event order.
- **Concurrent** is the largest number of overlapping write handlers in
  the observer, starting just before forwarding and ending when the handler
  returns. The Node-RED flow allowed overlap. These measurements cannot
  isolate its contribution to speed or order.
- **Backlog** counts trials where mean outstanding writes in the last
  ten seconds exceeded the first ten-second mean by at most ten.
- **CPU and memory** average the five trial means for the mapper alone.
  CPU is a percentage of one logical core. Memory is the Docker working
  set. Peak is the largest sample across the five trials.
- **Latency** pools actual dispatch to the first successful PATCH response
  matching the exact target and value. Nearest-rank percentiles include
  grace. Sample counts were 300,000 for DataLink and Node-RED and 299,830
  for Camel. Missing values have no latency sample.

Only one DataLink trial met both p95 below 50 ms and p99 below 100 ms.
One missed the backlog limit. The earlier [DataLink and Camel runs](../hot/README.md)
had different results on this shared host. These observations describe
the tested configurations. They cannot establish a sustained rate guarantee.

## Delivery by trial

Rows follow execution order. Each label gives the mapper, trial and
attempt. Grace and Later are additional distinct confirmations within
and after the extra second. Final is 1 for a matching GET. First and
last are means of one-second backlog samples. Peak backlog counts
unconfirmed values at dispatch. Drain starts at 60 seconds and is
undefined if any value is missing. The first unmet check comes from
the [runner](../../hot.py), which applies the latency goals only to
ordered DataLink. Assess delivery, backlog and latency individually
when comparing mappers.

| Trial | At 60 s | Grace | Later | Missing | Inversions | Final | Concurrent | First 10 s | Last 10 s | Growth | Peak backlog | Drain ms | First unmet |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [nodered-1-1](nodered-1-1/summary.json) | 59999 | 1 | 0 | 0 | 3988 | 1 | 507 | 0.9 | 6.6 | +5.7 | 507 | 0.989 | order |
| [queued-1-1](queued-1-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 6.7 | 1.3 | -5.4 | 352 | 1.140 | p95 latency |
| [camel-1-1](camel-1-1/summary.json) | 59827 | 3 | 0 | 170 | 0 | 1 | 1 | 609.2 | 171.8 | -437.4 | 1195 | — | delivery |
| [queued-2-1](queued-2-1/summary.json) | 59916 | 84 | 0 | 0 | 0 | 1 | 1 | 13.3 | 42.2 | +28.9 | 170 | 75.265 | backlog growth |
| [camel-2-1](camel-2-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 31.1 | 5.8 | -25.3 | 837 | 1.339 | — |
| [nodered-2-2](nodered-2-2/summary.json) | 59999 | 1 | 0 | 0 | 576 | 1 | 146 | 1.1 | 1 | -0.1 | 147 | 0.949 | order |
| [camel-3-1](camel-3-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 23.9 | 234 | +210.1 | 632 | 1.113 | backlog growth |
| [nodered-3-1](nodered-3-1/summary.json) | 59999 | 1 | 0 | 0 | 277 | 1 | 120 | 0.9 | 1 | +0.1 | 120 | 1.056 | order |
| [queued-3-1](queued-3-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 1.6 | 1.5 | -0.1 | 140 | 1.092 | p95 latency |
| [nodered-4-1](nodered-4-1/summary.json) | 59999 | 1 | 0 | 0 | 638 | 1 | 143 | 1 | 1 | +0.0 | 144 | 1.262 | order |
| [camel-4-1](camel-4-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 42.3 | 296.7 | +254.4 | 649 | 0.816 | backlog growth |
| [queued-4-1](queued-4-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 1 | 1 | +0.0 | 174 | 1.014 | p99 latency |
| [camel-5-1](camel-5-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 35.7 | 3 | -32.7 | 408 | 1.183 | — |
| [queued-5-1](queued-5-1/summary.json) | 59999 | 1 | 0 | 0 | 0 | 1 | 1 | 6.5 | 5.8 | -0.7 | 71 | 0.877 | — |
| [nodered-5-1](nodered-5-1/summary.json) | 59999 | 1 | 0 | 0 | 383 | 1 | 162 | 0.9 | 1 | +0.1 | 163 | 1.872 | order |

The [first attempt at Node-RED trial 2](nodered-2-1/summary.json)
had 69.266 ms maximum dispatch lag, above the 50 ms driver limit.
We kept it, excluded it from all aggregates and repeated it on a fresh
stack. No valid trial was discarded.

## Latency and resource use by trial

| Trial | p50 ms | p95 ms | p99 ms | Max lag ms | CPU % | Mean MiB | Peak MiB | Failed | Repeat | Foreign | Restarts |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| nodered-1-1 | 0.931 | 136.693 | 445.705 | 25.573 | 38.09 | 278.84 | 284.45 | 0 | 0 | 0 | 0 |
| queued-1-1 | 0.862 | 268.630 | 328.749 | 13.056 | 17.01 | 16.24 | 18.92 | 0 | 0 | 0 | 0 |
| camel-1-1 | 0.875 | 829.888 | 1151.277 | 10.016 | 36.85 | 431.80 | 511.72 | 0 | 0 | 0 | 0 |
| queued-2-1 | 0.811 | 103.644 | 147.850 | 14.600 | 16.30 | 19.41 | 21.71 | 0 | 0 | 0 | 0 |
| camel-2-1 | 0.962 | 651.665 | 809.966 | 15.150 | 38.79 | 397.97 | 489.70 | 0 | 0 | 0 | 0 |
| nodered-2-2 | 0.902 | 2.717 | 59.388 | 6.590 | 31.34 | 274.45 | 280.14 | 0 | 0 | 0 | 0 |
| camel-3-1 | 0.873 | 344.294 | 590.177 | 6.161 | 36.80 | 401.85 | 471.35 | 0 | 0 | 0 | 0 |
| nodered-3-1 | 0.880 | 1.854 | 10.681 | 8.124 | 29.79 | 271.37 | 276.72 | 0 | 0 | 0 | 0 |
| queued-3-1 | 0.746 | 51.203 | 125.320 | 5.402 | 15.40 | 19.25 | 21.47 | 0 | 0 | 0 | 0 |
| nodered-4-1 | 0.803 | 2.183 | 68.464 | 5.222 | 28.93 | 275.17 | 281.71 | 0 | 0 | 0 | 0 |
| camel-4-1 | 0.838 | 391.748 | 619.125 | 6.406 | 36.93 | 419.17 | 470.93 | 0 | 0 | 0 | 0 |
| queued-4-1 | 0.740 | 45.503 | 149.561 | 10.176 | 15.15 | 18.85 | 21.44 | 0 | 0 | 0 | 0 |
| camel-5-1 | 0.834 | 280.884 | 396.368 | 9.227 | 37.49 | 448.54 | 552.75 | 0 | 0 | 0 | 0 |
| queued-5-1 | 0.751 | 9.896 | 45.097 | 10.075 | 15.26 | 16.47 | 19.89 | 0 | 0 | 0 | 0 |
| nodered-5-1 | 0.861 | 1.991 | 33.273 | 10.248 | 29.07 | 275.06 | 281.69 | 0 | 0 | 0 | 0 |

## Reproduction and data

On December 22, 2026 we ran [the one-Property procedure](../../README.md#one-property-at-1000-updates-per-second)
on a shared Apple M4 Pro with Docker Desktop, one fresh stack at a time.
Each mapper had two CPUs and 2 GiB. Each run installed one mapping and
checked a warm-up write before dispatching 60,000 distinct 256 B MQTT
QoS 1 messages at 1 ms intervals. The backend was BaSyx Go 1.1.7 with
PostgreSQL 18. The observer counted simultaneous writes in all three modes.

- **DataLink** used the source at `b61bde68eede430f61e2eec576a91a1e26a00b72`.
  Its application code matches the merged `fbf3c2f`. The [queue](../../../results/7eb6d8b/queued/datalink-mqtt-1.yaml)
  held 4,096 updates including active work. The environment set the write limit to 10,000/s.
- **Node-RED 5.0.8** used the [explicit MQTT-to-PATCH flow](../../../shared/flows.py)
  with a persistent HTTP node. The same flow ran in the short sweep.
- **AAS-Camel-DMP** used `67d26f89aecb49f4680a5a35fadd1af8502724a7`,
  polling, a 1 GiB heap and the default 1,024 waiting evaluations.
  The runner checked the JVM options. The different capacity accounting
  and overflow policies limit conclusions about other configurations.

Run from the repository root at the recorded revision. Repeat only
invalid inputs. Inspect each summary even when the runner exits nonzero.

```sh
for sequence in "nodered queued camel" "queued camel nodered" \
                "camel nodered queued" "nodered camel queued" "camel queued nodered"
do
    for mode in $sequence
    do
        benchmarks/reliability/run.sh hot "$mode" 10000 || echo "Inspect $mode summary"
    done
done
```

Each trial directory includes `versions.txt` for the checkout, pinned
fixtures and source build, `build.txt` for Docker build identifiers,
`running.txt` for the measured container image and `jvm.txt` for Camel.
The last line of `versions.txt` always identifies the DataLink build,
even on control runs. Use `running.txt` for the measured mapper.

To reproduce a summary from this directory, replace the trial name below.
Restarts came from Docker inspection at the end of the run.

```sh
python3 -B - queued-1-1 <<'PYTHON'
import gzip, json, sys
from pathlib import Path

sys.path.insert(0, "../..")
from hot import summarize

trial = Path(sys.argv[1])
saved = json.loads((trial / "summary.json").read_text())
with gzip.open(trial / "events.jsonl.gz", "rt") as source:
    events = [json.loads(line) for line in source]
samples = [json.loads(line) for line in (trial / "resources.jsonl").read_text().splitlines()]
assert summarize(events, samples, saved["restarts"], saved["mode"]) == saved
PYTHON
```
