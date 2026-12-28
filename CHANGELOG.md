<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Changelog

## 0.5.0 (2026-12-28)

DataLink can stop using a reading when its publisher falls silent, even
if the connection stays up. The mappings API shows which inputs a result
depends on and what DataLink last wrote.

### Upgrading from 0.4.1

The new settings need no changes to AIDs or AIMCs. The new limits and
the DataQuality submodel are off by default. Check these changes even
with the defaults.

* If a device read fails, DataLink suppresses results that depend on that
  input, even when Lua supplies a default. This also applies to
  `POST /dry-run`. If DataLink cannot tell which inputs a Lua result uses,
  it treats all inputs as dependencies. Test mappings that must keep
  updating other outputs during a failure. See
  [Output observations](docs/design.md#output-observations).
* A change to an input can cancel a pending unordered device command
  that used it, even when Lua returns no replacement. An ordered device
  sequence without Lua needs all its inputs. A failure can stop the
  remaining steps, including a reset. A send already in flight can finish.

### New

* `opcua.queueSize` sets how many changes DataLink asks the OPC UA server
  to keep per monitored item (#102). The default is 1. The server can
  revise the request. To queue changes after they reach DataLink, set
  [ordered delivery](docs/design.md#ordered-delivery-to-aas-properties)
  separately. See [Polling and Push](docs/design.md#polling-and-push).
* The [mappings API](docs/design.md#source-observations) reports receipt
  time and, for OPC UA, the source and server timestamps when available,
  status code and severity (#93). A failed read appears in
  `sourceFailures` and leaves the last usable reading intact. The new
  `outputs` field separates the current decision from pending and
  completed writes (#95).
* Set [freshness](docs/design.md#source-freshness) per source in YAML
  (#94). `maxSilence` limits the time between observations, including
  repeated values. `maxSourceAge` requires a device timestamp. For
  periodic plain MQTT messages, use `maxSilence` alone. A source that
  reports only changes can stay quiet while healthy. An expired input
  blocks dependent outputs until a usable reading arrives.
* Set `outputPolicy` per sink to require Good quality (`requireGood`) or
  limit the time between the oldest and newest input timestamps
  (`maxInputSkew`) (#95). Only OPC UA supplies native quality. A missing
  timestamp blocks an output with a skew limit.
* An optional [DataQuality submodel](docs/data-quality.md) lets AAS
  clients read a copy of a value with its quality and expiry information
  (#96). This is a provisional BaSyx template. Provision a separate
  submodel in a fixed repository and bind each entry to a mapping,
  sink and target Property. Protect the copy as tightly as the original
  before setting `dataQuality.allowValueCopy` to `true`. See the
  [deployment steps](docs/data-quality.md#datalink-deployment).

### Fixes

* Lua timeout errors distinguish the execution deadline from the
  worker response deadline (#112). The latter used to blame a library
  function and report half the actual limit. The error now gives the
  round trip, whether DataLink ended the worker and, when available,
  worker elapsed and CPU times. See
  [Observability](docs/design.md#observability).
* When workers run Lua transformations, the main process releases its
  copy of the compiled code after checking the mapping (#90). See the
  [memory measurements](docs/design.md#lua-memory-with-1000-mappings).

## 0.4.1 (2026-12-23)

DataLink's memory no longer grows over hours, and more OPC UA servers accept
its anonymous sessions.

### Fixes

* The memory of the container no longer grows over hours (#81). With
  transparent huge pages, Linux took back memory that DataLink had already
  released. The image now sets `GODEBUG=disablethp=1`. If you run the binary
  without the image, or set `GODEBUG` yourself, add it. In tests over eight
  hours with 1,000 mappings and 1,000 updates per second, the memory stayed
  flat. See [Memory](docs/design.md#memory) for what to expect and which
  container limit to set.
* Some OPC UA servers refused anonymous sessions with
  `BadIdentityTokenInvalid`, because DataLink did not send the policy ID the
  server announces. This blocked browsing and reading (#87).

## 0.4.0 (2026-12-22)

DataLink connects to MQTT devices over TLS, delivers the values of
selected mappings in order, and limits the memory of Lua transformations.
It reconnects to MQTT brokers within seconds.

### Upgrading from 0.3.0

Lua transformations now run in worker processes with a memory limit. If
your mappings have transformations, check these before you upgrade:

* On Linux, a transformation that needs more than `lua.memoryLimitMiB`
  (128) makes its mapping `failing`. The memory for its source values
  counts too. Raise the limit if a mapping needs more.
* The container needs memory for the workers. Each can take
  `lua.memoryLimitMiB` and about 30 MiB. With the defaults and 4 or more
  CPUs, that is up to about 630 MiB on top of DataLink's own memory. For a
  small container, lower `lua.memoryLimitMiB` (at least 16) and
  `lua.workers`. DataLink's process metrics do not include the workers, so
  watch the memory of the container.
* At most `lua.workers` transformations run at the same time, by default
  the number of CPUs and at most 4. The others wait, which does not count
  towards `lua.timeout`.
* A transformation that returns more than 4 MiB is an error.
* In our benchmark, a small transformation takes 57 µs instead of 27 µs,
  and about 0.9 ms with a source value of 1 MiB.

See [Transformations](docs/design.md#transformations).

### Fixes

* After a broker outage, DataLink could wait up to 10 minutes before it
  tried the broker again, and missed the messages of that time. Device
  brokers and the MQTT event source now wait one to five seconds between
  attempts (#79). They also ping every 10 seconds instead of 30, to notice
  a broker that vanished. Each failed attempt logs a warning, so a long
  outage logs more than before.
* A Lua transformation that allocated without end could stop DataLink and
  with it all mappings. On Linux, only its own mapping fails now (#82). On
  other systems there is no memory limit, and DataLink warns at the start.
* If the allowlist names a host with several addresses, one that does not
  answer no longer keeps DataLink from trying the others (#79).
* With Kubernetes Leases, a replica that takes over a mapping reads the
  AAS first and normally does not write a value again that is already
  there (#74). If the read fails or takes too long, it writes as before.

### New

* MQTT devices over TLS (#80): the AID `base` can be `mqtts://`, on port
  8883 by default. `devices.mqtt.ca` names the CAs to trust instead of the
  system's, and `devices.mqtt.certificates` the client certificate for a
  broker. Every AID interface with that broker's origin uses the
  certificate. The certificate and the host name of the broker are always
  checked. See [MQTT over TLS](docs/design.md#mqtt-over-tls).
* Ordered delivery (#65): `aas.writes.queues` gives a mapping with AAS
  Property sinks a queue of a fixed size, so that it writes the values one
  by one in the order of arrival. The key is the AIMC ID with the position
  of the mapping, such as `urn:example:aimc#0`, so check it when you add,
  remove or reorder mappings. A full queue drops incoming values and counts
  them in `datalink_queue_overflows_total`. The queue is lost when DataLink
  restarts, the mapping changes or another replica takes it over. By
  default DataLink still writes only the latest value. See
  [Ordered delivery](docs/design.md#ordered-delivery-to-aas-properties).
* New metrics count the values that were replaced before they were written
  and the writes that the rate limit delayed. They also show how many
  writes still wait and for how long (#64). See
  [Observability](docs/design.md#observability). `GET /mappings` gives
  `queued` and `oldest` for a mapping with a queue.
* The repository has [benchmarks](benchmarks/README.md) that compare
  DataLink with other mappers when writing to BaSyx Go.

### Known issues

* DataLink's memory use grew by 27 to 56% in hour-long runs at
  1,000 updates per second, measured on a build before this release. The
  cause is not known yet (#81).

## 0.3.0 (2026-12-21)

DataLink adds seven device protocols and Sparkplug B over MQTT.
The [protocol table](README.md#supported-protocols) lists the read and
write operations for each one.

### Upgrading from 0.2.0

Device writes remain off by default. If you already allow writes in
`devices.writes.allow`, review the mappings that use AAS values as inputs.

* A mapping can now forward a value another mapping wrote to the AAS,
  even across AIMCs. For example, one mapping can store a sensor reading
  in the AAS and another can use it to control a fan (#50).
* DataLink checks whether a write would feed back to its AAS source.
  It treats all interfaces of one AID as the same asset for this check.
  It blocks detected loops on the same replica. If you run multiple
  replicas, check for [loops across AIMCs](docs/writing-to-assets.md#loops)
  before upgrading.
* Within one AIMC, DataLink now flags cycles through the same HTTP URL
  or MQTT broker and topic even when the read and write use separate
  property definitions. Affected mappings are invalid at startup.
  The duplicate sink check for HTTP and ordinary MQTT still compares
  AID property definitions.

### Device protocols

* BACnet/IP (#43) supports polling, change-of-value subscriptions and
  scalar `WriteProperty` requests. Specify the host directly or map
  device IDs to UDP peers in `devices.bacnet`.
* CAN (#45) reads Classical CAN and CAN FD signals through Linux
  SocketCAN or socketcand over TCP. Configure routes in `devices.can`.
  Each write sets one signal in a complete frame template. A result of
  `sent` confirms submission to the socket. Neither transport confirms
  delivery to the device.
* EtherNet/IP (#47) reads and writes Logix tags and CIP attributes
  through explicit messaging, optionally via a backplane slot.
* IO-Link (#44) polls input process data and parameters through the
  master's REST API. It decodes byte and bit ranges, enumerations and
  nested properties. Writes to output process data or parameters must
  cover the whole payload. IO-Link over PROFINET is unsupported.
* MTConnect (#49) is read-only. DataLink polls the agent's XML
  `/current` snapshot by data item ID and skips unavailable observations.
* Siemens S7 (#46) polls absolute addresses and writes individual bits
  or scalar values.
* SNMP (#42) polls OIDs with `GET` and writes with `SET` over SNMPv1 or
  SNMPv2c. Configure the community string in the credential binding's
  `key` for `psk`. With `nosec`, DataLink sends `public`. Traps and
  SNMPv3 are unsupported.
* Sparkplug B (#48) reads MQTT device metrics by name or by an alias
  learned from `DBIRTH`. Commands publish one named metric to `DCMD`
  with QoS 0 and retain off.

EtherNet/IP, MTConnect and Siemens S7 use BaSyx extensions to AID 1.2.
See [device configuration](docs/design.md#configuration) and
[writing to assets](docs/writing-to-assets.md#writes-per-binding).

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
