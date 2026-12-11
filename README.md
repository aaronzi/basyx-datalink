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

DataLink is at milestone 1 of the [design](docs/design.md), a spike. It
reads the AIMC submodels from one submodel repository, runs mappings with
HTTP, MQTT and Modbus TCP device sources, AAS sources and Lua
transformations, and
writes the results to Property sinks. With `events.source: feed`, changes
to an AIMC or an AID take effect within seconds through the event feed of
BaSyx Go; otherwise at the next resync (`events.resync`). OPC UA,
registries, the MQTT, AMQP and Kafka event sources, the admin API and OIDC
follow in the later milestones,
tracked in [#1](https://github.com/eclipse-basyx/basyx-datalink/issues/1).

## Try It

The PM-200 demo shell of BaSyx Studio's asset interfaces app runs with
BaSyx Go, Mosquitto and a simulator of the power meter:

```bash
docker compose --file examples/pm-200/docker-compose.yml up --build
```

BaSyx Go serves the shell at `http://localhost:18181`. The values of the
submodel `urn:studio:test:sm:asset-interfaces:operational-data` change as
DataLink writes them: power and energy from MQTT, the average voltage and
its imbalance computed in Lua from three HTTP readings, and the currents
and the frequency from Modbus TCP registers. The OPC UA mapping of the demo
is reported as not supported yet.

[examples/pm-200/datalink.yaml](examples/pm-200/datalink.yaml) is a
complete configuration.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities as described in
[SECURITY.md](SECURITY.md).

## License

DataLink is licensed under the [MIT License](LICENSE), see
[NOTICE.md](NOTICE.md).
