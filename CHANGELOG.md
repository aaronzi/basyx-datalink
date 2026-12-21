<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Changelog

## Unreleased

* Read and write scalar CAN signals with AID 1.2 over Linux SocketCAN or
  socketcand over TCP. Configure routes in `devices.can` and supply complete
  frame templates for permitted writes (#45).

* Poll and write Logix tags and CIP attributes over EtherNet/IP with
  explicit messaging, optionally routed through a backplane slot (#47).

* Read scalar MTConnect data items by ID from the agent's XML
  `/current` snapshot. Skip unavailable observations (#49).

* Poll absolute Siemens S7 addresses and write scalar values through
  the BaSyx AID extension when `devices.writes.allow` permits it (#46).

* Read Sparkplug B device metrics over MQTT by name or DBIRTH alias.
  Publish named DCMD metrics when `devices.writes.allow` permits the
  interface (#48).

* Read BACnet/IP properties by polling or change-of-value subscription.
  Write scalar properties with WriteProperty when `devices.writes.allow`
  permits the interface. Map device IDs to UDP peers in `devices.bacnet`
  or give the host directly (#43).

* IO-Link devices (AID 1.2): a source reads a device's input process data
  or a parameter through the REST API of its IO-Link master (JSON
  Integration for IO-Link) and is polled, and a device sink writes its
  output process data or a parameter when `devices.writes.allow` allows
  the interface. The datapoint is decoded by `iolv_type`, the byte and bit
  offsets and lengths and `iolv_enumeratedValues`, and nested properties
  by `iolv_payloadMapping`. A sink must write the whole payload. IO-Link
  over PROFINET is not supported (#44).
* SNMP devices (AID 1.2): a source reads an OID with GET over SNMPv1 or
  SNMPv2c and is polled, and a device sink sets it with SET when
  `devices.writes.allow` allows the interface. The community string is
  the new `key` of the credential binding of the property's `psk` scheme;
  with `nosec`, DataLink sends `public`. Traps and SNMPv3 are not
  supported (#42).
* A write plan passes on a value that another mapping, of the same or
  another AIMC, wrote to the AAS, unless the plan's device sinks lead
  back to that element through the plans running on the replica. Before,
  it refused every value DataLink had written, also in a chain without a
  cycle, such as a sensor's value written to the AAS by one AIMC and to a
  fan by another (#50). A device sink also leads back to what the
  sources of its asset's AID read, over any interface, since a device may
  report what it was sent under another address, such as a state and a
  command topic. So a chain between two datapoints of one AID is still
  held back. A loop through the AAS that runs through a plan on another
  replica is no longer stopped, which the old check did whenever the AAS
  write was this replica's.
* The loop checks name an HTTP property by its URL and an MQTT property
  by its broker and topic, as they name Modbus registers and OPC UA nodes
  by their address. The property definitions that read and write one URL
  or topic are one node, so mappings of one AIMC that read and write it in
  a cycle are invalid, with a loop finding. Before, they ran and the
  write plan was failing with the result `loop` on each value it got
  back. The check of two sinks that write the same property still
  compares HTTP and MQTT properties as AID elements.

## 0.2.0 (2026-12-17)

DataLink writes values to assets, from the AAS or from other devices; see
[Writing to Assets](docs/writing-to-assets.md).

* A mapping whose sinks are AID property definitions writes its results
  to the device: HTTP PUT, POST or PATCH, MQTT publish, Modbus functions
  05, 06, 15 and 16, and the OPC UA Write service. Writes are off until
  `devices.writes.allow` names the AID interface, the device's origin, and
  the submodels that may drive it. AAS sources of such mappings follow
  update events, so they need `events.source`. The values at a write
  plan's start are taken without sending them. After that, a mapping
  whose Sinks list has `orderRelevant` false writes only the values that
  changed. Otherwise, and that is the default without `orderRelevant`, it
  writes all its sinks in order on each change, and a refused or unknown
  write ends the sequence. A failed write is retried with backoff, except
  an HTTP POST or PATCH that may have reached the device, which counts as
  unknown. `devices.writes.maxPerSecond` (10) limits each device endpoint.
* `GET /mappings` lists the state of each device sink (`deviceSinks`), and
  `POST /dry-run` takes the values of AAS sources (`values`) and gives the
  request each device sink would send, without sending it. The admin API
  is 0.7.0.
* The metric `datalink_device_writes_total{endpoint,result}` counts device
  writes, with the same `endpoint` as `datalink_reads_total`, and each one
  is logged at info level with its value.
* The `endpoint` label of `datalink_reads_total` leaves out Modbus's
  default port 502, as it does for the other protocols:
  `modbus+tcp://pm-200.local:502` is now `modbus+tcp://pm-200.local`.
  Dashboards and alerts that filter on the old value need the new one.
* NaN and infinity from a device without a type in the AID show as text in
  `POST /dry-run` and `POST /read`, as they already did in
  `GET /mappings`, instead of an empty answer.

## 0.1.0 (2026-12-16)

The first release. DataLink runs the mappings of AIMC 2.0 submodels and
writes their results to the AAS. The [design](docs/design.md) describes
each part.

* DataLink finds the AIMC submodels in one submodel repository
  (`aas.submodelRepository`) or through an AAS registry, a submodel
  registry or both (`aas.aasRegistry`, `aas.submodelRegistry`). With
  registries, it reads and writes each submodel at the endpoint of its
  descriptor, and only at origins in `aas.origins`, by default those of the
  registries. BaSyx Go needs `aas.submodelRegistry`, since the descriptors
  in its shells have no semantic ID. An AIMC whose submodels are on a
  server that can not be reached keeps its running plans.
* Changes to an AIMC or an AID take effect within seconds with
  `events.source`: `feed` reads BaSyx Go's event feed (BaSyx Go needs
  `BASYX_EVENTING_FEED_ENABLED=true`; with registries, `events.feed.url` is
  required), and `mqtt`, `amqp` or `kafka` follow the broker BaSyx Go
  publishes to. AMQP 1.0 needs a queue of DataLink's own; Kafka is read on
  all partitions without a consumer group. MQTT and AMQP run a full
  discovery on each connection, Kafka when the offsets of a partition
  skip. Without an event source, changes take effect at each resync
  (`events.resync`).
* Sources are HTTP, MQTT, Modbus TCP and OPC UA devices described by AID
  1.2, and AAS elements. Modbus reads coils, discrete inputs, holding and
  input registers, decoded by `modv_type` and the byte and word order. OPC
  UA reads observable properties through one subscription per server and
  polls the others. Lua transformations run in a sandbox (`lua`). Results
  are written to Property sinks, coalesced and limited by
  `aas.writes.maxPerSecond`.
* Sources with the same endpoint, form, credential and interval cause one
  request per tick. After three failed reads in a row, an HTTP or OPC UA
  device is left alone for a backoff from one to 30 seconds, and its
  plans' reads fail at once with the last error. A failed Modbus device is
  retried with the same backoff.
* DataLink connects to devices only through the allowlist (`allowlist`),
  with credentials bound to an AID security scheme and an origin
  (`credentials`).
* OPC UA interfaces can use security: `uav_channelsec` sets the security
  mode and policy (`Basic256Sha256`, `Aes128_Sha256_RsaOaep` or
  `Aes256_Sha256_RsaPss`), and `uav_authentication` with
  `uav_userIdentityToken` `username` logs in with a credential binding
  whose origin is `opc.tcp://host:port`. DataLink's application
  certificate and RSA key go in `opcua.certificate` and `key`, the server
  certificates or CAs to trust in `opcua.trust`. A server certificate must
  name the host DataLink connects to. A user name login needs
  `SignAndEncrypt`.
* Toward the AAS servers, DataLink authenticates with OIDC client
  credentials (`aas.auth.oidc`): `tokenUrl`, `clientId` and `clientSecret`
  (`client_secret_basic`), or `clientKey` with `keyId` instead of the
  secret (`private_key_jwt`; Keycloak 26 needs `assertionAudience` set to
  the issuer), or neither, so the client certificate of `aas.tls`
  authenticates it (`tls_client_auth`, RFC 8705). `scopes`, `audience`
  (Auth0) and `resource` (ADFS, RFC 8707) go to the token endpoint if set.
  An Auth0 application may default to `client_secret_post`, which DataLink
  does not send. Keycloak and Ory Hydra are tested. The token goes only to
  the origins of the configured registries, repository, event feed and
  `aas.origins`. After a 401, DataLink fetches a new token, with a growing
  wait if the new one is refused too.
* `aas.tls.certificate` and `key` are a client certificate toward the AAS
  servers, the event feed and the identity provider, and `aas.tls.ca` names
  the CAs to trust instead of the system's. `ca`, `certificate` and `key`
  under `events.mqtt`, `events.amqp` and `events.kafka` do the same toward
  the brokers. Certificates and keys are read for every connection, so a
  renewed certificate needs no restart, unless a server enforces
  certificate-bound tokens.
* Secrets come from environment variables, files such as mounted
  Kubernetes secrets, or a KV version 2 engine of HashiCorp Vault or
  OpenBao: `{ vault: { path, key } }` wherever `env` or `file` is allowed,
  with `vault.address` and a token or a Kubernetes login. DataLink reads a
  secret again after a minute and keeps the last value while Vault can not
  be reached.
* The admin API (0.6.0) listens on `admin.listen` (`:8081`; `""` turns it
  off) and describes itself at `GET /openapi.yaml`. `GET /healthz` and
  `GET /readyz` need no token. `GET /mappings` and `GET /mappings/{id}`
  give the state of each plan with the last value of each source and sink,
  and `POST /reload` runs a full discovery. For Studio, `POST /browse`
  lists the nodes below a node of an OPC UA server, or the topics an MQTT
  broker delivers under `filter` within 5 seconds, for a `base` or for
  `interface`, a reference to an interface of a stored AID whose security
  it then uses. `POST /read` reads a property of a stored AID once, and
  `POST /dry-run` evaluates a mapping configuration once and gives what it
  would write, without writing or reading AAS sources. Answers contain no
  addresses a device name resolved to.
* Admin API callers need an access token of the OIDC issuer in
  `admin.oidc` (`issuer`, `audience`, and optionally `jwksUrl` and
  `rolesClaim`, `realm_access.roles` by default) with the role
  `datalink-viewer`, `datalink-operator` or `datalink-device` for the call,
  or the static `admin.token`, which has every role and can not be combined
  with `admin.oidc`. A dry run runs the caller's Lua, so give
  `datalink-device` only to those who may write AIMC submodels. Refused
  requests are logged at info level with the route, status and reason, and
  for a missing role the roles the token has. Tokens are not logged.
* DataLink serves Prometheus metrics at `GET /metrics` on the port in
  `metrics.listen`, without a token, and sends traces over OTLP/HTTP to
  `traces.endpoint`: a span per evaluation, with its reads as events, and a
  span per write. Both are off by default. The `OTEL_` variables set
  headers, certificates, the sampler and resource attributes.
* Replicas can share the AIMCs: with `replicas.lease: kubernetes`, each
  replica holds a Kubernetes Lease in its namespace and runs the AIMCs it
  owns by a rendezvous hash over the live replicas of `replicas.group`.
  When a replica stops, the others take its AIMCs within 7.5 seconds;
  when it crashes, within about 30. Each installation in a namespace needs
  its own group. A new pod's share waits 15 to 20 seconds, until the
  others have stopped it. The service account needs list, create, patch
  and delete on Leases. `readyz` is ready only while the replica counts
  itself live. Every replica needs all events, so `events.source: amqp`
  and a set `events.mqtt.clientId` are refused with it.
  `aas.writes.maxPerSecond` and device connections count per replica, and
  `POST /reload` acts on the replica that answers. The default, `none`,
  runs every AIMC on one replica.
* The image `eclipsebasyx/datalink` is published for amd64, arm64 and
  arm/v7, signed with cosign, with an SBOM and build provenance. The README
  says how to verify it.
* The PM-200 demo runs DataLink with BaSyx Go, Mosquitto and a simulator in
  Docker Compose.
