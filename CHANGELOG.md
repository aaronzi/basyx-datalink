<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Changelog

## Unreleased

* Add the first slice of the admin API: `POST /browse` lists the objects
  and variables below a node of an OPC UA server, with the href, browse
  path, access and AID type of each variable, for Studio. It needs a static bearer token of at
  least 16 characters (`admin.token`, from an environment variable or a
  file); without one the API is off. It listens on `admin.listen`
  (`:8081`). The OpenAPI description is served at `GET /openapi.yaml`.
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
