<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# MQTT to one AAS Property

How long does it take an MQTT subscriber to see a change in the AAS after
a device publishes a reading? The benchmark maps the `value` member of a
JSON message to one string Property. The driver sends ten different
readings per second and subscribes to the repository's update events.

## Results on December 21, 2026

| Path | 256 B median | 256 B p95 | 16 KiB median | 16 KiB p95 |
| --- | ---: | ---: | ---: | ---: |
| BaSyx DataLink 0.3.0 | 4.41 ms | 9.94 ms | 4.84 ms | 10.61 ms |
| AAS-Camel-DMP | 7.08 ms | 12.56 ms | 7.54 ms | 12.13 ms |
| Node-RED 5.0.8 with nodered-dmp | 9.59 ms | 14.45 ms | 10.13 ms | 14.60 ms |
| Direct PATCH | 4.52 ms | 11.22 ms | 4.89 ms | 11.00 ms |

The run used Docker Desktop on an Apple M4 Pro (Linux ARM64, 14 virtual
CPUs, 23.4 GiB). Other containers were running on the host. The Java
repository kept the data in memory. All four paths produced exactly one
matching notification for each of the 300 measured values per size.

Docker Engine 29.10.1 ran the containers with Compose 5.8.1. The repository
image was `eclipsebasyx/aas-environment:2.0.0-SNAPSHOT-521472d`.
Camel used Eclipse Temurin 25.0.5.1+2-LTS (base image digest
`sha256:daac5882d913911e9e6a8636545b89fa774963a97a2f18f57825d288246ff15a`).
Its Dockerfile uses a moving JRE tag. Check the image ID and Java version
in `host.txt` when you repeat the run.

The medians below show how much results varied between trials. Read
small differences in the pooled numbers in light of this spread.

| Path | 256 B trial medians (ms) | 16 KiB trial medians (ms) |
| --- | --- | --- |
| BaSyx DataLink 0.3.0 | 8.46, 5.54, 3.45 | 6.22, 7.97, 4.05 |
| AAS-Camel-DMP | 7.14, 8.91, 6.66 | 8.92, 8.62, 6.60 |
| Node-RED 5.0.8 with nodered-dmp | 9.83, 9.45, 9.08 | 10.97, 10.02, 8.63 |
| Direct PATCH | 6.97, 4.31, 3.85 | 9.07, 4.91, 4.10 |

## Run it

You need Git, Docker with Compose, a POSIX shell and Python 3.9 or later.
From the root of the DataLink repository, run one of these commands.

```sh
./benchmark/run.sh quick  # smoke test, one trial with 256-byte messages
./benchmark/run.sh        # three trials of both sizes
```

The full run takes about eight minutes after the images are built.
The first run downloads the pinned source and images and builds the
benchmark tools and Camel. Each run creates a separate Compose project
without publishing ports. The script prints the temporary directory that
holds the checkout, generated flow, host details and CSV. It removes its
containers, network and anonymous volumes on exit.

The comparison uses the released DataLink image in [compose.yaml](compose.yaml).
Changes to your local Go code do not affect the results. For a comparison
on your own machine, run on an otherwise idle host. Check the image
architectures before comparing results across machines.

To check the report without Docker, run these commands from the repository root.

```sh
python3 benchmark/report.py benchmark/samples.csv
python3 -B -m unittest discover -s benchmark
```

## What the timer includes

The driver starts a monotonic timer immediately before calling MQTT publish
with QoS 1. It stops at the first event from BaSyx for the target Property
with the exact expected string, including the sequence number, timestamp
and padding. Both timestamps come from the same process. This includes
the broker, the mapping, the AAS write and the return trip through the
broker. The HTTP response can arrive at a different time.

For the direct PATCH reference the same driver writes the extracted string
to the repository over HTTP. The timer starts before the PATCH call.
This path skips the inbound MQTT message and the mapping. It still includes
the update event. Subtracting these times would not isolate mapping cost.

The driver checks a unique reading and reads it back before each trial.
It sends 256-byte messages for five seconds of warm-up and ten seconds
of measurement, waits one second, then repeats with 16,384-byte messages.
Sizes include the JSON envelope. The driver waits two seconds after the last send and
checks the final Property with a GET. A failed readiness or final check
or an interrupted MQTT connection in the driver stops the run.

[Raw samples](samples.csv) include warm-up rows. The report checks for
missing and duplicate rows and the gap between sizes. It excludes
warm-up and pools the three trials for each system and size. It reports the median and nearest-rank 95th
percentile of matched values, plus each trial’s median in run order. The
`events` column counts all matching notifications. A zero leaves latency blank.
A group without matches shows `-` for both percentiles. A missing event alone cannot
tell whether a writer skipped an update or the observer missed it.
`elapsed_ns` is the send time relative to the first send of that trial.
`late_ns` records how late the driver woke up for the scheduled send.

## How the mappings run

The [Aalborg evaluation](https://github.com/AAU-AASPIRE/aas-camel-dmp/tree/67d26f89aecb49f4680a5a35fadd1af8502724a7/evaluation)
provides the `aas-property` fixture, message format, scheduler, broker
configuration and Node-RED adapter. Its published experiment times HTTP
responses and uses MongoDB. These measurements use BaSyx Java's in-memory
repository and MQTT update events. Run all systems together with this
script to compare them.

* DataLink 0.3.0 reads three static submodel descriptors at startup because
  this Java repository rejects its filtered reference query. The descriptors
  point straight to the repository. The registry fixture handles no writes.
* AAS-Camel-DMP at `67d26f8` discovers mappings by polling. It and DataLink
  read the same AID 1.2 and AIMC 2.0 submodels, run the same identity Lua
  transformation and PATCH the target value.
* Node-RED 5.0.8 runs the flow generated by
  [RWTH IAT's nodered-dmp](https://github.com/rwth-iat/nodered-dmp/tree/8990adcf27d6c48f8edb15fe7998fa3cf3df1918).
  Aalborg's adapter converts the mapping to AIMC 1.0 and adds the JavaScript
  expression that extracts `value`. The flow reads the Property with GET
  and replaces it with PUT. The extra request is part of this flow.

Only one mapper runs at a time. Each gets two CPUs and 2 GiB of RAM and
starts fresh for each trial. The order changes between trials. The broker
and repository stay up. The test covers a single local mapping at a fixed
rate. It does not measure saturation, failure recovery or device writes.
