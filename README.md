<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

<div align="center">
  <img src="docs/assets/readme/basyx-logo.svg" alt="" width="112">
  <h1>BaSyx DataLink</h1>
  <p><strong>Connects assets to Asset Administration Shells, with mappings defined only in the standard AID and AIMC submodels.</strong></p>

  <p>
    <img alt="AID 1.2" src="https://img.shields.io/badge/AID-1.2-blue">
    <img alt="AIMC 2.0" src="https://img.shields.io/badge/AIMC-2.0-blue">
    <a href="https://github.com/eclipse-basyx/basyx-datalink/actions/workflows/ci.yml?query=branch%3Amain"><img alt="CI" src="https://github.com/eclipse-basyx/basyx-datalink/actions/workflows/ci.yml/badge.svg?branch=main"></a>
    <a href="https://hub.docker.com/r/eclipsebasyx/datalink"><img alt="Docker pulls" src="https://img.shields.io/docker/pulls/eclipsebasyx/datalink"></a>
    <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/github/license/eclipse-basyx/basyx-datalink"></a>
  </p>

  <p>
    <a href="#quick-start">Quick start</a> ·
    <a href="docs/design.md">Design</a> ·
    <a href="docs/design.md#configuration">Configuration</a> ·
    <a href="internal/admin/openapi.yaml">Admin API</a> ·
    <a href="CHANGELOG.md">Changelog</a> ·
    <a href="CONTRIBUTING.md">Contributing</a>
  </p>
</div>

BaSyx DataLink is the data mapping processor of
[Eclipse BaSyx](https://eclipse.dev/basyx/). It reads the mappings of IDTA
02027 *Asset Interfaces Mapping Configuration* (AIMC 2.0) from BaSyx
infrastructures, connects to the assets as their IDTA 02017 *Asset
Interfaces Description* (AID 1.2) describes them, runs the optional Lua
transformation of each mapping, and writes the results to AAS elements.

DataLink succeeds the archived
[BaSyx DataBridge](https://github.com/eclipse-basyx/basyx-databridge). It has
no configuration of mappings and no UI of its own: the asset interfaces app
of [BaSyx Studio](https://github.com/eclipse-basyx/basyx-studio) creates and
edits the two submodels, and DataLink picks up each change.

> [!WARNING]
> DataLink is at an early stage (version 0.x). Expect breaking changes between
> releases, and test it carefully before you rely on it in production.
> DataLink has reached the last milestone of the
> [design](docs/design.md#milestones): the `basyx` Helm chart in
> [eclipse-basyx/charts](https://github.com/eclipse-basyx/charts) and the
> [BaSyx starter kit](https://github.com/eclipse-basyx/basyx-starter-kit)
> run it.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/readme/mapping-editor-dark.webp">
  <img alt="BaSyx Studio with the mapping editor of its asset interfaces app: three voltage readings of a power meter over HTTP flow through Combine, Calculate, Scale and Round blocks into the average voltage and the voltage imbalance, two Properties with their live values" src="docs/assets/readme/mapping-editor-light.webp">
</picture>

## Features

- **Standard submodels only.** Mappings are AIMC 2.0 submodels and devices
  are AID 1.2 interfaces, stored next to the shells they belong to. DataLink
  finds them in a submodel repository or through the AAS and submodel
  registries.
- **Many protocols.** HTTP, MTConnect (read-only), MQTT (including Sparkplug B), Modbus TCP,
  OPC UA, CAN (SocketCAN and socketcand), EtherNet/IP, Siemens S7, BACnet/IP, SNMP and IO-Link
  devices (through the master's REST API), with
  subscriptions where the protocol has them and shared polling otherwise,
  and AAS elements as sources. OPC UA channels can be signed and encrypted.
- **Writes to assets.** A mapping can also write values to a device, from
  the AAS or from other devices, once the operator allows it per AID
  interface and origin. The values at a mapping's start are not sent,
  refused writes show in the mapping's state, and each write is logged.
- **Lua transformations.** Each mapping can compute its targets from its
  sources in a Lua 5.1 sandbox with a time limit and bounded stacks.
- **Changes within seconds.** With `events.source` set, DataLink follows
  BaSyx Go's event feed or the MQTT, AMQP or Kafka broker it publishes to;
  without it, changes wait for the next resync. DataLink restarts only the
  mappings that a change affects.
- **Secure by default.** Local CAN access needs explicit routes. Network devices need an allowlist, with
  credentials bound to an AID security scheme and an origin. DataLink
  authenticates to the AAS servers with OIDC client credentials or a client
  certificate, and reads its secrets from files, environment variables or
  HashiCorp Vault and OpenBao.
- **Made for BaSyx Studio.** The admin API lets Studio browse OPC UA servers
  and MQTT brokers, read a property once and dry-run a mapping before it is
  saved, behind OIDC roles or a static token.
- **Ready to operate.** Health and readiness probes, the state of each
  mapping, Prometheus metrics, OpenTelemetry traces, replicas that share the
  mappings through Kubernetes Leases, and a signed multi-arch image.

## Quick start

### The PM-200 demo

The demo runs DataLink with BaSyx Go, Mosquitto and a simulator of a power
meter, the PM-200 of BaSyx Studio's asset interfaces app:

```bash
git clone https://github.com/eclipse-basyx/basyx-datalink.git
cd basyx-datalink
docker compose --file examples/pm-200/docker-compose.yml up --build
```

BaSyx Go serves the shell at `http://localhost:18181`. The values of the
submodel `urn:studio:test:sm:asset-interfaces:operational-data` change as
DataLink writes them: power and energy from MQTT, the average voltage and
its imbalance computed in Lua from three HTTP readings, the currents and
the frequency from Modbus TCP registers, and the device temperature from an
OPC UA subscription.

The state of each mapping, from the admin API:

```bash
curl -H "Authorization: Bearer pm200-demo-admin-token" http://localhost:18081/mappings
```

The nodes of the simulator's OPC UA server, as Studio browses them. Without
a `node`, DataLink lists the Objects folder, which has the simulator's folder
`ns=2;i=85`. This lists that folder:

```bash
curl -H "Authorization: Bearer pm200-demo-admin-token" -d '{"base": "opc.tcp://pm-200.local:4840", "node": "ns=2;i=85", "browsePath": "/Objects/urn&:datalink&:opcuasim"}' http://localhost:18081/browse
```

The API describes itself at `http://localhost:18081/openapi.yaml`.
[examples/pm-200/datalink.yaml](examples/pm-200/datalink.yaml) is a complete
configuration.

### Container image

Each release publishes `eclipsebasyx/datalink` for `linux/amd64`,
`linux/arm64` and `linux/arm/v7`, tagged with its version, such as `0.2.0`.
The highest release of a line is also tagged `0.2`, and the highest release
overall `latest`. Prereleases get only their own tag. The image runs as a
non-root user and takes the configuration file with `-config`. The admin API
listens on port 8081:

```bash
docker run -p 127.0.0.1:8081:8081 -v ./datalink.yaml:/etc/datalink/datalink.yaml:ro eclipsebasyx/datalink:0.2.0 -config /etc/datalink/datalink.yaml
```

The [configuration](docs/design.md#configuration) section of the design
describes the settings with an example file. Environment variables with the
prefix `DATALINK_` override scalar settings, such as
`DATALINK_POLLING_DEFAULT` for `polling.default`.

## How it works

At startup DataLink discovers the AIMC submodels, compiles each mapping into
a plan and starts one runner per plan. A runner keeps the last value of each
source. Whenever a source delivers a value, it evaluates the mapping and
hands the results to the writer, which coalesces them and writes them to the
AAS. A shared endpoint pool owns the connections to the assets, through the
allowlist. The event source reports changes to submodels, and DataLink
recompiles and restarts the plans they affect. A plan that writes to
devices reads its AAS sources on these events and, when a source changed,
hands the results to the device writer, which writes them through the same pool. The
[design document](docs/design.md) explains each step and the boundaries of
trust.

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

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) first; in
short:

1. Sign the [Eclipse Contributor Agreement](https://www.eclipse.org/legal/ECA.php)
   with the email address of your commits.
2. Open an issue for larger changes before you write code.
3. Fork the repository, make your change on a branch, and open a pull request.

Ask questions in [GitHub Discussions](https://github.com/eclipse-basyx/basyx-datalink/discussions).
Everyone taking part follows the
[Eclipse Foundation Community Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities privately as the [security policy](SECURITY.md)
describes, not in a public issue. The image is signed keyless with cosign by
the release workflow of its tag:

```bash
cosign verify eclipsebasyx/datalink:0.2.0 --certificate-oidc-issuer https://token.actions.githubusercontent.com --certificate-identity https://github.com/eclipse-basyx/basyx-datalink/.github/workflows/release.yml@refs/tags/v0.2.0
```

Its SBOM and build provenance are attached as attestations:

```bash
docker buildx imagetools inspect eclipsebasyx/datalink:0.2.0 --format '{{ json .SBOM }}'
```

## License

BaSyx DataLink is licensed under the [MIT License](LICENSE), see
[NOTICE.md](NOTICE.md) for third-party content. [REUSE.toml](REUSE.toml) and
the SPDX header of each file give its license.
