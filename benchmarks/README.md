<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Writing device values to BaSyx Go

How long does a reading take to reach a Property? How many distinct
values survive a burst? How much CPU and memory does the mapper use?
The [measured results](results/0.3.0/summary.md) cover one local Docker host.
All paths write to BaSyx Go 1.1.7 with PostgreSQL 18.

## Repeat the run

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
| datalink | DataLink 0.3.0 with the default limit of 50 AAS writes/s per server. |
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
within this observation period. DataLink keeps one pending value per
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
