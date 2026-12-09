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

DataLink is in its design phase. The [design document](docs/design.md)
describes how it runs the mappings, how it is configured, and how it is
built in four milestones. The scope and the milestones are tracked in
[#1](https://github.com/eclipse-basyx/basyx-datalink/issues/1).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Report vulnerabilities as described in
[SECURITY.md](SECURITY.md).

## License

DataLink is licensed under the [MIT License](LICENSE), see
[NOTICE.md](NOTICE.md).
