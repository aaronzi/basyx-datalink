<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Eclipse BaSyx DataLink

Connects assets to Asset Administration Shells: a runtime for the Asset
Interfaces Description and Mapping Configuration submodels (AID, AIMC).

DataLink reads the mappings of IDTA 02027 *Asset Interfaces Mapping
Configuration* (AIMC 2.0) from BaSyx infrastructures. It connects to the
assets as their IDTA 02017 *Asset Interfaces Description* (AID 1.2) describes
them, runs the optional Lua transformation of each mapping, and writes the
results to AAS elements. AIMC 2.0 calls this role a *Data Mapping Processor*.

DataLink succeeds the archived
[BaSyx DataBridge](https://github.com/eclipse-basyx/basyx-databridge). It is
configured only through the two standard submodels, which the asset interfaces
app of [BaSyx Studio](https://github.com/eclipse-basyx/basyx-studio) creates
and edits graphically. DataLink has no UI of its own.

## Status

DataLink is in milestone 3 of the [design](docs/design.md). It finds the
AIMC submodels in one submodel repository or through the AAS and submodel
registries, runs mappings with HTTP, MQTT,
Modbus TCP and OPC UA device sources, AAS sources and Lua transformations,
and writes the results to Property sinks. With `events.source` set to
`feed`, `mqtt`, `amqp` or `kafka`, changes to an AIMC or an AID take effect
within seconds through BaSyx Go's event feed or the broker it publishes
to; otherwise at the next resync (`events.resync`). Toward the AAS servers, DataLink can authenticate with
OIDC client credentials (`aas.auth.oidc`) and a client certificate
(`aas.tls`), which can also authenticate it at the identity provider.
Toward the event brokers, it can send a client certificate too
(`events.mqtt`, `amqp` or `kafka`, `certificate` and `key`). The
admin API (`admin.listen`, `:8081`) serves health and readiness probes, the
status of the plans (`GET /mappings`), a full discovery on request (`POST
/reload`), and for Studio the nodes of an OPC UA server or the topics of
an MQTT broker (`POST /browse`), one-off reads of AID properties (`POST
/read`) and dry runs of mappings (`POST /dry-run`), to callers with an
access token of an OIDC issuer (`admin.oidc`) or a static token. OPC UA
channels can be signed and encrypted with DataLink's application
certificate (`opcua`), toward servers whose certificates it trusts, and log
in with a user name. Credentials and other secrets come from environment
variables, files such as mounted Kubernetes secrets, or HashiCorp Vault and
OpenBao (`vault`). With `metrics.listen` set, DataLink serves Prometheus
metrics at `GET /metrics` on that port, without a token: plans by state,
evaluations, Lua errors, reads and writes, open connections and event lag.
With `traces.endpoint` set, it sends a span per evaluation and per write to
an OpenTelemetry collector over OTLP/HTTP. With `replicas.lease:
kubernetes`, replicas share the AIMCs by Kubernetes Leases in their
namespace, each running those it owns by a rendezvous hash.

## Try It

The PM-200 demo shell of BaSyx Studio's asset interfaces app runs with
BaSyx Go, Mosquitto and a simulator of the power meter:

```bash
docker compose --file examples/pm-200/docker-compose.yml up --build
```

BaSyx Go serves the shell at `http://localhost:18181`. The values of the
submodel `urn:studio:test:sm:asset-interfaces:operational-data` change as
DataLink writes them: power and energy from MQTT, the average voltage and
its imbalance computed in Lua from three HTTP readings, the currents and
the frequency from Modbus TCP registers, and the device temperature from an
OPC UA subscription.

The demo's admin API lists the nodes of the simulator's OPC UA server.
Without a `node` it lists the Objects folder, which has the simulator's
folder `ns=2;i=85`:

```bash
curl -H "Authorization: Bearer pm200-demo-admin-token" -d '{"base": "opc.tcp://pm-200.local:4840", "node": "ns=2;i=85", "browsePath": "/Objects/urn&:datalink&:opcuasim"}' http://localhost:18081/browse
```

The state of each mapping:

```bash
curl -H "Authorization: Bearer pm200-demo-admin-token" http://localhost:18081/mappings
```

Its OpenAPI description is at `http://localhost:18081/openapi.yaml`.

[examples/pm-200/datalink.yaml](examples/pm-200/datalink.yaml) is a
complete configuration.

## Image

Each release publishes `eclipsebasyx/datalink` for `linux/amd64`,
`linux/arm64` and `linux/arm/v7`, tagged with its version, such as `1.2.3`.
The highest release of a line is also tagged `1.2`, and the highest release
overall `latest`. Prereleases get only their own tag. The image
runs as a non-root user and takes the configuration file with `-config`. The
admin API listens on port 8081:

```bash
docker run -p 127.0.0.1:8081:8081 -v ./datalink.yaml:/etc/datalink/datalink.yaml:ro eclipsebasyx/datalink:1.2.3 -config /etc/datalink/datalink.yaml
```

The image is signed keyless with cosign by the release workflow of its tag:

```bash
cosign verify eclipsebasyx/datalink:1.2.3 --certificate-oidc-issuer https://token.actions.githubusercontent.com --certificate-identity https://github.com/eclipse-basyx/basyx-datalink/.github/workflows/release.yml@refs/tags/v1.2.3
```

Its SBOM and build provenance are attached as attestations:

```bash
docker buildx imagetools inspect eclipsebasyx/datalink:1.2.3 --format '{{ json .SBOM }}'
```

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities as described in
[SECURITY.md](SECURITY.md).

## License

DataLink is licensed under the [MIT License](LICENSE), see
[NOTICE.md](NOTICE.md).
