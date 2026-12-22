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
stop or freeze. It uses that fixture's BaSyx Go 1.1.6 and PostgreSQL 18.
A proxy counts attempts and repeated 2xx responses by path and value. The
test also checks final values, the device command history and the
existing 20-second stop and 45-second freeze bounds. Use a disposable
kind cluster with the mapper image loaded. Keep the verbose test log.

```sh
kind create cluster --name dl-load
docker build -t datalink:load .
kind load docker-image datalink:load --name dl-load
DATALINK_IMAGE=datalink:load go test -tags integration,kubernetes \
  -run '^TestLoadedHandoff$' -count=3 -timeout=18m -v ./cmd/datalink
kind delete cluster --name dl-load
```

On Docker Desktop set `DATALINK_TEST_HOST_IP` to the IPv4 address of
`host.docker.internal` as resolved inside the kind node. By default
the test uses the Docker network gateway. The routine CI job selects
only `TestFailover`.
