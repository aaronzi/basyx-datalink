<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

<div align="center">
  <img src="docs/assets/readme/basyx-logo.svg" alt="" width="112">
  <h1>BaSyx DataLink</h1>
  <p><strong>Read device data into Asset Administration Shells and send setpoints back to your devices.</strong></p>

  <p>
    <img alt="AID 1.2" src="https://img.shields.io/badge/AID-1.2-blue">
    <img alt="AIMC 2.0" src="https://img.shields.io/badge/AIMC-2.0-blue">
    <a href="https://github.com/eclipse-basyx/basyx-datalink/actions/workflows/ci.yml?query=branch%3Amain"><img alt="CI" src="https://github.com/eclipse-basyx/basyx-datalink/actions/workflows/ci.yml/badge.svg?branch=main"></a>
    <a href="https://hub.docker.com/r/eclipsebasyx/datalink"><img alt="Docker pulls" src="https://img.shields.io/docker/pulls/eclipsebasyx/datalink"></a>
    <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/github/license/eclipse-basyx/basyx-datalink"></a>
  </p>

  <p>
    <a href="#supported-protocols">Supported protocols</a> ·
    <a href="#quick-start">Quick start</a> ·
    <a href="#how-it-works">How it works</a> ·
    <a href="docs/design.md#configuration">Configuration</a> ·
    <a href="internal/admin/openapi.yaml">Admin API</a> ·
    <a href="#further-reading">Guides</a> ·
    <a href="CHANGELOG.md">Changelog</a> ·
    <a href="CONTRIBUTING.md">Contributing</a>
  </p>
</div>

Define your devices and mappings in [BaSyx Studio](https://github.com/eclipse-basyx/basyx-studio).
DataLink reads the standard AID and AIMC submodels from BaSyx and runs the mappings.
[Try the demo](#quick-start) with a simulated power meter.

## Supported protocols

DataLink [0.5.0](CHANGELOG.md#050-2026-12-28) supports the protocols below.
Check the [upgrade notes](CHANGELOG.md#upgrading-from-041) for Lua
transformations and device commands. If you still run 0.3.0, also check
the [Lua worker limits](CHANGELOG.md#upgrading-from-030).

| Protocol | Read | Write |
| --- | --- | --- |
| <img src="docs/assets/readme/bacnet-over-ip.svg" alt="" width="22" align="absmiddle"> [BACnet/IP][bacnet-over-ip] | Poll or subscribe to changes | Scalar property |
| <img src="docs/assets/readme/can.svg" alt="" width="22" align="absmiddle"> [CAN][can] | Linux SocketCAN or socketcand (TCP) | CAN or CAN FD frame |
| <img src="docs/assets/readme/ethernet-ip.svg" alt="" width="22" align="absmiddle"> [EtherNet/IP][ethernet-ip] | Poll Logix tags or CIP attributes | Tag or attribute |
| <img src="docs/assets/readme/http.svg" alt="" width="22" align="absmiddle"> [HTTP(S)][http] | Poll with `GET` | `PUT`, `POST` or `PATCH` |
| <img src="docs/assets/readme/io-link.svg" alt="" width="22" align="absmiddle"> [IO-Link][io-link] | Poll via the master’s REST API | Outputs or parameters |
| <img src="docs/assets/readme/modbus-tcp.svg" alt="" width="22" align="absmiddle"> [Modbus TCP][modbus-tcp] | Poll coils, discrete inputs or registers | Coils or holding registers |
| <img src="docs/assets/readme/mqtt.svg" alt="" width="22" align="absmiddle"> [MQTT][mqtt] | Subscribe to a topic | Publish to a topic |
| <img src="docs/assets/readme/mtconnect.svg" alt="" width="22" align="absmiddle"> [MTConnect][mtconnect] | Poll `/current` by data item ID | **Read only** |
| <img src="docs/assets/readme/opc-ua.svg" alt="" width="22" align="absmiddle"> [OPC UA][opc-ua] | Poll nodes or subscribe to changes | Node value |
| <img src="docs/assets/readme/siemens-s7.svg" alt="" width="22" align="absmiddle"> [Siemens S7][siemens-s7] | Poll absolute addresses | Bit or scalar value |
| <img src="docs/assets/readme/snmp.svg" alt="" width="22" align="absmiddle"> [SNMP][snmp] | Poll OIDs (v1 or v2c) | `SET` |
| <img src="docs/assets/readme/sparkplug-b.svg" alt="" width="22" align="absmiddle"> [Sparkplug B][sparkplug-b] | Device metrics over MQTT | `DCMD` metrics |

Network devices require an [allowlist](docs/design.md#outbound-connections).
Device writes are off by default. [Allow writes](docs/writing-to-assets.md#who-may-write)
for specific interfaces, origins and source submodels in `devices.writes.allow`.
CAN writes also need a frame template for the other bytes.

[bacnet-over-ip]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#bacnet-over-ip
[can]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#can
[ethernet-ip]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#ethernet-ip
[http]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#http
[io-link]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#io-link
[modbus-tcp]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#modbus-tcp
[mqtt]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#mqtt
[mtconnect]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#mtconnect
[opc-ua]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#opc-ua
[siemens-s7]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#siemens-s7
[snmp]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#snmp
[sparkplug-b]: https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html#sparkplug-b

## Quick start

### The PM-200 demo

Try DataLink without hardware. You need Git, Docker Compose and curl.
The demo starts BaSyx Go, DataLink, Mosquitto and a simulated power meter.

```bash
git clone https://github.com/eclipse-basyx/basyx-datalink.git
cd basyx-datalink
docker compose --file examples/pm-200/docker-compose.yml up --build -d
```

Once the services start, check the mapping states in the admin API.

```bash
curl -H "Authorization: Bearer pm200-demo-admin-token" http://localhost:18081/mappings
```

Expect four AIMC 2.0 mappings in state `running`. The demo also includes
a legacy AIMC 1.0 submodel. Its `invalid` status is expected.

Read the meter’s operational data from BaSyx Go. Run the command again
after a few seconds to see the values change.

```bash
id=dXJuOnN0dWRpbzp0ZXN0OnNtOmFzc2V0LWludGVyZmFjZXM6b3BlcmF0aW9uYWwtZGF0YQ
curl "http://localhost:18181/submodels/$id/\$value"
```

The [demo](examples/pm-200/datalink.yaml) combines three HTTP readings in
Lua, reads currents over Modbus TCP, subscribes to temperature over OPC UA
and receives power and energy over MQTT.

<details>
<summary>Browse the simulator’s OPC UA nodes</summary>

List the nodes in the simulator’s folder (`ns=2;i=85`). Omit `node` and
`browsePath` to start at the Objects folder.

```bash
curl -H "Authorization: Bearer pm200-demo-admin-token" -d '{"base": "opc.tcp://pm-200.local:4840", "node": "ns=2;i=85", "browsePath": "/Objects/urn&:datalink&:opcuasim"}' http://localhost:18081/browse
```

</details>

Stop the demo from the same directory.

```bash
docker compose --file examples/pm-200/docker-compose.yml down
```

### Container image

The [Docker Hub image](https://hub.docker.com/r/eclipsebasyx/datalink)
runs as a non-root user on `linux/amd64`, `linux/arm64` and `linux/arm/v7`.
To run version `0.5.0` with your own `datalink.yaml`, mount the file
read-only and expose the admin API locally.

```bash
docker run -p 127.0.0.1:8081:8081 \
  -v ./datalink.yaml:/etc/datalink/datalink.yaml:ro \
  eclipsebasyx/datalink:0.5.0 -config /etc/datalink/datalink.yaml
```

The [configuration](docs/design.md#configuration) section of the design
describes the settings with an example file. Environment variables with the
prefix `DATALINK_` override scalar settings, such as
`DATALINK_POLLING_DEFAULT` for `polling.default`.

## How it works

In the Asset Interfaces app of [BaSyx Studio](https://github.com/eclipse-basyx/basyx-studio),
define the device and its mappings in two submodels.

| Submodel | What you configure |
| --- | --- |
| Asset Interfaces Description (AID 1.2, IDTA 02017) | How to connect to the device and address each property |
| Asset Interfaces Mapping Configuration (AIMC 2.0, IDTA 02027) | Sources, optional [Lua transformations](docs/design.md#transformations) and targets |

DataLink discovers the mappings in your repositories or registries. It
shares device connections across mappings and evaluates a mapping when a
source delivers a value. AAS elements can also supply values. Studio can
read a property or preview the mapping
without writing to the device.

Set [`events.source`](docs/design.md#event-sources) to follow changes through
the BaSyx Go event feed, MQTT, AMQP or Kafka. Otherwise, mapping edits take
effect on the next resync. AAS sources that drive device writes need events.

### A WAGO PFC200 in BaSyx Studio

A physical WAGO PFC200 generates nine simulated signals. DataLink reads the
same signals over MQTT with mutual TLS, OPC UA with `SignAndEncrypt` and
unencrypted Modbus TCP. Each protocol has its own mapping and target
submodel so you can compare the readings in one AAS.
Studio’s **Overview** shows the changing numeric values and all three interfaces.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/wago-overview-dark.webp">
  <img alt="BaSyx Studio Overview showing eight live charts, three WAGO interfaces with nine properties each and four mappings" src="docs/assets/readme/wago-overview-light.webp">
</picture>

**Mapping 4** reuses four MQTT signals. The blocks convert 527 mA to
0.527 A and multiply by 238 V. The result, **125.426 W**, matches the
PLC’s `ActivePower` reading above. The other blocks convert 27 °C to 80.6 °F
and map simulated error code 5 to `Current limit` and `HasError = true`.
DataLink writes all five results to `DerivedData`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/mapping-editor-dark.webp">
  <img alt="Studio’s block editor showing DataLink running Mapping 4, with current in amps feeding both CurrentA and the calculation of CalculatedPowerW" src="docs/assets/readme/mapping-editor-light.webp">
</picture>

Both views replay the same recorded sample with example hostnames.
See the [WAGO test results](docs/wago-pfc200.md) for photos, matched
readings and what happened when certificate checks failed. The
[comparison of four 24-hour runs](docs/wago-pfc200.md#comparing-four-24-hour-runs)
shows how the mappings recovered after timeouts and how a 234 V update
reached the AAS between two reads.

## Device benchmarks

**For ordered updates on a small CPU and memory budget, choose DataLink.**
At 1,000 MQTT updates/s to one AAS Property, only DataLink confirmed every
value in sequence across [five one-minute trials per mapper](benchmarks/reliability/results/mappers/README.md).
All final reads matched, even when confirmations arrived out of order.

| Mapper | Confirmed by grace | Complete in order | Peak concurrent PATCHes | p95 / p99 (ms) |
| --- | ---: | ---: | ---: | ---: |
| DataLink ordered | 300,000/300,000 | **5/5** | 1 | 95.91 / 268.63 |
| Node-RED PATCH | 300,000/300,000 | 0/5 | 507 | **8.71 / 149.31** |
| AAS-Camel-DMP | 299,830/300,000 | 4/5 | 1 | 420.79 / 835.32 |

The proxy counted overlapping requests. Each run allowed one second of
grace. DataLink passed the backlog check in four runs. One met both
latency targets (p95 under 50 ms and p99 under 100 ms).

![Mean CPU and working set over five minutes per mapper. Ordered DataLink 15.82% and 18.05 MiB, Node-RED PATCH 31.44% and 274.98 MiB, AAS-Camel-DMP 37.37% and 419.87 MiB.](docs/assets/readme/mapper-resources.svg)

The chart below shows **peak confirmed writes/s** in four-second bursts,
including trials with gaps, and **p95 latency at 10 updates/s** in a
separate test. Both used 256 B messages.

![Peak confirmed writes per second and p95 latency. Ordered DataLink 1,624 and 9.46 ms, Node-RED PATCH 1,985.50 and 10.77 ms, AAS-Camel-DMP 1,450.75 and 14.16 ms.](docs/assets/readme/mapper-speed.svg)

These development builds used BaSyx Go with PostgreSQL, a 4,096-slot
DataLink queue and a 10,000/s write limit. The default keeps the latest
pending value at up to 50 writes/s per replica.

[Compare latency, throughput, resources and scale](benchmarks/README.md#mapper-comparison)
· [0.3.0 results](benchmarks/results/0.3.0/summary.md)
· [Reproduce the comparison](benchmarks/results/fixture/README.md)

## Further reading

| Task | Guide |
| --- | --- |
| Connect a device | [Your first asset](https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/first_asset.html) · [Protocol settings](https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html) |
| Deploy DataLink | [Starter Kit](https://github.com/eclipse-basyx/basyx-starter-kit) · [Helm chart](https://github.com/eclipse-basyx/charts) · [Configuration](docs/design.md#configuration) |
| Control access | [Network allowlist and credentials](docs/design.md#security) · [Device writes](docs/writing-to-assets.md) |
| Compare latest and ordered delivery | [Measured performance and recovery](benchmarks/results/comparison.md) · [Run the reliability tests](benchmarks/reliability/README.md) |
| Operate DataLink | [Admin API](internal/admin/openapi.yaml) · [Metrics and traces](docs/design.md#observability) · [Scaling](docs/design.md#scaling) |
| Understand the runtime | [Design](docs/design.md) · [Polling and subscriptions](docs/design.md#polling-and-push) · [Source freshness](docs/design.md#source-freshness) · [Output quality](docs/design.md#output-observations) · [DataQuality submodel](docs/data-quality.md) |

> [!WARNING]
> DataLink is at version 0.x. Releases may include breaking changes.
> Test your mappings before deploying to production.

## Develop DataLink

You need Go 1.26 or later. Docker is needed only for the integration tests.

```bash
go test -race ./...
go test -timeout 15m -tags integration ./cmd/...   # needs Docker
# needs a kind cluster and the image; see cmd/datalink/failover_integration_test.go
DATALINK_IMAGE=datalink:test go test -tags integration,kubernetes -run TestFailover ./cmd/datalink/
golangci-lint run
```

[CONTRIBUTING.md](CONTRIBUTING.md) lists the checks to run before a pull request.

| Folder | Contents |
| --- | --- |
| [`cmd/datalink/`](cmd/datalink) | The binary and its integration tests |
| [`internal/`](internal) | Discovery, plans, runtime, endpoints, Lua, writer and admin API |
| [`examples/`](examples) | The PM-200 demo |
| [`docs/`](docs/design.md) | The design document |

## DataLink in Eclipse BaSyx

- [BaSyx Go components](https://github.com/eclipse-basyx/basyx-go-components):
  the repositories and registries DataLink reads and writes, and the event
  feed it follows
- [BaSyx Studio](https://github.com/eclipse-basyx/basyx-studio): its asset
  interfaces app edits the AID and AIMC submodels and calls DataLink to
  browse devices and dry-run mappings
- [BaSyx DataBridge](https://github.com/eclipse-basyx/basyx-databridge): the
  archived predecessor

The [BaSyx wiki](https://wiki.basyx.org) documents the whole BaSyx stack.

## Contributing

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for the full workflow.

1. Sign the [Eclipse Contributor Agreement](https://www.eclipse.org/legal/ECA.php)
   with the email address of your commits.
2. Open an issue for larger changes before you write code.
3. Fork the repository, make your change on a branch, and open a pull request.

Ask questions in [GitHub Discussions](https://github.com/eclipse-basyx/basyx-datalink/discussions).
Everyone taking part follows the
[Eclipse Foundation Community Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities privately using the [security policy](SECURITY.md). The image is signed keyless with cosign by
the release workflow of its tag:

```bash
cosign verify eclipsebasyx/datalink:0.5.0 --certificate-oidc-issuer https://token.actions.githubusercontent.com --certificate-identity https://github.com/eclipse-basyx/basyx-datalink/.github/workflows/release.yml@refs/tags/v0.5.0
```

Its SBOM and build provenance are attached as attestations:

```bash
docker buildx imagetools inspect eclipsebasyx/datalink:0.5.0 --format '{{ json .SBOM }}'
```

## License

BaSyx DataLink is licensed under the [MIT License](LICENSE), see
[NOTICE.md](NOTICE.md) for third-party content. [REUSE.toml](REUSE.toml) and
the SPDX header of each file give its license.
