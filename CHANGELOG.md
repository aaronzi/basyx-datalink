<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Changelog

## Unreleased

* Read OPC UA device sources (`opc.tcp`, without security): observable
  properties through one subscription per server, others polled. The
  PM-200 demo runs its OPC UA mapping.
* Read Modbus TCP device sources: coils, discrete inputs, holding and input
  registers, decoded by `modv_type` and the byte and word order. A device
  that fails is retried with backoff from one second to 30 seconds. The
  PM-200 demo runs its Modbus mapping.
* Apply changes to AIMCs and AIDs within seconds from the event feed of
  BaSyx Go (`events.source: feed`; BaSyx Go needs
  `BASYX_EVENTING_FEED_ENABLED=true`). Without it, changes take effect at
  each resync.
* Run AIMC 2.0 mappings from one submodel repository: HTTP and MQTT device
  sources from AID 1.2, AAS sources, Lua transformations in a sandbox, and
  value writes to Property sinks.
* Connect to devices only through an allowlist, and use device credentials
  from environment variables or files, bound to an AID security scheme and
  an origin
* Add the PM-200 demo with Docker Compose
* Add the design of DataLink ([docs/design.md](docs/design.md))
* Add README.md, SECURITY.md, NOTICE.md, CONTRIBUTING.md and
  CODE_OF_CONDUCT.md
* Add REUSE-compliant copyright and license headers, the REUSE check and
  Dependabot
