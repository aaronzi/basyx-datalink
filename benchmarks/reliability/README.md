<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Sustained MQTT delivery and recovery

Run from the repository root with Git, Python 3.9+, Docker Compose and
a local Linux Docker Engine with a Unix socket. Use a quiet host. Each
invocation creates its own Compose project and prints a fresh output
directory. It removes its containers and volumes on exit. The driver
and observer come from the pinned [Go benchmark](https://github.com/eclipse-basyx/basyx-datalink/pull/63).
The script checks them out separately so the original 0.3.0 results stay
unchanged. It builds the mapper from the current checkout.

```sh
python3 -m unittest discover benchmarks/reliability
benchmarks/reliability/run.sh smoke latest 50
benchmarks/reliability/run.sh smoke latest 10000
benchmarks/reliability/run.sh smoke queued 10000
benchmarks/reliability/run.sh hour latest 10000
benchmarks/reliability/run.sh hour queued 10000
```

The smoke load lasts ten seconds. An hour schedules 3,600,000 distinct
256-byte QoS 1 messages at one millisecond intervals, rotating over
1,000 mappings. Canary writes and idle sampling precede measurement.
The mapper has two CPUs and 2 GiB. BaSyx Go 1.1.7 stores the values in
PostgreSQL 18. The third argument sets the mapper's write limit per
second. The 50/s run is an overload comparison. Ordered mappings each
admit eight updates including active work.

The driver matches the exact path and payload value of each successful
response against its scheduled sequence and actual send timestamp.
`success` includes the first second after the last scheduled second.
`late` is the part of that count received during grace. `after_grace`
counts distinct values first confirmed during drain. `missing` counts
those still absent at the end. Failed attempts and duplicate successes
are separate. The driver also reads the complete target submodel and
compares every final value. A successful PATCH confirms acceptance only.

As in the short sweep, a publish error, reference gap, disconnect,
maximum send lag over 50 ms, p99 send lag or MQTT reference latency
over 20 ms, or last reference more than 50 ms beyond the scheduled end
makes a trial inconclusive. The driver checks these percentiles by
counting samples over the thresholds. For the higher limit the target
is at least 99.9% confirmed by grace, no restarts and 1,000 correct
final values after drain. A failed or inconclusive run exits nonzero.

## Faults

Each invocation stops only the named service for 30 seconds. Run three
fresh stacks for each combination. Keep all result directories even
when a target fails.

```sh
for mode in latest queued; do
  for service in mosquitto repository; do
    for trial in 1 2 3; do
      benchmarks/reliability/run.sh "$service" "$mode" 10000
    done
  done
done
```

For a broker outage the driver counts scheduled slots with a disconnected
publisher, without replaying buffered driver messages. During a repository
outage the driver continues publishing and records both the initial gap
at the restore timestamp and the gap after retries. Recovery starts when Compose starts the
service. The driver allows time for resubscription or backlog drain,
sends three fresh rounds to all mappings, then checks the final values
within the same 60-second budget. The driver checks the sampled aggregate
queue bound and records overflow. The Go unit test checks the exact
per-mapping bound with a paused sink.

## Memory over hours

`soak` sends 1,000 updates per second for the given number of seconds.
`steady` has no disturbances. `faults` gives every mapping a Lua
transformation, changes 100 of them every 3 minutes and reads the mappings
again as often. It stops the broker and the repository in turn for 30
seconds every 10 minutes. The last 10 minutes are without faults. A run
shorter than 40 minutes has shorter intervals.

```sh
benchmarks/reliability/run.sh soak steady 28800
benchmarks/reliability/run.sh soak faults 28800
```

The run passes if the live heap and the goroutines in its last quarter are
at most 5% above the second quarter, DataLink did not restart and all final
values are correct. `investigate` in `summary.json` lists everything that
grew more, such as the container's memory. The live heap is half of
`go_memstats_next_gc_bytes`, which includes a part of the stacks. If
DataLink crashes, `datalink.log` and `summary.json` say why. See the [results over eight
hours](results/memory/README.md).

## Evidence

See the [measured results and raw samples](results/README.md) for the
hour, smoke tests, outages and replica handoff.

* `versions.txt` and `datalink.yaml` identify the checkout, image, mode,
  limit, dependencies and mapper settings.
* `events.jsonl` contains the driver checks, observer outcomes and
  Prometheus samples about once per second. Counts and oldest ages in
  seconds cover both the runner queue and the writer. They overlap.
* `resources.jsonl` contains Docker timestamps and cumulative CPU in
  nanoseconds and working set in bytes, sampled about five times a second.
* `summary.json` reports the first unmet check. For an hour it compares
  the first and last ten minutes after warm-up. CPU is measured in
  logical cores. Investigate mean working set growth above 10% or an
  increase in either mean pending count.

## Loaded replica handoff

The separate kind test extends the existing integration fixture with
20 changing AAS inputs at two rounds per second before and during a
stop or freeze. The shared fixture uses the floating `latest` tags for
both BaSyx Go images and PostgreSQL 18. Record the resolved images when
comparing handoff runs.
Ten odd-numbered mappings have ordered queues of eight. The other ten
use latest delivery. The proxy strips a pod name from the repository URL
and logs completion time in Unix nanoseconds, phase, pod, method, path,
status and value. It counts consecutive identical successful PATCHes per
path. A failed attempt followed by success is a retry. A change back to
an earlier value is legitimate. Steady delivery must make no target GETs.
The test checks all outputs after scale-down, scale-up, a freeze, the
old owner's return and a rolling update. It verifies all device commands
in order and the 20-second stop and 45-second freeze bounds. Use a disposable
kind cluster with the mapper image loaded. Keep the verbose test log.

```sh
kind create cluster --name dl-load
docker build -t datalink:load .
kind load docker-image datalink:load --name dl-load
DATALINK_IMAGE=datalink:load go test -tags integration,kubernetes \
  -run '^TestLoadedHandoff$' -count=5 -timeout=28m -v ./cmd/datalink
kind delete cluster --name dl-load
```

On Docker Desktop set `DATALINK_TEST_HOST_IP` to the IPv4 address of
`host.docker.internal` as resolved inside the kind node. By default
the test uses the Docker network gateway. See [measured handoffs and ordered trials](results/handoff/README.md).
The routine CI job selects
only `TestFailover`.

## One Property at 1,000 updates per second

See the [three-mapper comparison](results/mappers/README.md),
[earlier ordered and Camel trials](results/hot/README.md) and
[latency profiles and candidate results](results/latency/README.md).
Use a fresh stack for each run. To include Node-RED, run
`benchmarks/reliability/run.sh hot nodered 10000`. This deploys the
same MQTT-to-PATCH flow as the short sweep. The limit argument applies
only to DataLink. The runner checks two CPUs and 2 GiB for each mapper.
The observer reports the peak number of simultaneous write handlers
(`peak_in_flight`) from forwarding through response recording. This
measures overlap at the proxy. Database concurrency was not measured.
Older results omit this field.

These commands use the [merged Go
fixture](https://github.com/eclipse-basyx/basyx-datalink/tree/0c7509e9b6c396a5b7ff89d65ab33e7f60bfe1fd/benchmarks).
The runner builds the mapper from the local checkout and verifies
its running image ID in `running.txt`. It records the measured
service's image ID there for the other controls too.

```sh
for mode in serial latest queued queued queued queued queued camel camel4096 camel camel4096 camel camel4096; do
    benchmarks/reliability/run.sh hot "$mode" 10000 || echo "Inspect $mode summary"
done
```

After a canary and idle sampling, the MQTT driver sends 60,000 unique
256-byte values at 1 ms intervals over QoS 1. Latest and queued use the
same limit. The queue holds 4,096 updates including active work. Camel
uses the suite's AIMC and polling settings. The default `camel` run
leaves [FanIn](https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.core/src/main/java/dk/aau/smartproductionlab/dmp/core/configuration/route/pipeline/FanIn.java#L76)
at 1,024 pending evaluations. The `camel4096` run adds
`-Ddmp.pendingEvaluations=4096` and keeps the 1 GiB heap and compact
headers. Check `jvm.txt` for the running options. Camel counts waiting
evaluations and merges an overflow into the newest waiting item.
DataLink counts active work too and drops the incoming update on overflow.

The serial control bypasses
MQTT and sends one PATCH at a time through the same observer on a
persistent connection. Its CPU and memory samples cover the repository.
It reports dispatch lag including time blocked on the previous PATCH.

The observer records repository completion times. The driver requires
the PATCH method, exact path and value, including sequence number, timestamp and
padding. It checks observer order, matches each success once, separates
responses in the one-second grace period and reads the final value.
The disposable observer records the HTTP method. The driver reads
the raw path before the shared fixture normalizes whole-Property PUTs.
Observer errors and DataLink failed and refused counter deltas are
checked independently. An unsuccessful attempt fails the run even
if a retry succeeds. A
publish error, missing reference delivery, disconnect or excessive lag
makes the result inconclusive under the input checks above. Keep these
runs and repeat until there are at least five valid ordered trials and
three valid trials per Camel setting.

In `events.jsonl`, inputs contain dispatch and reference times indexed
by sequence, with zero for a missing reference. Each response records
the matched sequence (−1 for a mismatch), time and HTTP status. Times
are Unix nanoseconds. The report reconstructs sent minus distinct
successful writes at every second from these timestamps. It checks the
peak at every dispatch and compares the first and last ten one-second
samples. The final mean may increase by at most ten. Drain time runs
from second 60 to the last required success and is zero if all arrived
earlier. A missing value leaves it undefined.

A pass requires all 60,000 in order by grace, the right final value
and no duplicates, failed requests, foreign successes, replacements,
overflows or restarts. DataLink gauges are sampled about twice a second.
The oldest age is the maximum sampled age across the runner and writer.
Counter changes exclude warm-up. CPU is in cores and working set in
bytes during the scheduled minute. Latency percentiles use nearest
rank from dispatch to first matching success, including drain.

For ordered DataLink each valid trial must also have p95 below 50 ms
and p99 below 100 ms. The summary checks these after delivery and backlog.
Pool individual intervals across all valid trials of one configuration
for the aggregate percentiles. Keep inconclusive trials and instrumented
runs separate. The [earlier trials](results/hot/README.md) predate the
latency thresholds.
