<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Writing device values to BaSyx Go

## Mapper comparison

The [one-minute trials](reliability/results/mappers/README.md) used
`b61bde6` with the merged DataLink application. The [short sweeps](results/7eb6d8b/README.md)
used `7eb6d8b` before merge. Both ran on a shared Apple M4 Pro with
Docker Desktop, BaSyx Go 1.1.7 and PostgreSQL 18. Each mapper had two
CPUs and 2 GiB. The [0.3.0 release baseline](results/0.3.0/README.md)
used an earlier response cutoff procedure. Its results stay separate.

### Ordered delivery and resource use

Five valid one-minute trials per mapper sent 1,000 MQTT updates/s to
one Property. The [README resource chart](../README.md#device-benchmarks)
shows mean use over those trials. The table counts confirmations during
each minute separately from the additional second of grace. Inversions
count decreases in sequence number between adjacent first confirmations.

| Mapper | During load | In grace | Missing | Inversions | Mean CPU % | Mean MiB | Peak MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| DataLink ordered | 299,912 | 88 | 0 | 0 | 15.82 | 18.05 | 21.71 |
| Node-RED PATCH | 299,995 | 5 | 0 | 5,862 | 31.44 | 274.98 | 284.45 |
| AAS-Camel-DMP | 299,823 | 7 | 170 | 0 | 37.37 | 419.87 | 552.75 |

The [DataLink writer](../internal/writer/writer.go) waits for the PATCH
response before sending the next write. The [Node-RED flow](shared/flows.py)
lets HTTP requests overlap. The observer saw up to 507 concurrent writes
for Node-RED and one for DataLink and Camel. Node-RED had the lowest pooled
p95 and p99. Its final GET matched every time despite the inversions.
Response order alone cannot establish database commit order.

The direct PATCH control in the short sweep skips MQTT and mapping.
Its [driver](benchmark.py) uses up to 24 persistent connections. The
[serial control](reliability/results/hot/README.md) waits for each response
and missed the input timing limit in all three trials.

### Choose a delivery mode

- **Latest** keeps the newest pending value per sink. The default cap is
  50 AAS writes/s across all servers per replica. Raising the cap alone
  still allows intermediate values to be replaced.
- **Ordered** queues updates for selected mappings. The [one-Property
  configuration](results/7eb6d8b/queued/datalink-mqtt-1.yaml) used 4,096
  slots including active work. Multiple mappings used eight slots each.
  A full queue drops the incoming update. See [queue keys, retries and
  overflow](../docs/design.md#ordered-delivery-to-aas-properties).

Both modes ran at 50 and 10,000 writes/s. In the raw files `datalink`
and `tuned` identify those limits. The directory identifies the mode.
[Latest and controls](results/7eb6d8b/latest/summary.md) and
[ordered](results/7eb6d8b/queued/summary.md) include all trials.

### Four seconds at 1,000 updates/s

Each row covers one valid four-second trial of 256 B messages.
Confirmed includes the late
responses in one second of grace. Writes/s excludes grace. CPU is a
percentage of one logical core. Memory is the Docker working set of
the mapper alone. Peak is the largest sample.

| Mapper | Confirmed | Late | Writes/s | Mean CPU % | p95 CPU % | Mean MiB | Peak MiB |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| DataLink ordered · 10,000/s | 4,000/4,000 | 1 | 999.75 | 13.14 | 15.14 | 16.01 | 16.71 |
| DataLink latest · 10,000/s | 3,924/4,000 | 0 | 981.00 | 14.11 | 18.90 | 13.53 | 14.09 |
| Node-RED PATCH | 4,000/4,000 | 0 | 1,000 | 35.57 | 93.12 | 212.73 | 221.72 |
| AAS-Camel-DMP | 4,000/4,000 | 0 | 1,000 | 66.51 | 106.34 | 460.65 | 471.25 |

The adaptive sweep stopped earlier for the 50/s configurations and the
RWTH flow. Direct PATCH bypasses the mapper. The short trials count
distinct values without checking order. See [earlier one-minute ordered trials
and Camel controls](results/comparison.md#one-minute-of-ordered-delivery)
for ordering, backlog, pooled p95 and p99. Five subsequent trials on
`7eb6d8b` confirmed all 300,000 values in order by grace. Pooled p95
was 90.63 ms and p99 was 211.41 ms. Two of five trials met both
per-trial goals of p95 below 50 ms and p99 below 100 ms.

### Latency and burst rates

Latency is median / p95 in milliseconds at ten updates/s, with 90
observations per payload. Separate four-second bursts used 256 B.
**All** is the highest tested rate where every valid trial confirmed
every value by grace. **First gap** is the lowest rate with a miss.
**Flat** requires at least 99.9% delivery with no increase in pending
count from midpoint to end. **Peak** is the highest four-second average
of distinct confirmations before grace across valid inputs. Rates are
updates per second.

| Path | 256 B (ms) | 16 KiB (ms) | All | First gap | Flat | Peak |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| DataLink latest · 50/s | 4.90 / 9.55 | 6.34 / 11.31 | 50 | 56 | 50 | 50.25 |
| DataLink latest · 10,000/s | 6.94 / 11.02 | 6.10 / 11.83 | 300 | 400 | 300 | 1,346.75 |
| DataLink ordered · 50/s | 5.02 / 9.09 | 8.20 / 11.59 | 62 | 68 | 50 | 50.25 |
| DataLink ordered · 10,000/s | 6.43 / 9.46 | 6.35 / 11.25 | 2,000 | 2,500 | 500 | 1,624 |
| Node-RED PATCH | 5.67 / 10.77 | 8.54 / 13.73 | 2,000 | 2,500 | 1,000 | 1,985.50 |
| AAS-Camel-DMP | 7.89 / 14.16 | 7.20 / 14.02 | 1,500 | 2,000 | 1,000 | 1,450.75 |
| Node-RED RWTH | 39.39 / 325.45 | 39.60 / 346.55 | 400 | 450 | 400 | 457 |
| Direct PATCH | 2.47 / 7.29 | 3.42 / 9.48 | 1,500 | — | 1,500 | 1,500 |

The [README speed chart](../README.md#device-benchmarks) uses the 256 B
p95 and Peak columns. Ordered DataLink peaked at 2,500 inputs/s, with
8,385 of 10,000 values confirmed by grace and a mismatched final GET.
Node-RED PATCH peaked at 2,000 inputs/s and Camel at 1,500/s. Both
confirmed every value by grace in their peak trials. On a repeat at
2,000/s, Node-RED confirmed all 8,000 values but the final GET differed
from the last input. A complete count alone cannot show ordering.

At 2,000/s, ordered DataLink needed grace for 1,529 and 1,536 of 8,000
values. At 1,000/s the pending count went from zero to one, enough to
miss the flat criterion. Direct PATCH had no gap in valid trials and
four trials with invalid input. These bursts cannot establish sustained
capacity.

### 1,000 Properties at one update/s each

Across two valid four-second trials, DataLink at 10,000/s confirmed
8,000/8,000 values in both modes. Node-RED PATCH confirmed 1,520/4,000
and 4,000/4,000. Camel did not pass the startup check at this scale.
The RWTH flow ran only at one mapping. See [mapping counts and idle
memory](results/comparison.md#mapping-scale), [simulated device
latencies](results/comparison.md#simulated-devices) and [hour-long
runs, outages and replica handoffs](results/comparison.md#sustained-load-and-recovery).

## Repeat the run

The commands below use the pinned 0.3.0 image. To measure a development
build, follow the [comparison procedure](results/fixture/README.md).
Use the [reliability suite](reliability/README.md) for sustained delivery
and recovery.

Use Git, a POSIX shell, Python 3.9 or later and a local Linux Docker
Engine with Compose. The host samples Docker API v1.45 through the Unix
socket in `DOCKER_HOST` or the current Docker context. Docker Desktop
also works with Linux containers. Allow at least 2 GiB for a mapper in
addition to the repository, database, broker, driver and build tools.

```sh
cd benchmarks
./run.sh quick
./run.sh full
python3 -m unittest
python3 report.py results/0.3.0
```

Each run prints the path of a new temporary directory. It contains the
CSV files, `host.txt`, the generated summary and the pinned evaluation
checkout. Keep this directory to audit the run. The runner uses a new
Compose project without published ports. It removes its containers and
volumes on exit. The quick run checks connectivity, two mapping counts
and both message sizes. Only the full run searches for rate limits.
Use `python3 report.py PATH` to rebuild the tables from either directory.

## What's in each path

| Label | Input and writer |
| --- | --- |
| patch | The driver sends the extracted value directly to the repository over up to 24 persistent HTTP connections. |
| datalink | DataLink 0.3.0 with the default limit of 50 AAS writes/s per replica. |
| tuned | The same DataLink image with `aas.writes.maxPerSecond` set to 10,000. |
| camel | [AAS-Camel-DMP](https://github.com/AAU-AASPIRE/aas-camel-dmp/tree/67d26f89aecb49f4680a5a35fadd1af8502724a7) with a specified AIMC and polling for model changes. |
| nodered | Node-RED 5.0.8 with [explicit flows](shared/flows.py), one input per mapping and a shared HTTP PATCH node. |
| rwth | Node-RED with the [RWTH generator](https://github.com/AAU-AASPIRE/aas-camel-dmp/tree/67d26f89aecb49f4680a5a35fadd1af8502724a7/evaluation/testbed/nodered-dmp-generator) for one MQTT mapping. The flow reads the Property with GET and replaces it with PUT. |

[Compose](compose.yaml) limits each mapper to two CPUs and 2 GiB. One
mapper runs at a time. Each mapping count gets a fresh database. The
systems run in the table order. Single-mapping Node-RED flows use
separate stacks. Startup, model installation and flow generation precede measurement.

[The model builder](model.py) starts from Aalborg University's
`aas-property` fixture. It maps the JSON member `value` to a string
Property. Both identifiers already agree, so the mapping needs no Lua
identity transformation. The default Go submodel read omits the Blob
contents. For RWTH we use Aalborg's AIMC 1.0 conversion and JavaScript
extraction, and strip base64 padding from the generated submodel URL.
The explicit Node-RED flows let us compare a PATCH writer across
mapping counts and exercise additional device protocols.

## How writes are counted

The [observer](shared/main.go) forwards repository traffic to BaSyx Go.
It records the request path and value, repository status and completion
time for each PATCH or PUT. All paths include this proxy. The driver
and observer use the same Docker host clock. A successful response
means the repository accepted the request. This does not measure
downstream event delivery or persistence after a crash.

The driver checks the target and the entire string including sequence,
timestamp and padding. It counts only the first 2xx for each pair.
Further successes, HTTP failures and values outside the trial get
separate counters. An initial write and GET must agree before the run.
For many mappings, this check covers the first and last. The driver
allows 360 attempts at half-second intervals per canary.
A failed scaling check has no delivery or idle result. The final GET
checks the last scheduled target. Concurrent writes can finish out of
order even when all values arrived.

## MQTT latency, rate and mapping count

The driver publishes QoS 1 messages to Mosquitto with TCP_NODELAY.
It subscribes to the same topics to check the input separately. For
each scheduled message it records dispatch lag, checks the publish
acknowledgement and looks up the exact topic and payload on the return
path. The direct control measures dispatch when a worker starts PATCH.
A slow driver, publisher or return path can limit the test.

* Latency runs use one mapping at ten updates/s. Each of three trials
  lasts three seconds per size, 256 B and 16 KiB including JSON. Timing
  starts just before encoding the publication or making the direct
  request. The tables pool matched samples and show each trial median.
  Percentiles use the nearest rank. Missing responses have blank times.
* The [rate sweep](throughput/sweep.py) schedules 256 B messages against
  absolute deadlines for four seconds per rate. It tries 10, 50, 100,
  500, 1,000 and 5,000/s. It stops increasing after an invalid input or
  delivery below 90%. It bisects the interval up to three times around
  the first gap or input limit and repeats the endpoints below 5,000/s.
  Node-RED gets a 65-second pause before the next point would take the
  count above 28,000 HTTP calls since the last pause. This allows local
  TCP ports to become available again. A generated-flow update uses two
  HTTP calls. A PATCH update uses one.
* The scaling test runs twice for four seconds with 1, 10, 100 and
  1,000 topics and matching Properties. The inputs are evenly staggered
  so each mapping receives one update/s. The single mapping sets the
  memory baseline. The generated flow runs only at one mapping.

An input trial is invalid if any publish or direct request fails, the
reference client disconnects or misses a message, the p99 dispatch lag
or MQTT round trip exceeds 20 ms, or the maximum dispatch lag or last
reference overrun exceeds 50 ms. The raw rows include these trials.
Only valid inputs contribute to the rate bounds. Latency uses actual
dispatch times including trials with scheduling jitter. Reference receipt
alone cannot prove that a mapper received a particular publication.

The delivery count includes responses observed through a one-second
grace period. Late counts are the subset after the scheduled end.
The driver checks the observer timestamps. The [0.3.0 baseline](results/0.3.0/README.md)
used collection time and a less strict check between trials.
[Drain checks](scalability/drain.py) continue after incomplete trials
until a one-second check sees no further writes. For the direct and
Node-RED paths the driver also waits for a response for every input.
It aborts on a drain timeout or a value from a previous MQTT trial.
These additional
successes stay separate. A missing value is one we could not confirm
within this observation period. By default, DataLink keeps one pending value per
sink and can replace it before sending. A higher write limit still
allows this coalescing. See [the writer design](../docs/design.md).

The report gives the highest rate with all distinct values in any
valid trial and across all valid trials at that rate. The stricter
backlog check requires at least 99.9% delivery and no increase in
unconfirmed dispatches from midpoint to end in each valid trial.
These two snapshots are a short-run proxy for backlog. Peak confirmed/s
uses only distinct successes during the scheduled load, divided by its
duration. A gap at a lower rate can coexist with a clean higher trial.
Use the trial rows to judge variability. A tested bound cannot predict
sustained capacity.

## Other bindings

The [device driver](latency/devices.py) changes one numeric value per
protocol in a fixed sequence, then waits 237 ms. Each trial has 30
changes per protocol and runs three times. The clock starts before
the command to the simulator, so it includes setup of the new source
value, sampling delay and the repository write. The target is a double
Property. Each simulator must pass a canary before timing begins.

* DataLink, Camel and Node-RED read HTTP, Modbus TCP, OPC UA and SNMP
  together. The requested polling interval is 100 ms. Clients can use
  subscriptions or their own sampling intervals. OPC UA uses asyncua.
* DataLink also reads MTConnect, IO-Link, Siemens S7, EtherNet/IP,
  BACnet/IP, CAN via socketcand and Sparkplug B together. These tests
  use [software devices](shared/devices.go) and named DDATA metrics.

Repeated polls can write the same value again. A poll can also miss a
change before the mapper has a value to write. These are latency and
sampling tests. The MQTT rate bounds do not apply to them.

## Resource accounting and raw data

The [sampler](resources/sample.py) reads Docker counters about every
200 ms. Each row covers the mapper container alone. For direct PATCH
the row covers BaSyx Go alone. PostgreSQL, the broker, simulator,
proxy and load driver are outside both figures. The warm idle window
is two seconds after the canary and a one-second pause. A JVM may
still be compiling or collecting garbage.

Working set is usage minus inactive file pages. Peak is the largest
sample in the window. CPU is the change in CPU time divided by elapsed
time, with 100% equal to one logical CPU. Mean CPU interpolates the counters at
the window boundaries. The p95 uses consecutive intervals within it.
Estimated CPU ms per write uses mean CPU times the offered duration
divided by distinct in-window successes. Memory growth scales the
difference between the largest and smallest counts to 1,000 added
mappings. Loaded growth averages the two scaling trials. This includes
queues, caches and runtime allocation effects.

## Recorded runs

The [0.3.0 baseline](results/0.3.0/README.md) contains the raw data,
image digests, workload and host details. To publish another release,
put its full run and configuration in a new directory under `results/`
named for that DataLink version. Keep the existing baseline intact.
Run `python3 report.py results/VERSION` to regenerate the tables.
Compare releases only for equivalent workloads and hosts.
