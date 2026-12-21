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

DataLink [0.3.0](CHANGELOG.md#030-2026-12-21) supports the protocols below.
If you already write to devices, check the [upgrade notes](CHANGELOG.md#upgrading-from-020).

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
To run version `0.3.0` with your own `datalink.yaml`, mount the file
read-only and expose the admin API locally.

```bash
docker run -p 127.0.0.1:8081:8081 \
  -v ./datalink.yaml:/etc/datalink/datalink.yaml:ro \
  eclipsebasyx/datalink:0.3.0 -config /etc/datalink/datalink.yaml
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

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/mapping-editor-dark.webp">
  <img alt="BaSyx Studio with the mapping editor of its asset interfaces app: three voltage readings of a power meter over HTTP flow through Combine, Calculate, Scale and Round blocks into the average voltage and the voltage imbalance, two Properties with their live values" src="docs/assets/readme/mapping-editor-light.webp">
</picture>

DataLink discovers the mappings in your repositories or registries. It
shares device connections across mappings and evaluates a mapping when a
source delivers a value. AAS elements can also supply values. Studio can
read a property or preview the mapping
without writing to the device.

Set [`events.source`](docs/design.md#event-sources) to follow changes through
the BaSyx Go event feed, MQTT, AMQP or Kafka. Otherwise, mapping edits take
effect on the next resync. AAS sources that drive device writes need events.

## MQTT benchmark

At ten messages per second, how long did a subscriber wait from MQTT
publish to the matching AAS update event? Each mapper updated one string
Property on the same BaSyx Java repository.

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

The direct PATCH skips the inbound MQTT message and the mapping.
These timings cover one local workload. See the [benchmark](benchmark/README.md)
for trial variation, [raw samples](benchmark/samples.csv) and instructions
to repeat the run.

## Further reading

| Task | Guide |
| --- | --- |
| Connect a device | [Your first asset](https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/first_asset.html) · [Protocol settings](https://wiki.basyx.org/en/latest/content/user_documentation/basyx_components/datalink/protocols.html) |
| Deploy DataLink | [Starter Kit](https://github.com/eclipse-basyx/basyx-starter-kit) · [Helm chart](https://github.com/eclipse-basyx/charts) · [Configuration](docs/design.md#configuration) |
| Control access | [Network allowlist and credentials](docs/design.md#security) · [Device writes](docs/writing-to-assets.md) |
| Operate DataLink | [Admin API](internal/admin/openapi.yaml) · [Metrics and traces](docs/design.md#observability) · [Scaling](docs/design.md#scaling) |
| Understand the runtime | [Design](docs/design.md) · [Polling and subscriptions](docs/design.md#polling-and-push) |

> [!WARNING]
> DataLink is at version 0.x. Releases may include breaking changes.
> Test your mappings before deploying to production.

## Develop DataLink

You need Go 1.26 or later. Docker is needed only for the integration tests.

```bash
go test -race ./...
go test -tags integration ./cmd/...   # needs Docker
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
cosign verify eclipsebasyx/datalink:0.3.0 --certificate-oidc-issuer https://token.actions.githubusercontent.com --certificate-identity https://github.com/eclipse-basyx/basyx-datalink/.github/workflows/release.yml@refs/tags/v0.3.0
```

Its SBOM and build provenance are attached as attestations:

```bash
docker buildx imagetools inspect eclipsebasyx/datalink:0.3.0 --format '{{ json .SBOM }}'
```

## License

BaSyx DataLink is licensed under the [MIT License](LICENSE), see
[NOTICE.md](NOTICE.md) for third-party content. [REUSE.toml](REUSE.toml) and
the SPDX header of each file give its license.
