<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Design

This document describes how BaSyx DataLink runs the mappings of IDTA 02027
*Asset Interfaces Mapping Configuration* (AIMC) 2.0 against assets described
by IDTA 02017 *Asset Interfaces Description* (AID) 1.2: how it finds and
reads the two submodels, how a mapping configuration becomes running code,
where the boundaries of trust are, and in which order we build it.

The scope, the milestones and the acceptance criteria are in
[#1][issue]. This document turns them into the decisions the code relies on.
[Changes to the Plan in #1](#changes-to-the-plan-in-1) lists the places
where it deviates from the issue.

## Contents

* [Goals and Non-goals](#goals-and-non-goals)
* [Terms](#terms)
* [Overview](#overview)
* [Configuration](#configuration)
* [From Submodels to Mappings](#from-submodels-to-mappings)
* [Runtime](#runtime)
* [Transformations](#transformations)
* [Writing Values](#writing-values)
* [Reconfiguration](#reconfiguration)
* [Errors and Status](#errors-and-status)
* [Security](#security)
* [Scaling](#scaling)
* [Admin API](#admin-api)
* [Observability](#observability)
* [Packages](#packages)
* [Dependencies](#dependencies)
* [Testing](#testing)
* [Milestones](#milestones)
* [Changes to the Plan in #1](#changes-to-the-plan-in-1)
* [Open Questions](#open-questions)

## Goals and Non-goals

Goals:

* The two standard submodels are the whole configuration of the mappings.
  Whatever BaSyx Studio's asset interfaces app writes, DataLink runs, and
  nothing about a mapping is configured anywhere else. DataLink's own
  configuration covers only where the AAS servers are, how to reach them,
  which networks it may connect to, where the device credentials come
  from and operational limits on delivery, source freshness and optional publication of output evidence.
* One mapping fails alone. An unreachable endpoint, a Lua error or an
  invalid reference stops only the mapping it belongs to, and the admin API
  and the metrics show it.
* Content does not choose where DataLink connects without an operator's
  consent. Device addresses come from AAS content, so every outbound
  connection is checked against an allowlist from DataLink's configuration
  (see [Security](#security)).
* Changes to an AIMC, or to an AID it uses, take effect without a restart,
  and only the affected mappings restart.
* One static binary, stateless replicas, no database of its own.

Goals after the MVP:

* Writing from the AAS back to the asset: AAS to HTTP, MQTT and the other
  bindings, with AID properties and actions as sinks. #1 lists this as a
  non-goal. [Writing to Assets](writing-to-assets.md) is its design: which
  values may be written, by whom, and how a write that the device refuses
  is reported. Property sinks are implemented; actions wait for an AID
  version that defines them.

Non-goals (in line with #1):

* Stateful transformations and durable replay.
* AID 1.0 and 1.1, AIMC 1.0. Studio converts AIMC 1.0 to 2.0.
* A UI. BaSyx Studio is the UI.
* Protocols beyond HTTP, MTConnect, MQTT, Modbus TCP, OPC UA, CAN, EtherNet/IP, Siemens S7, BACnet/IP, SNMP and IO-Link
  through a master's REST API. SNMP traps and SNMPv3. IO-Link over
  PROFINET.

## Terms

* **Mapping configuration**, or **mapping**: one `MappingConfiguration` of an
  AIMC submodel. It has N sources, an optional transformation and M sinks.
* **Source**: a `ReferenceElement` in `Sources` pointing to any submodel
  element, usually an AID property definition, with a `SourceId` and an
  optional `PollingInterval`.
* **Sink**: a `ReferenceElement` in `Sinks` pointing to the submodel element
  that receives the value, with a `SinkId`.
* **Device source**: a source that points to an AID property definition.
  DataLink reads it from the asset.
* **AAS source**: a source that points to any other element. DataLink reads
  its value from the AAS server.
* **Plan**: the compiled, immutable form of one mapping, with every reference
  resolved (see [From Submodels to Mappings](#from-submodels-to-mappings)).
* **Fingerprint**: a hash over everything a plan was compiled from.
* **Endpoint**: what DataLink connects to for a device source: the binding,
  the address and the credential, such as an MQTT broker with one user or an
  HTTP origin with one basic credential.

## Overview

```
              AAS registry, submodel registry, repositories
                 │ discovery and reads          ▲ PATCH …/$value
                 ▼                              │
   ┌─────────────────────────────────────────────────────────────┐
   │ DataLink                                                    │
   │                                                             │
   │  discovery ──► compiler ──► plans ──► supervisor            │
   │      ▲          (AIMC, AID,            │ one runner per plan│
   │      │           references)           ▼                    │
   │  event source                   ┌─────────────┐             │
   │  (feed, MQTT,                   │ runner      │──► writer ──┼──►
   │   AMQP, Kafka)                  │ last values │             │
   │                                 │ Lua         │             │
   │                                 └─────▲───────┘             │
   │                                       │ values              │
   │                      endpoint pool (HTTP, MQTT, Modbus,     │
   │                      OPC UA, SNMP, IO-Link, AAS)            │
   │                      through allowlist                      │
   └───────────────────────────────────────┼─────────────────────┘
                                           ▼
                                        assets
```

At startup DataLink discovers the AIMC submodels, compiles each mapping into
a plan and starts one runner per plan. A runner keeps the last value of each
source. Whenever a source delivers a value, it evaluates the mapping and hands
the results to the writer. The endpoint pool owns the connections to the
assets and shares them between runners. The event source reports changes to
submodels, and the supervisor recompiles and restarts the plans they affect.

## Configuration

DataLink reads one YAML file, like the BaSyx Go components. Each scalar
setting can be overridden by an environment variable with the prefix
`DATALINK_` (for example `DATALINK_POLLING_DEFAULT=5s`). Lists such as the
allowlist and the credential bindings live only in the file.

```yaml
aas:
  # Where the AIMC submodels are found (see Discovery). Either registries,
  # one or both, or one repository.
  aasRegistry: https://aas.example.com/aas-registry
  submodelRegistry: https://aas.example.com/sm-registry
  # submodelRepository: https://aas.example.com/submodels
  # Origins DataLink may send its AAS credentials to. Endpoints from
  # descriptors outside these origins are refused. Without this list, the
  # origins of the registries.
  origins:
    - https://aas.example.com
  # For the AAS servers, the event feed and the identity provider.
  # tls:
  #   # Instead of the system's CAs, also for the identity provider, so it
  #   # must hold the provider's CA too, such as a public one.
  #   ca: /etc/datalink/aas-ca.pem
  #   certificate: /etc/datalink/tls/tls.crt  # client certificate (mTLS)
  #   key: /etc/datalink/tls/tls.key
  auth:
    oidc:
      tokenUrl: https://login.example.com/realms/basyx/protocol/openid-connect/token
      clientId: datalink
      clientSecret:
        file: /run/secrets/datalink-client-secret
      # Or, instead of the secret, a key that signs an assertion
      # (private_key_jwt), with its kid at the provider:
      # clientKey: { file: /run/secrets/datalink-key.pem }
      # keyId: datalink-1
      # assertionAudience: https://login.example.com/realms/basyx  # Keycloak 26
      # Or neither, and aas.tls.certificate authenticates DataLink
      # (tls_client_auth, RFC 8705).
      # Only if the identity provider asks for them:
      # scopes: [aas]                          # Entra ID: [api://<app>/.default]
      # audience: https://aas.example.com/api  # Auth0
      # resource: urn:basyx:aas                # ADFS (RFC 8707)
  writes:
    maxPerSecond: 50
    # Optional FIFO capacity by mapping ID, only for AAS Property sinks
    # queues:
    #   "urn:example:sm:pm-200:aimc#1": 512

polling:
  default: 10s     # when neither the source nor the mapping sets one
  minimum: 100ms   # lower intervals from content are raised to this

allowlist:          # outbound connections to assets; empty denies all
  - 10.20.0.0/16
  - host: broker.plant.example.com
    ports: [8883]

credentials:
  - aid: urn:example:sm:pm-200:aid
    interface: InterfaceHTTP
    scheme: basic_sc
    origin: http://pm-200.plant.example.com:8080
    username: { env: PM200_USER }
    password: { file: /run/secrets/pm200-password }   # such as a mounted Kubernetes secret
    # password: { vault: { path: datalink/pm-200, key: password } }   # from vault below
  - aid: urn:example:sm:switch-7:aid
    interface: InterfaceSNMP
    scheme: psk_sc
    origin: snmp://switch-7.plant.example.com
    key: { env: SWITCH7_COMMUNITY }   # the community string of a psk scheme

devices:
  # Optional BACnet device instance to UDP peer. The allowlist still applies.
  bacnet:
    "1234": hvac.plant.example.com:47808
  mqtt:             # for brokers with an mqtts:// base
    ca: /etc/datalink/plant-ca.pem   # PEM, CAs to trust instead of the system's
    certificates:   # client certificates (mTLS), each only for its broker
      - origin: mqtts://broker.plant.example.com   # port 8883 by default
        certificate: /etc/datalink/device-tls/tls.crt
        key: /etc/datalink/device-tls/tls.key
  writes:           # off until allow names an AID interface; see writing-to-assets.md
    maxPerSecond: 10   # per device endpoint
    allow:
      - aid: urn:example:sm:pm-200:aid
        interface: InterfaceModbus
        origin: modbus+tcp://pm-200.plant.example.com:502
        properties: [setpoint]                    # all of the interface if left out
        from: [urn:example:sm:pm-200:setpoints]   # submodels that may drive them

vault:               # for secrets with a vault reference
  address: https://vault.example.com:8200
  mount: secret      # the KV version 2 engine, the default
  # ca: /etc/datalink/vault-ca.pem   # the CAs for address, if not the system's
  kubernetes:
    role: datalink   # logs in with the pod's service account token
  # token: { file: /vault/token }   # instead, a token such as Vault Agent keeps

opcua:
  queueSize: 1      # requested values per monitored item
  # The following files are for interfaces with a security policy.
  certificate: /etc/datalink/opcua.crt   # DataLink's application certificate, with its URI
  key: /etc/datalink/opcua.key           # its RSA key
  trust: /etc/datalink/opcua-trust.pem   # server certificates and CAs to trust

events:
  source: feed      # feed | mqtt | amqp | kafka | none
  feed:
    url: https://aas.example.com   # API base of the BaSyx Go service
    interval: 2s
  mqtt:             # the broker of BASYX_EVENTING_SINKS=mqtt
    broker: mqtts://broker.example.com   # or tls://; port 1883 or 8883 by default
    topicPrefix: basyx              # BASYX_EVENTING_TOPIC_PREFIX
    username: { env: DATALINK_MQTT_USER }
    password: { file: /run/secrets/datalink-mqtt-password }
    # clientId: datalink-<random> by default, must be unique per instance
    # ca: /etc/datalink/broker-ca.pem   # PEM, CAs to trust instead of the system's
    # certificate: /etc/datalink/broker-tls/tls.crt   # client certificate (mTLS)
    # key: /etc/datalink/broker-tls/tls.key
  amqp:             # the broker of BASYX_EVENTING_SINKS=amqp
    broker: amqps://rabbitmq.example.com   # port 5672 or 5671 by default
    address: /queues/datalink.events       # DataLink's own queue
    # hostName: vhost:basyx
    username: { env: DATALINK_AMQP_USER }
    password: { file: /run/secrets/datalink-amqp-password }
    # ca: /etc/datalink/broker-ca.pem
    # certificate: /etc/datalink/broker-tls/tls.crt
    # key: /etc/datalink/broker-tls/tls.key
  kafka:            # the cluster of BASYX_EVENTING_SINKS=kafka
    brokers: [kafka-1.example.com:9093, kafka-2.example.com:9093]
    topic: basyx.events
    tls: true
    sasl: SCRAM-SHA-512   # PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512; none if empty
    username: { env: DATALINK_KAFKA_USER }
    password: { file: /run/secrets/datalink-kafka-password }
    # ca: /etc/datalink/broker-ca.pem   # needs tls
    # certificate: /etc/datalink/broker-tls/tls.crt   # needs tls
    # key: /etc/datalink/broker-tls/tls.key
  resync: 10m       # full rediscovery as a safety net

lua:
  timeout: 100ms
  callStackSize: 256
  registryMaxSize: 65536
  workers: 4          # processes; the CPUs, at most 4, if not set
  memoryLimitMiB: 128 # of each worker, on top of what an idle one takes

admin:
  listen: :8081     # "" turns the listener off, the probes included
  oidc:
    issuer: https://keycloak.example.com/realms/basyx
    audience: datalink   # must be in the tokens' aud
    # jwksUrl: the issuer's keys, if not found by discovery at the issuer
    rolesClaim: realm_access.roles   # Keycloak's realm roles, the default
  # token: { file: /run/secrets/datalink-admin-token }   # instead of oidc, every role

replicas:           # replicas that share the AIMCs (see Scaling)
  lease: kubernetes # none (one replica, the default) or kubernetes
  group: datalink   # the replicas that share the AIMCs, the default; one per installation in a namespace

metrics:
  listen: :9090     # GET /metrics for Prometheus, without a token; "" (the default) turns it off
traces:
  endpoint: http://collector:4318/v1/traces   # OTLP/HTTP; "" (the default) turns them off
```

The file is read at startup. The milestone that adds a setting also adds
it to this example.

## From Submodels to Mappings

### Discovery

DataLink finds the AIMC submodels by their semantic ID
`https://admin-shell.io/idta/AssetInterfacesMappingConfiguration/2/0/Submodel`.
Patch versions such as 2.0.1 share it.

* With registries, DataLink lists the shell descriptors of the AAS registry
  and the descriptors of the submodel registry, either of which may be left
  out, keeps those with the AIMC semantic ID, and reads each submodel at its
  descriptor's endpoint with the package `submodel` of
  [aas-client3.2-golang][aas-client]. Part 2 has no semantic ID filter on
  the registries, so the filter runs in DataLink. A submodel can be
  registered on its own and referenced by several shells. Every semantic ID
  of its descriptors counts, but the submodel registry's descriptor decides
  the endpoint: BaSyx Go writes the descriptors in shells without the
  semantic ID and with the endpoint of the AAS repository, also for
  submodels another repository holds. A descriptor in a shell gives the
  endpoint only of a submodel the submodel registry does not list. With
  only an AAS registry, BaSyx Go's descriptors give no AIMC, and DataLink
  logs a warning. DataLink calls the first endpoint with an interface
  `SUBMODEL-3.x`, whose operations it uses are the same in 3.0 to 3.2, no
  subprotocol, an allowed origin, and no query, fragment or user info,
  which would pin every request to one resource. A submodel read at the
  endpoint must have the ID of the descriptor, and before DataLink reads or
  writes an element at an endpoint that has not served the submodel yet,
  it checks the ID with `$metadata`. A descriptor's semantic ID only
  selects which submodels to read; the submodel's own decides whether it is
  an AIMC. It remembers the endpoints until the next listing, so
  that the AAS sources and sinks of the running plans are read and written
  there too. A submodel the listing did not see, such as an AIMC created
  since, is looked up in the submodel registry. One that the registries do
  not list is treated as deleted; one they list without a usable endpoint
  is an error of the mappings that reference it.
* With one repository, DataLink calls `GetAllSubmodelsReference` with the
  semantic ID filter and `GetSubmodelByID` for each result. This is the setup of the spike and of small installations.

Endpoints from descriptors are content. DataLink calls them only if their
origin is in `aas.origins`, by default the origins of the registries, and
follows redirects only within those origins, so its AAS credentials go only
there. A descriptor that points elsewhere fails only the mappings that need
it.

AIMC submodels with the semantic ID of 1.0 are reported in the status as
unsupported and not run. Until the status exists, DataLink logs each of them
once, the same way as an invalid mapping.

DataLink lists the AIMC submodels as references (`GetAllSubmodelsReference`)
and reads each one with `GetSubmodelByID`, so that one submodel that does not
deserialize fails only its own mappings, not the listing. A submodel that the
repository refuses (403, 404, a body that does not deserialize) is an error
of the mappings that reference it. Only a failed connection, a server error,
a 401 or 407 for DataLink's own identity, a 408 or a 429 count as an outage
of that server. DataLink asks it nothing more in that discovery. The AIMCs
that need a submodel there keep their running plans, the others are applied,
and the discovery is retried with backoff from one second up to
`events.resync`. With one repository, that is every AIMC not read before the
outage. A registry that can not be listed fails the whole discovery, which
leaves all running plans as they are. So does a discovery that takes longer
than `events.resync`, such as a listing whose pages do not end. AIMC
submodels are read with `extent=withBlobValue`, also when another AIMC
references one; all other submodels without Blob values, since sink and
source submodels can hold large Blobs. Each referenced submodel is read once
per resync.

### Parsing

The AIMC submodel is parsed into a model of its mapping configurations:
`DefaultPollingInterval`, `Transformation` (a Blob with `text/plain` Lua),
and the lists `Sources` and `Sinks`. Elements are found by semantic ID first
and idShort second, as Studio's model library does. Unknown elements are
ignored.

A mapping is invalid, and reported with all its findings, if:

* a source or sink has no reference, or an empty `SourceId` or `SinkId`,
* two sources share a `SourceId`, or two sinks share a `SinkId`,
* without a transformation, the IDs of sources and sinks do not pair one to
  one,
* a reference does not resolve, or a sink is not of a kind DataLink can write
  (see [Writing Values](#writing-values)).

### Resolving References

A source or sink is a `ModelReference`. Its first key is the submodel (an
optional leading AAS key is skipped), the remaining keys are the path to the
element. DataLink turns the keys into an idShort path, using `[n]` for the
elements of a SubmodelElementList, and finds the submodel's endpoint through
the submodel registry, or the repository in the single-repository setup.

A source is a device source if the element it points to is an AID property
definition: a SubmodelElementCollection inside `InteractionMetadata/properties`
of an interface, in a submodel with an AID 1.2 semantic ID. Every other
element is an AAS source.

For a device source, the compiler takes from the AID:

* the binding, from the interface's supplemental semantic ID (HTTP, MTConnect, MQTT,
  Modbus, OPC UA, CAN, EtherNet/IP, S7, BACnet, SNMP or IO-Link; any other gives an invalid mapping),
* `EndpointMetadata`: `base`, `contentType`, `security` and the referenced
  entries of `securityDefinitions`. A form's own `security` replaces the
  endpoint's, as in WoT, if it refers to a scheme; the AID template has an
  entry without a reference in each form. Security that refers to no scheme,
  or to one that is not in `securityDefinitions`, gives an invalid mapping.
  The `base` of HTTP must be `http` or `https`, and of MQTT `mqtt` or
  `tcp`, or `mqtts` for [TLS](#mqtt-over-tls), with a host; MQTT over
  WebSocket is not supported yet.
  `base` is optional in AID 1.2, and Studio leaves it out when none is
  given. Then the `href` must be absolute, and its origin is the base,
* the property's `type`, `unit` and `observable`, and its `forms` with
  `href`, `contentType` and the binding's terms (`htv_*`, `mqv_*`, `modv_*`,
  and the OPC UA node ID form). `htv_headers` is not sent yet, so a form
  with headers gives an invalid mapping rather than requests without them.

A nested property (one under `properties` of an object property) has no
forms of its own. DataLink reads the top-level property with its form and
takes the nested value out of the result by its keys. Any other element below
a property definition, such as its `title`, is an AAS source.

The form must read the property: an HTTP form with `htv_methodName` other
than `GET`, or an MQTT form with `mqv_controlPacket` other than `subscribe`,
gives an invalid mapping. An HTTP `href` is resolved against `base` and must
keep its origin; origins are compared without default ports. An MQTT `href`
is the topic name without one leading `/`, as in Studio, so `/a/b` and
`mqtt://broker/a/b` both mean `a/b`. An absolute one must name the broker of
`base`, with TLS if `base` has it. Topic filters with `+` or `#` give an invalid
mapping, since values are delivered by topic name.

For a Sparkplug B source, set the MQTT form's `contentType` to
`application/vnd.sparkplug.b` and add a string Property `sparkplug_metric`
with the exact metric name, for example `Room/Temp`. Use a top-level
scalar and the device's `href`, for example
`spBv1.0/plant/DDATA/edge/boiler`. The subscription also needs permission
to read DBIRTH and DDEATH for that device and NBIRTH and NDEATH for its
node. DBIRTH supplies an initial value and replaces the metric's alias
and type. DDATA can carry the name, or just the alias after DBIRTH.
A death or new node birth fails the source until a new DBIRTH. Losing
the MQTT session invalidates aliases. A new subscription, including
a one-off read, can miss the birth and wait for named data or another
birth. DataLink sends no STATE or rebirth requests.

**MTConnect** is a read-only BaSyx extension of AID 1.2. Use supplemental
semantic ID `https://eclipse.dev/basyx/datalink/mtconnect`. Set
`EndpointMetadata.base` to an HTTP(S) agent URL, optionally including
the device path, without credentials, query or fragment. For example,
`https://agent.example/OKUMA` gives `GET /OKUMA/current`. The client,
allowlist, 1 MiB response limit and credentials are those of HTTP.
Use `nosec` or `basic` with a credential bound to the agent's origin.

A top-level scalar property's form has `mtconnect_dataItemId` (string)
instead of an `href`. Copy the exact ID from the agent's probe, such as
`LS1speed` for the OKUMA spindle speed. The ID selects an observation from
a shared XML snapshot. DataLink parses it once with Go's `encoding/xml`
and converts each sample or event to the property's type. For a single
condition the value is its level, such as `Fault`. Missing, repeated,
structured and `UNAVAILABLE` observations give that source an error and
no value. Other data items in the same response can still be read.
Polling can miss intermediate changes. No JSON, sequence tracking
through `/sample` or MTConnect device sinks.

**CAN** (AID 1.2, section 2.24.8 and Annex E.2) is a broadcast bus.
Use `nosec`, `application/octet-stream` and a form href such as
`can://0x123`. The endpoint base is unused. Each operator-configured
route names exactly one AID, interface and hexadecimal message ID.
No route means no access. Linux SocketCAN must see the configured bus
in DataLink's network namespace. A deployment without a CAN adapter
can set `gateway: can-gw.plant.example:29536` on a route to connect to
[socketcand](https://github.com/linux-can/socketcand/blob/master/doc/protocol.md)
over TCP on any supported OS. Also add the host and port to the network
allowlist. No discovery, bitrate changes or other bus management.
The gateway has no authentication or encryption. Use an isolated network
or a protected tunnel and restrict who can reach the daemon. A RAW
connection receives the entire bus and filters locally. Each signal
subscribes separately. A broken connection triggers a reconnect.

```yaml
devices:
  can:
    - aid: urn:example:aid
      interface: InterfaceCAN
      href: can://0x123
      bus: can0
    - aid: urn:example:aid
      interface: InterfaceCAN
      href: can://0x321
      bus: can0
      template: "aa000055"
```

By default use Classical CAN and standard IDs through 0x7ff. Higher IDs
up to 0x1fffffff use extended frames. Set `extended: true` for a low
extended ID, `fd: true` for CAN FD and `byteOrder: big` for big-endian
signals (default little). The subscription accepts data frames matching
the configured ID and format. Read once waits for the next frame.

Use byte positions as in Table 42. A scalar form has zero-based
`canv_offset` and `canv_length` (1–8 bytes). For an object, put the href
and `canv_payloadMapping` list on its form instead. Each entry points at
a direct child via `canv_referenceToProperty` and gives the same signal
terms. DataLink accepts an unsigned value, adds `canv_valueOffset` if
present and checks the result against the property type. Use 0 and 1
for Booleans. For string labels supply `canv_enumeratedValues` entries
with distinct `canv_encodedPayload` integers and `canv_decodedPayload`
strings. See [writes](writing-to-assets.md) for the frame template.

**EtherNet/IP** is a BaSyx extension of AID 1.2. Set the interface's
supplemental semantic ID to `https://eclipse.dev/basyx/datalink/ethernetip`.
Use `nosec` and restrict access to a trusted network. The protocol here
provides no authentication or encryption.

| Location | idShort | Value |
|---|---|---|
| EndpointMetadata | `base` | `enip://host[:port]`, default TCP port 44818 |
| EndpointMetadata | `enip_slot` | optional decimal 0–255 for backplane port 1, absent for direct access |
| forms | `enip_type` | the CIP scalar type below |
| forms | `enip_tag` | a Logix tag, e.g. `Temp` or `Program:Main.Line[2].Speed` |
| forms | `enip_class`, `enip_instance`, `enip_attribute` | alternative to a tag, decimal class and attribute 1–65535 and instance 0–4294967295 |

Use one top-level property per scalar, without `href`. Use a `boolean`
for BOOL, a `number` for REAL or LREAL and an `integer` or `number` for
SINT, INT, DINT, LINT, USINT, UINT, UDINT or ULINT. Integers must fit
the CIP type and the exact range −(2^53−1) to 2^53−1. Use individual
array elements with up to three decimal indices per member and no leading
zeros. A tag path can have up to 120 ASCII characters and each name up
to 40 letters, digits or underscores, starting with a letter or underscore.

Polling and [writing](writing-to-assets.md) use explicit messaging only.
Logix reads check the returned type. Get Attribute Single returns bytes
without a type identifier. Check the device manual for the exact type
before enabling a mapping. No implicit I/O, bit suffixes, structures,
whole arrays, browsing or CIP Security. Packed Logix BOOL arrays are
addressed as DWORDs, so their individual bits cannot be read or written
as BOOL. A scalar BOOL tag or BOOL member of an indexed structure is fine.

**Siemens S7** is a BaSyx extension of AID 1.2. Give the interface
the supplemental semantic ID `https://eclipse.dev/basyx/datalink/s7`.
Each extension term below is a Property. Its semantic ID is the same URI
with `#` and the name without `s7_`, for example
`https://eclipse.dev/basyx/datalink/s7#rack`. DataLink reads the idShort.

| Collection | Term | Value |
|---|---|---|
| EndpointMetadata | `base` | `s7://host[:port]`, default TCP port 102 |
| EndpointMetadata | `s7_rack`, `s7_slot` | Integers 0–7 and 0–31 respectively |
| forms | `s7_area` | String `DB` (data block), `I` (inputs), `Q` (outputs) or `M` (markers) |
| forms | `s7_db` | Integer 1–65535 for DB only |
| forms | `s7_offset` | Byte offset from zero. The last byte must fit the 24-bit bit address. |
| forms | `s7_bit` | Integer 0–7 for BOOL only |
| forms | `s7_type` | S7 type name as a string, see below |
| forms | `s7_length` | Declared capacity 1–254 for STRING only |

Use a top-level property, no `href`, and the security scheme `nosec`.
For DB1.DBD32 as a temperature, set type `number`, area `DB`, block 1,
offset 32 and S7 type `REAL`. The wire format is big-endian.

* `boolean` uses `BOOL`. DB1.DBX4.2 has offset 4 and bit 2.
* `integer` or `number` accepts `SINT`, `INT`, `DINT` (8, 16, 32 bits),
  their unsigned counterparts `USINT`, `UINT`, `UDINT`, and the unsigned
  aliases `BYTE`, `WORD`, `DWORD`.
* `number` also accepts `REAL` (32 bits) and `LREAL` (64 bits).
* `string` uses `STRING`. The offset addresses the capacity byte, followed
  by the current length and the ASCII bytes. Reserve capacity plus two bytes.
  DataLink refuses reads and writes that would split one scalar across
  multiple requests at the negotiated PDU size.

Classic S7comm over ISO-on-TCP provides no authentication or encryption.
Use a trusted, isolated network and allow only the PLC host and port.
S7-1200 and S7-1500 require PUT/GET access from remote partners. Use
standard (non-optimized) data blocks with absolute addressing. No symbolic
access, discovery or S7comm-plus. See [writes](writing-to-assets.md).

A BACnet interface (AID 1.2, section 2.24.5 and Annex B) has a base
such as `bacnet://1234` or `bacnet://.this`. The operator maps the device
instance or `.this` to a host and optional port in `devices.bacnet`.
DataLink also takes a host or IPv4 address directly, as in
`bacnet://hvac.plant.example.com`. It uses BACnet/IP over IPv4 UDP,
port 47808 by default, with `nosec`. There is no broadcast discovery or
MS/TP. Set the allowlist and write permission for the actual peer.
Only use this on a trusted network. BACnet/IP does not authenticate
the device or protect values in transit.

The href `/0,1/85` names the present value of analog input 1.
Object type and property can also be standard names, as in
`/analog-input,1/present-value`. A final index selects an array element.
DataLink resolves names to numbers for shared polls, duplicate targets
and loop checks. A source uses `ReadProperty` unless `bacv_useService`
asks for `SubscribeCOV` on a present value. A one-off read always uses
`ReadProperty`. A sink needs `WriteProperty` and an explicit wire type.

The supplemental semantic ID of the `bacv_hasDataType` collection names
the scalar, for example `http://www.w3.org/2022/bacnet#Real`. Real and
Double carry numbers, Signed and Unsigned carry integers, Boolean carries
a boolean and String carries text. Enumerated carries an integer unless
`bacv_hasValueMap` pairs each `bacv_hasProtocolVal` with a distinct
`bacv_hasLogicalVal` of the property's type. An unmapped value fails.
Without a declared type, a read takes the type from the reply.

A Modbus `href` is resolved against a `modbus+tcp` (or `modbus`) `base`
and must keep its host; the port is 502 if none is given. The target is
`/unit/address?quantity=n`, as in the W3C WoT Modbus binding. The address
is sent as written. The deprecated `modv_zeroBasedAddressing` is ignored,
as the binding asks and as Studio's export does. `modv_entity`, else
`modv_function`, must be one of the four reads (`readCoil`,
`readDiscreteInput`, `readHoldingRegisters`, `readInputRegisters`); writes
give an invalid mapping. A read takes up to 2000 coils or discrete inputs,
or up to 125 registers. `modv_type` sets the number of registers: one for
`boolean`, `short` and `unsignedShort`, two for `int`, `unsignedInt` and
`float`, four for `long`, `unsignedLong` and `double`, and the `quantity`
for `string`. `integer` takes 1, 2 or 4 registers (1 by default) and
`decimal` 2 or 4 (2 by default). A `quantity` that does not match the type
gives an invalid mapping, and so do `byte`, `unsignedByte` and `hexBinary`.
Without `modv_type` a register is an unsigned 16-bit number, and several
registers an array. `modv_timeout` is the timeout in milliseconds, 5
seconds by default and at most one minute. Modbus has no security, so only
`nosec` is accepted. Modbus RTU is not supported.

An OPC UA `href` is resolved against an `opc.tcp` `base` and must keep its
host; the port is 4840 if none is given. The node is the `id` parameter of
the href, as in `?id=ns=2;s=Device.Temperature`, and must be a valid node
ID. It is percent-decoded, and a `+` stays a `+`, as in Studio. An href
with a fragment or with parameters other than `id` gives an invalid
mapping, since a `#` or `&` in a node ID must be encoded (`%23`, `%26`).
The endpoint URL is the base for a relative href such as `?id=` or
`/?id=`, else the href without its query, and never ends in `/`. Node IDs
with a namespace URI (`nsu=`), `uav_browsePath` alone without an `id`, and
nested properties give an invalid mapping for now.

OPC UA security comes from the schemes of the OPC UA binding in the AID
template. `uav_channelsec` sets the channel's `uav_securityMode` (`None`,
`Sign` or `SignAndEncrypt`) and `uav_securityPolicy` (`Basic256Sha256`,
`Aes128_Sha256_RsaOaep` or `Aes256_Sha256_RsaPss`, as a name or a policy
URI). Values are compared without case and an optional `uav:` prefix. The
deprecated `Basic128Rsa15` and `Basic256` give an invalid mapping.
`uav_authentication` with `uav_userIdentityToken` `anonymous` or
`username` sets the login. A user name login needs `SignAndEncrypt`, so
that the password is never readable on the wire, and its credential comes
from a binding as for HTTP (see [Credentials](#credentials)). Certificate
and issued token logins, other schemes such as `basic`, and two schemes of
the same kind give an invalid mapping. Without `uav_channelsec`, DataLink
connects with security policy None and an anonymous session.

An SNMP interface (AID 1.2, section 2.24.7) has an `snmp` `base` with
the agent's host and port, 161 by default. The `href` is the OID, such as
`1.3.6.1.2.1.1.5.0`, with or without a leading dot or `/`, or
`snmp://host:port/OID` at the base's agent; an OID that BER can not encode,
such as one whose first number is above 2, gives an invalid mapping. The
form's `snmpv_version` of the WoT SNMP binding, else `protocolVersion` of
`EndpointMetadata`, is `SNMPv1` or `SNMPv2c`, the default; SNMPv3 gives an
invalid mapping. The optional `snmpv_pduType` of the form, from the WoT
SNMP binding in appendix E, must be `GetRequestPDU` for a source and
`SetRequestPDU` for a sink; without it a form does both. A property of type
`integer`, `number` or `string` can be read, or one without a type; SNMP
has no booleans and no nested properties. The community string is the
key bound to the property's `psk` scheme (see [Credentials](#credentials)),
not the scheme's `identity`, which would put it in the AID. With only
`nosec`, DataLink sends `public`, the common read-only community. Any
other scheme, and two `psk` schemes, give an invalid mapping. A form's own
`security` gives an object its own community, as AID 1.2 suggests for
subtrees.

An IO-Link interface (AID 1.2, section 2.24.6) reaches the device through
the REST API of its IO-Link master (JSON Integration for IO-Link, 10.222).
Its `base` is `iolink.http` or `iolink.https` with the master's host;
requests go to `http` or `https` there, so the origins of credentials and
of `devices.writes.allow` are `http://` or `https://`. `iolink.profinet`
gives an invalid mapping. The `href` names a device, as in the AID's
example `/iolink/v1/devices/Motor_1`, or a parameter of one,
`…/devices/{alias}/parameters/{index or name}[/subindices/{subindex}]`,
optionally with `/value`; for a device, `…/processdata`,
`…/processdata/value` and `…/processdata/getdata/value` may follow. The
path before `/devices` is kept, so a version 2 master's `/iolink/v2` works
as well. An absolute href must name the base's master, and a query or
fragment gives an invalid mapping, since DataLink sets the query itself.
A source of a device reads its input process data,
`GET …/processdata/getdata/value?format=byteArray`, and a sink writes its
output process data, `POST …/processdata/value`; a parameter is read and
written at `…/value`. `iolv_method` must be `GET` for a source and `POST`
for a sink, or not set. `iolv_accessRights`, without case, must be `R`,
`RO` or `RW` for a source and `W`, `WO` or `RW` for a sink, so an IODD's
`ro`, `wo` and `rw` work too; it is `R` if not set, as in AID 1.2.
`iolv_referenceToCondition` gives an invalid mapping, since AID does not
say how a condition is checked. Security is `nosec` or `basic`, as for
HTTP.

`iolv_type` says how the datapoint is encoded, and DataLink needs it. AID
names no list of types, so DataLink takes, without case, the IODD types
and the spellings of the AID's examples: `boolean` and `BooleanT`;
`uint8` to `uint64` and `UInteger8` to `UInteger64`; `int8` to `int64`
and `Integer8` to `Integer64`; `UIntegerT` and `IntegerT`, sized by
`iolv_bitLength` or an `iolv_byteLength` of at most 8; `float32` and
`Float32T`; `string` and `StringT`, UTF-8. Numbers are big-endian, as in
IO-Link. AID does not say where the offsets count from either, so
`iolv_byteOffset` and `iolv_byteLength` select bytes from the first byte
of the payload, as the AID's example does, and `iolv_bitOffset` and
`iolv_bitLength` select bits of those bytes, read as one big-endian
number, with bit 0 its least significant bit, as an IODD counts them.
Without `iolv_byteLength` a field takes its type's size, else the rest of
the payload. Bits are taken of booleans and integers, at most 64 of them.
`iolv_enumeratedValues` turns an integer into the text of its
`iolv_decodedPayload`; the template has the value types of the encoded and
decoded payload the other way round, so DataLink takes the encoded one as
a decimal number, or a hexadecimal one such as `0x1`; `010` is ten.
The property's `type` must fit what the datapoint decodes to: `number` or
`integer` for numbers, `boolean` for booleans, `string` for strings and
enumerated values, or no type; any other gives an invalid mapping.

An `iolv_type` of `complex` is read through its nested properties: each
takes its place in the payload from the entry of the form's
`iolv_payloadMapping` whose `iolv_referenceToProperty` refers to it. The
reference is compared from the top-level property on, since the AID's own
example names the wrong interface in it. A nested property without an
entry, and the top-level property itself, give an invalid mapping. A sink
must write the whole payload: a form with a byte offset or a bit length
gives an invalid mapping, since writing one datapoint of a larger payload
would need the other bits, which another writer may own; a bit field also
counts from the end of the payload, the write from its start. A boolean
sink sets every bit of its bytes, so on a byte of eight outputs `true`
switches all eight on; the
[writing guide](writing-to-assets.md) says how to set one. An
`iolv_byteOffset` needs an `iolv_byteLength` unless the type has a fixed
size or is a string, since the field would else run to the end of the
payload.

### Plans and Fingerprints

The compiler produces one plan per valid mapping. A plan holds everything the
runner needs: the device requests, the AAS sources and sinks with their
endpoints and paths, the polling intervals, the Lua transformation and its
input dependencies, and the sinks' value types. It does not reach back
into the submodels.

The fingerprint is a SHA-256 over a canonical form of the plan's inputs: the
mapping configuration as JSON, and for each source the AID interface's
`EndpointMetadata` and the property definition. Values of AAS elements are
not part of it. Two plans with the same fingerprint behave the same, which is
what [Reconfiguration](#reconfiguration) relies on.

A plan's ID is the AIMC submodel ID and the index of the mapping in
`MappingConfigurations`, such as `urn:example:sm:pm-200:aimc#1`. The index is
positional and shifts when a mapping is deleted. The supervisor matches
running plans by fingerprint, not by ID, so a shift alone restarts nothing.

## Runtime

### Runners

Each plan has one runner, a goroutine that owns the plan's state:

* the last usable value of each source with its acquisition metadata,
* the latest failure of each source until it recovers,
* the status (see [Errors and Status](#errors-and-status)).

The writer keeps the last value written to each sink, which the status
shows with the sources' values.

Sources deliver values to the runner over a channel. The runner evaluates the
mapping when a value arrives, with the sources that have a fresh value, as
AIMC 2.0 re-evaluates the whole configuration on any change. A source
without a value yet, such as an MQTT topic without a retained message or an
AAS Property without a value, or a failing one is left out (nil in Lua). So one source does not hold back the
outputs that do not need it: Studio's block editor writes each output only
when the sources it needs have a value, and without a transformation each
source/sink pair is written on its own. A hand-written transformation that
reads a missing source gets nil; if it then raises an error, as the
transformations of Studio's demo do, the runner reports no error and writes
nothing until every source has a fresh value, as if it had waited for them.
Every other error, such as the time limit, an unknown `SinkId` or a value
that does not fit its sink, makes the plan failing. Evaluations of one plan
never overlap. By default, values that arrive during an evaluation are folded into one
next evaluation with the newest value of each source, so a fast source can
not build up a queue.

Without a transformation, each source's value goes to the sink with the same
ID. With one, the runner calls `aimc_main` (see
[Transformations](#transformations)).

### Source freshness

A connection can stay up after one publisher stops. To limit how long
a runner may use a reading, set either or both limits in DataLink YAML.

```yaml
freshness:
  "urn:studio:test:sm:asset-interfaces:aimc#0":
    power_total: {maxSilence: 5s}
  "urn:example:aimc#2":
    pressure: {maxSourceAge: 30s}
    temperature: {maxSilence: 10s, maxSourceAge: 1m}
```

Use the exact mapping ID and SourceId. As with delivery queues, review
positional IDs after reordering mappings. Unmatched entries have no effect.
Limits are independent durations. Zero or omission disables a limit.
Each entry needs at least one positive duration. There is no global limit
or fallback to an AIMC polling interval. The first deadline reached wins.
Changing the file requires a restart. Rediscovery (including `POST /reload`)
keeps the existing clock for an unchanged plan. A changed effective policy
changes the fingerprint and starts a new runner.

* `maxSilence` starts at runner startup and restarts on a successful
  observation of this source, even if the value repeats. Elapsed time uses
  the local monotonic clock. Broker traffic, keepalives and other topics
  do not count. A retained message can count as activity even if its
  measurement is old.
* `maxSourceAge` waits for the first reading. It requires a device
  `sourceTimestamp` on every value. Missing and future times fail closed.
  Synchronize both clocks. Clock error counts against the limit, with no
  grace for a fast device. The runner compares UTC times at receipt and
  counts elapsed time locally after that. Neither receipt nor server time
  substitutes for source time. Plain MQTT and AAS values lack this field.
  Use silence alone for periodic publishers without device timestamps.

For change-only signals (including many monitored OPC UA nodes and BACnet
COV), a quiet value can be healthy and its source time can be the last
change. Leave both limits off for these signals. To monitor liveness,
map a separate, periodically changing device heartbeat and set its
silence limit above the slowest expected publication interval plus jitter.
Monitor that mapping for degradation. A heartbeat verifies only its own
path and never refreshes another source. If a value needs periodic
verification, use a readable, non-observable AID property with ordinary
bounded polling and a silence limit. Reads preserve device timestamps.
DataLink adds no reads or changes to subscription triggers.

An expired source makes the mapping `degraded` unless a failure takes
precedence. Expiry alone triggers no evaluation. The runner retains the
last usable value for inspection and omits the input from calculations
until a new value meets both configured limits. Independent pairs can
still update. Queued samples age from their original receipt and are
checked as they reach the head. While delivery is blocked the limits
protect the value currently in use. A queued or dropped update cannot
extend its lifetime.

Before handing values to the AAS writer and before each device send or
retry, DataLink checks the [inputs of each output](#output-observations).
An ordered device sequence shares the earliest deadline of its inputs,
including those for unchanged triggers in the sequence.
A direct ordered sequence requires a usable value from each source.
In an unordered direct pair, only a change of its own source can issue
its command. Repeated observations of the same value
renew its deadline while it remains fresh. A change to a relevant input
supersedes a pending unordered command even when Lua returns no
replacement and no freshness limit is set. Only results that pass the
output policy can seed duplicate suppression at startup. A first
reading seeds only the outputs that use it. If another input changes
in the same batch, the silent calculation checks its earlier observation
against the original deadline and failure state.

A running ordered sequence can finish within the earlier value's
deadline. A failure or expiry stops pending
commands that used the input, including the rest of an ordered sequence.
Recovery cannot revive those commands. When a Lua calculation waits
for a missing input, expiry or rejection of the triggering input also
cancels the deferred change. Missing quality or time required by just
one output cancels only its part of an unordered change. Allow enough time for every
step of a sequence, including any reset and rate-limit waits. Sends
already in flight and AAS writes already handed to the writer may finish.

### Output observations

The runner evaluates quality and freshness alongside the scalar result,
before the writer compares values. Direct pairs use matching IDs. For
Lua the compiler checks the executable syntax tree. It follows literal
source reads through independent guarded blocks and numbered intermediate
values, including the reads in conditions. An editor header has no effect.
If the compiler cannot verify independence, every source contributes to
each result. Split such mappings to isolate failures.

An output keeps the earliest receipt. It has a source time only when all
its inputs provide one. Optional limits in DataLink YAML apply by mapping
ID and SinkId. They do not change the AIMC or the Lua arguments.

```yaml
outputPolicy:
  "urn:example:aimc#2":
    CalculatedPowerW: {requireGood: true, maxInputSkew: 500ms}
```

Each entry needs at least one enabled check. Both default to off. The
same restart, fingerprint and positional ID rules apply as for source
limits. Use positive durations for `maxInputSkew`. The newest native
source time must be at or before the oldest UTC time plus the limit.
Compare timestamps directly to avoid capping the spread. A missing
time blocks this check even for one input. Clock agreement is the
operator's responsibility. Skew alone sets no age limit.

| First matching condition | Quality | Action |
| --- | --- | --- |
| Any Bad | Bad | Suppress |
| Any Uncertain | Uncertain | Suppress |
| Any unknown or no inputs | Unknown | Suppress if `requireGood` |
| All Good | Good | Allow if the remaining checks pass |

Only native OPC UA severity supplies quality. A payload field called
`quality`, an equipment fault or a successful transport supplies none.
A failed acquisition or stale dependency blocks delivery independently
of quality. Any stale input makes the output stale. All inputs must
have observations and enabled, passing freshness checks to give fresh.
Otherwise freshness is unknown. A rejection does not renew a deadline.
A Lua script may still provide a default for an absent, unwatched input
when neither output check is enabled. Its evidence is unknown. An
explicit failure or expiry blocks even a Lua default. The first reading
of an absent input is silent. If it changes or removes the default
result, DataLink cancels a waiting unordered command for that result.

The verified subset covers Studio's independent `if` and `do` blocks
with literal source keys, numeric `v[i]` intermediates, local arithmetic,
comparisons, conversions and text lookups. Each block writes at most
one new key. Conditions count even when their branch does not run.
Dynamic keys, shared state, function blocks, unsupported helpers and
undeclared result keys fall back to all inputs. Returning an undeclared
key is still an evaluation error. An intermediate that reads an input
absent from every output also needs the fallback. Lua still evaluates
that intermediate even when no output reads it. One script still runs as a unit. A Lua error or
a result that fails conversion can still stop the entire evaluation.
An earlier unordered command can still run if its inputs remain valid
and independent of the change that caused the error.
An ordered device sequence stays together even for independent results.
It watches the union of their inputs. An unused source cannot start
or interrupt the sequence. A sink with no assignment in verified code
reports `noResult` and contributes no inputs. If expiry stops a sequence,
remaining steps report `sequenceBlocked` unless they have a more specific
reason. A silent evaluation cannot replace the last queued step.

For the [Studio example](wago-pfc200.md#following-one-sample-in-basyx-studio)
the power output needs Voltage and Current. The current conversion needs
only Current. At its deadline both stop. Temperature and the two equipment
outputs can continue. A new 527 mA reading restores 0.527 A and, with
238 V, 125.426 W. Error code 5 still means Current limit.

### Polling and Push

How a device source is read depends on the binding:

| Binding | Read | Push |
|---|---|---|
| MTConnect | XML snapshot of `/current` | none |
| HTTP | polled | none in the MVP |
| MQTT | none | subscribe (`mqv_controlPacket: subscribe`) |
| Modbus TCP | polled | none |
| OPC UA | polled if not `observable` | subscription if `observable` |
| CAN | none | next matching frame via SocketCAN or socketcand |
| EtherNet/IP | Logix tag or class, instance and attribute | no |
| Siemens S7 | absolute byte or bit address | no |
| BACnet/IP | ReadProperty | SubscribeCOV for present values when selected |
| SNMP | polled with GET | none; traps are not supported |
| IO-Link | polled through the master's REST API | none |
| AAS source | polled with `GET …/$value` | none in the MVP |

The interval of a polled source is its `PollingInterval`, else the mapping's
`DefaultPollingInterval`, else `polling.default` from DataLink's
configuration. Intervals below `polling.minimum` are raised to it, so that
content can not make DataLink poll a device in a tight loop. The demo AIMC of
Studio has Modbus mappings without any interval, which is why the last
fallback exists.

For an observable OPC UA source, DataLink requests the source interval as
the sampling interval and a publishing interval of 100 ms. Plans that
monitor the same node in one session share its item. DataLink requests
the shortest sampling interval and keeps it until the last plan stops.
If the server rejects an interval change, the previous interval stays
in effect.

`opcua.queueSize` (`DATALINK_OPCUA_QUEUESIZE`) applies to all OPC UA
subscriptions in the process. It sets how many sampled changes DataLink
asks the server to keep per monitored item between publishes. The default
is 1. Use a positive integer up to 4294967295. The server can revise the
requested size, even down to 1. DataLink asks it to discard the oldest
change when the queue fills. Larger queues use more server memory and
can deliver several changes in one publish.

For example, request `queueSize: 2` to buffer two changes on the server.
To retain intermediate changes after they reach DataLink, configure
[ordered delivery](#ordered-delivery-to-aas-properties) in `aas.writes.queues`
for the mapping. By default DataLink can replace pending updates with
newer values. Neither queue can recover changes the server missed between
samples. Even together they guarantee neither lossless delivery nor an
atomic snapshot across Properties. Polled reads ignore `opcua.queueSize`.

The endpoint pool schedules all polled sources. Sources with the same
request (the same endpoint, form and credential) and the same interval share
one ticker: each tick sends the request once, and each source decodes its
own value from the answer, such as another key of the same JSON response or
another type of the same registers. This matters when many mappings read
the same HTTP resource or Modbus registers. A source that joins others gets
their newest answer at once instead of waiting for the next tick. Sources
with another interval send their own request, so that no plan is evaluated
more often than it asked for. Each ticker starts after a random offset of up
to one second, so that plans that start together do not reach a device in
the same instant. A ticker stops with its last source.

A pushed source whose subscription fails, such as before a secret file is
mounted, is subscribed again with backoff from one second to 30 seconds. A
topic the broker refuses is tried again after 30 seconds, with at most one
pending retry per topic, also across reconnections, and not after its last
plan stopped.

### Endpoint Pool

Connections belong to the endpoint pool, not to runners. The pool keys them by
binding, address and credential, and counts the plans that use them:

* HTTP: one `*http.Client` with keep-alive. The credential is read and set
  on each request.
* MQTT: one client per broker and credential binding (AID, interface and
  scheme), or one per broker for `nosec`, apart for `mqtt` and `mqtts`. It reads its binding's secret on
  each connection attempt. Subscriptions of all plans are multiplexed on it,
  and a topic is unsubscribed when its last plan stops.
* Modbus TCP: one connection per host, port and unit. Requests on it are
  serialized, as most devices handle one request at a time; a plan that
  stops does not wait for another plan's read. After a failed connection
  or read, the device is dialed again only after a backoff from one second
  to 30 seconds, with jitter. Until then its reads fail at once with that
  error. A connection that no poll used for a minute is closed.
* EtherNet/IP and S7 use one guarded connection per host, port and route
  (backplane slot or direct for EtherNet/IP, rack and slot for S7), with one
  request at a time, a five-second timeout, the read circuit breaker and a
  one-minute idle timeout. A transport failure drops the session.
* BACnet/IP: a connected UDP socket per request or COV subscription,
  dialed through the allowlist. The client renews the subscription every
  30 seconds and cancels it when the source stops.
* SNMP: none. Each request has a UDP socket of its own, which the
  allowlist checks like a connection, and waits 5 seconds for the answer
  without resending. Failures open a circuit breaker, as for HTTP and OPC
  UA, of the agent, version and community: an agent drops a request with
  a version or community it does not take, which must not stop the others.
* OPC UA: one session per endpoint, security and login, with one
  subscription that carries the monitored items of all plans; a plan that
  subscribes to a node another plan already monitors reads its current
  value once. Connecting and each
  request time out after 10 seconds. gopcua reconnects a lost session
  without security and restores or recreates the subscription; DataLink
  connects a secured one again itself (see
  [OPC UA Certificates](#opc-ua-certificates)). Meanwhile the plans report the
  lost connection, and once it is back DataLink reads their values again,
  since a restored subscription sends only the changes it missed. gopcua
  notices a server that hangs only when TCP does, so a session with a
  subscription reads the server's clock every 5 seconds and reports a
  failed read the same way. The Hello asks for messages of at most 2 MiB;
  gopcua does not hold a server to that yet, so a server on the allowlist
  that ignores it can send larger ones. A session without subscriptions is
  closed a minute after its last read, and all sessions when DataLink
  stops.
* AAS sources and sinks: the `client.Server` of the AAS side.

A connection is closed when its last plan stops. Reconnects use exponential
backoff with jitter. An MQTT connection is tried again after one to five
seconds, however long the broker was away, and an attempt times out after
10 seconds, which the addresses of a host name share. A ping every 10
seconds notices a broker that vanished without closing the connection. So DataLink reconnects within about 15 seconds after the broker
accepts connections again. Messages published until then are lost, unless
the broker retains them. The polled reads of each HTTP origin and OPC UA
endpoint go through a circuit breaker: after three reads in a row that did
not reach the endpoint, such as a refused connection or a timeout, its
reads fail at once for a backoff from one second to 30 seconds, with
jitter, instead of each waiting for the timeout. Their error names the
read and the endpoint's last error. Reads that were on their way when the
endpoint failed count, but do not lengthen the backoff. Then one read
tries the endpoint again while the others still fail at once; if it fails,
the backoff doubles. An answer of the endpoint, such as an HTTP 404, a bad
status of one node or another OPC UA service fault, is no failure, and
neither is a read whose plan stopped; gopcua's own timeouts and lost
connections are. A plan that subscribes to a node another plan monitors
reads its first value past the breaker, since the session works. The pool
forgets a breaker once a read worked. The Modbus backoff above is the same
for Modbus, from the first failure, since a Modbus device has one
connection. Pushed sources have their own backoff.

Values reach a runner without waiting for it: the runner keeps the newest
value per source and evaluates when it is free. A busy plan therefore never
holds up an MQTT connection that other plans share. DataLink asks MQTT 5
brokers for packets of at most 1 MiB plus headers (`Maximum Packet Size`),
since paho reads a whole packet before handing it over.

### Decoding Values

A device value is decoded by the form's `contentType` (or the endpoint's) and
the property's `type`. Only if the AID names no content type, DataLink uses
the one of the response or MQTT message, else JSON:

* `application/json`: the payload is parsed as JSON. A property of type
  `object` or `array` becomes a Lua table; nested properties are taken out by
  key.
* `text/plain`: the payload is parsed according to `type` (`number`,
  `integer`, `boolean`, `string`).
* `application/vnd.sparkplug.b` on an MQTT form or endpoint selects the
  scalar subset of [Eclipse Tahu's Protobuf format](https://github.com/eclipse-tahu/tahu/blob/master/sparkplug_b/sparkplug_b.proto).
  DataLink uses the existing Protobuf wire package. It reads signed and
  unsigned integer types, Float, Double, Boolean, String, Text, UUID and
  DateTime (epoch milliseconds). It skips historical samples and unrelated
  metrics. Null and unsupported values fail the selected source.
* Numbers are float64, so an `integer` beyond 2^53 - 1 is an error rather
  than a rounded value, as in the AAS client.
* Modbus: registers are decoded by `modv_type` and the byte and word order
  terms (`modv_mostSignificantByte` and `modv_mostSignificantWord` of the
  form, else of the endpoint, `true` by default). Word order applies to
  numbers of several registers; byte order also to strings and raw
  registers. A `float` becomes the shortest decimal of the float32. Coils
  and discrete inputs are booleans. A read that is in progress when its
  plan stops ends at once.
* OPC UA: the variant is converted to the closest of the above: numbers to
  float64 (a `Float` as the shortest decimal of the float32, 64-bit
  integers only up to 2^53 - 1), `DateTime` to an RFC 3339 string,
  `ByteString` to base64, localized texts to their text, and arrays to
  arrays. A value whose status is not good is an error.
* IO-Link: the master's answer is JSON with the bytes as an array of
  numbers: `{"value":[…]}` for a parameter, and for process data
  `{"iolink":{"valid":…,"value":[…]}}`, also under `getData` and with the
  key `ioLink`, which version 1.0.0 of the API's schema has. Process data
  that the device marks as not valid is an error. The datapoint is cut out
  and decoded by `iolv_type`, the offsets and lengths (see
  [Resolving References](#resolving-references)); a `float32` becomes the
  shortest decimal of the float32, integers are exact up to 2^53 - 1, a
  string drops trailing NULs, and an enumerated value becomes its text.
  Sources of the same resource share one request, like other HTTP reads.
* SNMP: integer types (INTEGER, Counter32, Gauge32, TimeTicks, Unsigned32,
  Counter64) become numbers, only up to 2^53 - 1, an Opaque float the
  shortest decimal of the float32, an OCTET STRING becomes text without
  trailing NULs and must be text, UTF-8 without control characters other
  than tab and line breaks, an IpAddress and an OID become text; text is then parsed by
  `type` as for `text/plain`. No object at the OID, or an error status of
  the agent, is an error.

A value that does not decode is an error of the source, not a value.

## Transformations

DataLink runs Lua with [gopher-lua][gopher-lua], which implements Lua 5.1.
Studio's block editor generates Lua in a subset that runs alike on 5.1 and
5.4, and warns about hand-written Lua that uses 5.3+ features (Studio
ADR 0055). Such code fails to compile in DataLink and is reported as a
mapping error.

DataLink parses and compiles the `Transformation` Blob when it reads the
mapping, so syntax and compiler errors appear before any source delivers
a value. It derives [output dependencies](#output-observations) from the
parsed code after compilation succeeds. Both execution modes keep those
dependencies and the evaluation limits. With workers, the plan keeps the
source and discards the function prototype. Each worker compiles the source
on first use and caches the prototype. For local execution the plan keeps
the prototype instead of the source.

Each evaluation runs in a new `LState`, so that no global can carry state
from one evaluation to the next. AIMC requires transformations to be
stateless, and a fresh state makes that true rather than a convention. A new
state with the compiled prototype costs tens of microseconds, small against
any polling interval.

The sandbox:

* Only `base`, `string`, `table` and `math` are opened. From `base`,
  `dofile`, `loadfile`, `load`, `loadstring`, `require`, `module`,
  `collectgarbage` and `print` are removed. This is the list Studio removes
  in its test worker, plus the 5.1-only functions.
* `io`, `os`, `package`, `debug` and `coroutine` are not opened.
* Each call runs with a context that has `lua.timeout`
  (`LState.SetContext`), so an endless loop ends with an error.
* `callStackSize` and `registryMaxSize` bound the call depth and the value
  stack.
* The VM checks the context between Lua instructions, not inside the Go
  functions of the libraries. The functions that can run long in one call
  are replaced. `string.rep`, `string.gsub`, `string.format` and
  `table.concat` create at most 1 MiB. `find`, `match`, `gmatch` and `gsub`
  run on a copy of gopher-lua's pattern matcher (`internal/luasandbox/pm`,
  MIT) that counts its steps, including each class of a set a character is
  compared with, and stops a call after 10^7 of them, about 50 ms, at a
  recursion depth of 200,000, or at the time limit. They refuse patterns
  longer than 4 KiB or with more than 32 captures, since gopher-lua parses
  captures by recursion, `%f`, which gopher-lua reads as the letter f rather
  than as a frontier, and a pattern that ends in `%`. `gmatch` finds one
  match per step of the loop, and `^` is no anchor there, as in Lua 5.1.
  `find`, `match`, `gmatch`, `gsub` per replacement, `string.format` per
  directive and `table.sort` per comparison also check the time limit,
  since a Go function as the replacement, the comparator or `__tostring`,
  such as `table.sort(t, string.upper)`, runs without the VM.
* DataLink's `gsub` is linear and follows Lua 5.1: a count below 1 replaces
  nothing, and a number is accepted as the replacement. gopher-lua's copies
  the whole string for every match. DataLink's `string.format` formats each
  directive as Lua 5.1 does: numeric strings are numbers, `%d` truncates,
  `%x` of a negative number is its two's complement, `%g` has six digits,
  and `%c` is one byte. As in Lua 5.4 and so in Studio's preview, an
  integer directive with NaN, an infinity or a number out of range is an
  error; Go would write a value that depends on the CPU. Unlike Lua 5.4,
  `%o`, `%u`, `%x` and `%X` also accept 2^63 up to 2^64, as Lua 5.1 does.
  It accepts only Lua 5.1's directives, with at most two digits of width
  and of precision, and needs an argument for each.
  gopher-lua hands the format to Go's `fmt`, which also takes argument
  indexes, `*` and verbs such as `%v`, and formats a string given for `%f`
  as `%!f(string=…)`.
* The library writes numbers with `%.14g` as Lua 5.1 does, so `0.1 + 0.2`
  gives `0.3`, as in Studio's preview: `tostring`, `%s` and `%q`, `gsub`,
  `table.concat`, and a number given to a string function for a string.
  Inside the VM, `..` still writes all digits (`0.30000000000000004`); that
  can only change in gopher-lua.
* The registry grows by 4096 slots at a time; gopher-lua's default of 32
  copies it on every step, which costs quadratic time up to
  `registryMaxSize`.
* A transformation longer than 64 KiB is an error of the mapping, since
  gopher-lua's parser and compiler recurse once per nesting level.
* If the worker reports an execution deadline at `lua.timeout`, it can
  serve the next evaluation. A separate watchdog in DataLink allows twice
  `lua.timeout` for writing the request and receiving the reply. It starts
  after worker startup. If it expires, DataLink ends the worker, as it
  does when the plan stops. A missing reply tells us neither which function
  ran nor what delayed the response.

gopher-lua can not limit the memory of the tables and strings a script
allocates, and a loop of `s = s .. s` reaches gigabytes within the timeout.
Counting them would need a copy of its VM, where one missed allocation still
ends DataLink. So the evaluations run in worker processes:

* A worker is DataLink's own binary, started as `datalink lua-worker`. It
  gets no environment, so no credentials from there, and talks to DataLink
  over its stdin and stdout. The messages are binary, since JSON has no NaN
  and no strings that are not UTF-8, which devices deliver.
* On Linux, `RLIMIT_DATA` bounds the memory a worker maps to
  `lua.memoryLimitMiB` more than it has at its start. Go maps some 80 MiB
  then and uses about 10 of its own, so an absolute limit would say little.
  A worker that reaches the limit ends. The mapping is `failing` with an
  error that names the limit, and the next evaluation gets a new worker,
  which starts in about 3 ms. Other systems have no such limit; DataLink
  warns at the start.
* The conversion of the sources to Lua is in the worker too: 1 MiB of empty
  JSON arrays takes some 600 MiB as tables. DataLink itself still holds the
  value it read. A result longer than 4 MiB is an error, since DataLink
  holds it.
* Up to `lua.workers` evaluations run at a time, and the others wait. The
  wait does not count towards `lua.timeout`. Workers start when needed, and
  the last used is taken first, so a light load keeps one.
* If a used worker ends, the evaluation runs once more in a new one: what
  earlier evaluations left there, or the death of an idle worker, does not
  fail a mapping. Evaluations have no side effects.
* The container needs DataLink's own memory, and for each of the
  `lua.workers` `lua.memoryLimitMiB` plus about 30 MiB, or the kernel can
  end processes before the limit does. Workers ask to be the first (`oom_score_adj`), but
  Kubernetes ends all processes of a container with cgroup v2.
* DataLink's metrics of its process do not include the workers.

The time per evaluation in a Linux container with 4 CPUs (Apple M-series,
`BenchmarkRun`):

| | In DataLink's process, as before | In a worker |
|---|---|---|
| A small script | 27 µs | 57 µs |
| The same with a string of 1 MiB as a source | 26 µs | 859 µs |
| A small script, 4 at a time | 38,000/s | 30,000/s |

The runner calls `aimc_main(sources)` with a table keyed by `SourceId` and
expects a table keyed by `SinkId`, whose values are numbers, booleans or
strings, since sinks are Properties. A missing key means the sink is not
written in this evaluation. A key that is not a `SinkId`, a result that is not
a table, a table as a value, NaN or an infinite number is an error of the
mapping. So is a value that does not fit its sink, and then no sink of the
evaluation is written, whatever the order of the sinks.

## Writing Values

DataLink writes a value with `PatchSubmodelElementByPathValueOnly`
(`PATCH /submodels/{id}/submodel-elements/{path}/$value`) of the client.
In the MVP a sink is a `Property`. The value is converted to the sink's
`valueType`: an `xs:double` sink takes any number, an `xs:int` sink only an
integral one in its range, and a value that does not fit (checked with
aas-core's `ValueConsistentWithXSDType`) is an error of the mapping.
Other kinds of sinks, such as `Range` or `MultiLanguageProperty`, give an
invalid mapping until there is a need for them.

The writer:

* skips a write if the value equals the last value written to that sink by
  this plan, so a slowly changing value does not cause a stream of identical
  PATCH requests and events,
* keeps at most one pending value per sink. When the AAS server is slower
  than the sources, older pending values are replaced by newer ones instead
  of queueing up,
* limits scalar writes across all AAS servers on this replica to `aas.writes.maxPerSecond`,
* holds a sink back after a failed write, with backoff from one second to
  30 seconds that only a successful write resets, so newer values do not
  undo it,
* retries a failed write, unless a newer value arrives, and does not retry a
  value the server refused (400, 403, 404, 405, 409, 501) at once: it is
  sent again once it changes, or with an evaluation 30 seconds or more
  after the refusal, in case the server's access rules or model changed.

The writer keys its state by the plan's fingerprint, not the plan ID, since
a plan keeps running with its old ID when the mappings before it change.

PATCH of a value is idempotent, so a retry after an unclear failure does no
harm. #1 asks for batched writes. Part 2 has no operation that writes values
of several elements by path in one request. `PATCH /submodels/{id}/$value`
takes the value of a whole submodel, and whether servers treat a partial
value as a partial update is not settled. The writer therefore coalesces
rather than batches, and we revisit this once BaSyx Go's behaviour for
partial submodel values is checked.

### Optional DataQuality submodel

The [provisional template and reader contract](data-quality.md) describe
a stored observation for one Property. AID 1.2, AIMC 2.0, Lua and scalar
writes stay unchanged. Without `dataQuality` there are no extra requests.

The operator reserves a separate submodel in the configured repository
and pins each entry to a mapping, sink and scalar address. No mapping
may read or write the companion. This includes sources of device commands.
The operator must authorize copying the scalar and restrict access to
the copy as tightly as to the original. The reference does not propagate
permissions. A consumer must treat a filtered record as unknown even
when it can still read a freshness flag. Model authors cannot choose a
publication destination. The initial implementation uses a fixed
repository because a descriptor could move between validation and publication.

The runner captures each contributing input's limits and clocks with
the decision. A failed or rejected attempt needs its own clocks to
claim freshness. It cannot inherit the last sample's freshness. Check
elapsed time through evaluation or, for an unevaluated attempt, publication.
A watch on the last success cannot mark a newer rejected attempt stale.
Each monitored input in an accepted observation needs its own receipt.
A missing receipt alone cannot establish that an attempt is stale.
The earliest applicable absolute deadline travels with
the result through retries. The AAS writer records the converted result
before duplicate suppression. Its locked delivery snapshot distinguishes
that result from the last successful PATCH. An equal new observation
can renew the evidence without changing the historical write. A pending
or rejected value never becomes a published reading by itself.

One independent worker samples the latest state of opted-in outputs.
It checks ownership, validates the pre-provisioned reference and types,
and replaces only the Snapshot collection using one deep PUT with
`If-Match: *`. The operator owns the immutable Target reference and must
deny creation or retargeting. The publisher owns the entire Snapshot
subtree. Native Properties expose the copied value in its target type,
clocks, limits and decision evidence. Ordered lists retain per-input
history. A property count detects incomplete projections. Require a store
that returns the complete old or new snapshot and removes omitted children.
Readers check expiry locally. No reader can infer the identity of a
separately read scalar from a snapshot, even after an equal renewal.

The worker makes at most ten attempts per second per replica, outside
the scalar budget. Each takes at most two GETs and one PUT. Backoff
and periodic checks for replacement or deletion are per entry. Slow
repositories and bursts can delay renewals or hide intermediate states.
There is no event log. Cancelling a runner drops its work and a single
worker serializes replacements. A server may still apply a request
after a timeout. No cross-request transaction or fencing is assumed.

### Ordered delivery to AAS Properties

By default, the runner keeps the latest update per source and the writer
keeps one waiting value per sink in addition to the active PATCH. This
suits current state. To retain intermediate changes, set a positive
capacity in `aas.writes.queues` for the AIMC submodel ID followed by `#`
and its current zero-based position in `MappingConfigurations`. Review
these entries after any insertion, deletion or reorder. A running plan
can keep its previous ID in `GET /mappings` until it restarts. Device commands
keep their existing delivery rules.

Each selected mapping admits up to that many source updates in arrival
order across its sources, including the update being evaluated or written.
An update may produce several Properties. The runner waits for all its
writes before starting the next update. Other mappings and the shared MQTT
connection can continue. Unchanged values still skip PATCH. A transient
failure holds the head through the usual retries. A permanent refusal ends
that attempt and the mapping can advance. Evaluation and conversion errors
are reported as usual. This orders one mapping's writes, with no transaction
across Properties or ordering between mappings. A lost response can cause
a repeated PATCH.

A full queue skips evaluation of the incoming update and increments
`datalink_queue_overflows_total`. If that update reports a failed or empty
source, the runner remembers the invalidation by source and applies it
after the admitted updates, before evaluating later arrivals. Size capacity for the peak input rate
times the stall duration to absorb, allowing for the active update. Memory
also depends on payload size. Stopping, reconfiguring or handing off a
plan discards queued updates. A PATCH already sent may complete. There is
no replay after restart. A source transport can still lose samples before
delivery to the runner.

Sum the changed Properties per second across all mappings and AAS
servers on each replica and leave room for retries. Check each server’s
capacity separately. For example, 100 mappings each changing one
Property twice per second need at least 200 PATCH/s. The default 50/s
cannot keep up. Set `aas.writes.maxPerSecond` above the expected total
(up to 10,000) only if the servers can sustain their respective shares. PATCH latency also
limits throughput. A rising `rate(datalink_writes_delayed_total[1m])`
alongside backlog indicates the limit is binding. Check response times
and failures if backlog grows without delays.

## Reconfiguration

### Event Sources

DataLink follows the CloudEvents that BaSyx Go publishes when a shell or a
submodel is created, updated or deleted. The event source is one of:

* `feed`: the event feed of BaSyx Go (`GET /events`), polled at
  `events.feed.interval`, filtered with
  `rsql:event.type=in=(io.admin-shell.submodel.created.v1,…)`, following the
  `cursor` of each page, at most 100 pages per poll, and resuming with
  `lastEventId`. The `COMPACT` presentation is enough: it carries the last
  key of the submodel's semantic ID. BaSyx Go serves the feed only with
  `BASYX_EVENTING_FEED_ENABLED=true`. When the feed answers 400 to a
  `lastEventId`, such as after the event expired, DataLink starts again
  from the current time and runs a full discovery. A rejected cursor is
  dropped, and the next poll resumes with `lastEventId`.
* `mqtt`: a subscription with QoS 1 to
  `{topicPrefix}/submodelrepository/submodel/+` on the broker BaSyx Go
  publishes to with `BASYX_EVENTING_SINKS=mqtt` and the outbox enabled.
  Each message is a CloudEvent like those of the feed. Its data has the
  submodel ID, the IDs of its assets and a semantic ID with one key.
  DataLink asks the broker not to send packets over 64 KiB, which an event
  does not come near. The broker comes from the configuration, not from
  AAS content, so it is not on the allowlist. The session starts clean at
  every connection, so each subscription, the first included, runs a full
  discovery: events before it are missing. The broker does not wait while
  a discovery runs, so the events wait in a queue that keeps the latest of
  each submodel, change and semantic ID, such as one for all of DataLink's
  writes to a submodel. Past 10,000 of them, an event is dropped and runs
  a full discovery. A refused subscription is retried every 10 seconds,
  and a lost connection as for [MQTT devices](#endpoint-pool).
  With `mqtts` or `tls`, TLS 1.2 or later checks the broker's certificate
  against the system's roots, or against the CAs in the PEM file `ca`.
  Two instances with the same `clientId` take over each other's session
  in a loop, so the ID is random unless it is set.
* `amqp`: a receiver on a queue to which BaSyx Go publishes over AMQP 1.0
  with `BASYX_EVENTING_SINKS=amqp`. The consumers of a queue share its
  messages, so DataLink needs a queue of its own: BaSyx Go publishes to an
  exchange (`/exchanges/basyx.events/events`), to which the operator binds
  DataLink's queue (`/queues/datalink.events`); DataLink needs only read
  access to it. Each message is a CloudEvent like those of MQTT, in the
  structured JSON format; the queue also carries the events of shells and
  PCN records, which DataLink accepts and skips, and may be as large as
  the broker allows. A message that is no CloudEvent is rejected, so the
  broker can dead-letter it. The receiver takes 10 messages at a time, so
  it holds at most 10 times the broker's maximum message size (16 MiB in
  RabbitMQ), and accepts each after delivering it; the broker waits while
  a discovery runs. Each connection runs a full discovery once the receiver is
  attached, since a queue that is not durable loses messages meanwhile. A
  failed connection is tried again every 10 seconds, with the credential
  read anew. SASL PLAIN is used with a user name; with `amqps`, TLS 1.2 or
  later checks the certificate against the broker's host, not `hostName`,
  with the system's roots or the CAs of `ca`.
* `kafka`: a client that reads all partitions of BaSyx Go's topic with
  `BASYX_EVENTING_SINKS=kafka`, without a consumer group: every DataLink
  instance needs every event, and nothing is committed. Like the feed, it
  starts at the offsets of one minute before its start, so no event
  between the subscription and the first discovery is missed. It logs
  that it follows the events once a broker has described the topic, and
  until then tries again every 10 seconds. The client reconnects on its
  own and continues at its offsets. franz-go moves past records that
  retention deleted before they were read without an error, so DataLink
  runs a full discovery when the offsets of a partition skip; the topic
  must not be compacted or written in transactions, whose offsets skip
  too. If the broker lost data, the client resumes at the newest record
  and DataLink runs a full discovery. Each record is a CloudEvent in the
  structured JSON format; the events of shells and PCN records on the same
  topic are skipped. TLS uses TLS 1.2 or later with the system's roots or
  the CAs of `ca`, and SASL PLAIN or SCRAM reads the credential at each
  connection.
  franz-go's warnings and errors, such as a refused login, are logged.
* `none`: only the periodic resync.

With TLS, `certificate` and `key` of `mqtt`, `amqp` or `kafka` are PEM
files of a client certificate with its chain and of its private key, which
DataLink sends to a broker that asks for one (mTLS). With MQTT and Kafka,
the certificate can take the place of a user name and password, such as
with Mosquitto's `use_identity_as_username` or a Kafka listener without
SASL. With AMQP, DataLink still logs in with SASL PLAIN, as BaSyx Go
does; SASL EXTERNAL is not supported. They are read as those of `aas.tls`: for
every handshake, so a renewed certificate is used from the next
connection on, once at startup, and the last pair that could be read is
kept if a later read fails. A broker that asks for a certificate of
another CA gets none. Kafka asks for one on a `SASL_SSL` listener only with
the listener's `listener.name.<name>.ssl.client.auth`, not with
`ssl.client.auth` alone. BaSyx Go 1.1.7 sets the same for its own broker
connections with `certificateFile` and `keyFile`.

All four deliver the event's ID, type, subject (the submodel or shell ID) and
the submodel's semantic ID. Events are deduplicated by ID, since every
transport can deliver an event twice; DataLink remembers the last 10,000
IDs. DataLink follows submodel events only: it finds AIMCs by their
semantic ID, not through shells, and a new AIMC brings its own event. With
registries, `events.feed.url` names the BaSyx Go service whose feed is read,
since there is no repository to default to. BaSyx Go's registries publish
no events, so a changed descriptor, such as a new endpoint, takes effect at
the next resync. So does an AIMC that only a shell descriptor lists, if it
is created after the last listing.

At startup, DataLink first starts following events, then runs a full
discovery. An event that arrives during discovery is applied after it. This
leaves no gap between the two, so DataLink does not need a stored
checkpoint: a restarted replica rebuilds its state from the AAS anyway. For
the feed, it starts with `since` set to its start time minus one minute, as
late commits can carry an older timestamp, and deduplicates.

A full rediscovery runs every `events.resync` as a safety net against lost
events, retention gaps and registries that publish no events.

### Applying an Event

DataLink keeps an index from submodel IDs to the AIMCs whose plans read
them: the AIMC submodel itself, the AID of each device source, and the
submodel of each source or sink that could not be resolved, so that
creating the missing element or submodel makes the plan valid. The
submodels of AAS sources and sinks that resolve are in a second index,
which only the creation and deletion of a submodel consult: their values
are not part of a plan, and updates to them are most often DataLink's own
writes. An update of such a submodel recompiles no plan, also not one that
reads it because a target in it could not be resolved: that plan would be
recompiled on every own write. Fixing such a target takes effect at the
next resync.

* An event for a submodel with the AIMC semantic ID recompiles that AIMC.
  A deleted AIMC stops its plans, and so does an AIMC whose semantic ID
  changed.
* An event for a submodel in the index recompiles the AIMCs whose plans
  depend on it, except an update of a submodel in the second index.
* A created or deleted submodel in the second index recompiles the AIMCs
  whose plans use it, such as after a sink submodel was deleted.
* Any other event is dropped without a read.

Events are collected for 500 ms after the first one and applied together,
each AIMC recompiled once, since one save in Studio can produce several.
If a server can not be read for a recompile, the running plans stay,
the remaining AIMCs are left out, and a full discovery follows, retried
with backoff.

After recompiling, the supervisor compares fingerprints. Plans whose
fingerprint is unchanged keep running. Plans with a new fingerprint start,
plans whose fingerprint is gone stop. The pool closes connections that no
plan uses any more.

### DataLink's Own Writes

DataLink's value writes produce `submodel.updated` events for the sink
submodels. Updates of sink submodels recompile nothing, so own writes never
restart a plan, without DataLink having to recognise its own events. Even a recompile
would yield the same fingerprints, because values are not part of a
fingerprint.

An AAS source in a sink submodel of another plan is the one case where an
own write matters: the value changed, and the reading plan should see it.
It does, through polling of the AAS source. A change in place to an AAS
source or a sink, such as a deleted or renamed element or a new value
type, is picked up at the next resync.

## Errors and Status

Each plan has a status:

* `state`: `starting` (until the first evaluation), `running`,
  `degraded` (running, but a source has no fresh value), `failing` (the
  last evaluation failed, such as with a Lua error, or a sink's writes to
  the AAS fail) or `invalid` (the AIMC content is wrong, so the plan does
  not run), with the time it entered the state,
* the findings of an invalid mapping,
* the last error, with the source or sink it belongs to. A sink whose value
  the server refused stays `failing` until a write succeeds: a changed
  value, or the same one again 30 seconds after the refusal (see
  [Writing Values](#writing-values)).
* the last value of each source, with the time it arrived, and the last
  value written to each sink, with the time it was written. A failing
  source keeps its last value while the plan is `degraded`; a value the
  server refused is not listed as written.

A failing source keeps its last value in the cache, marked stale, and the
plan is `degraded`. The runner does not evaluate with a stale value: the
source is left out until it recovers. A Lua error fails one evaluation;
the next value tries again. None of this affects other plans.

The admin API and metrics report mapping status. Only selected output
evidence goes to the optional [DataQuality submodel](data-quality.md).

## Security

### Who Controls What

Anyone who can write an AIMC or an AID that DataLink reads decides:

* which hosts DataLink connects to and what it sends them,
* which Lua DataLink runs,
* which AAS elements DataLink writes.

The operator of DataLink decides which networks it may reach, which device
credentials exist and for which AID interfaces they are used, and with which
identity DataLink writes to the AAS. The design keeps every decision that
reaches beyond the AAS content on the operator's side.

### Outbound Connections

Local CAN access is restricted separately by `devices.can`.
Every IP connection to an asset goes through one dialer that checks the
allowlist. The check runs on the resolved IP address in the dialer's
`Control` function, right before the socket connects, so DNS rebinding and
redirects can not lead around it. Allowlist entries are CIDR ranges, or host
names with optional ports, which are resolved and pinned for the connection.
An empty allowlist denies all connections.

HTTP, MQTT, socketcand, EtherNet/IP, S7 and Modbus get a `net.Conn` from this dialer directly (paho
takes a connection that we dial, and the Modbus TCP client is DataLink's
own). gopcua takes a `net.Dialer` rather than a dial function, so the guard
gives it one for the endpoint's host and port whose control hook checks the
address each socket connects to: an address the allowed host name resolves
to, or one in an allowed range. gosnmp takes the same control hook for the
UDP socket of each SNMP request, which connects to the agent's address
alone, so answers from any other address are dropped. A library that can only dial on its own
gets an IP literal that DataLink resolved and checked before.

The allowlist covers mappings, dry runs, one-off reads and browsing alike,
since all of them go through the pool.

AAS endpoints from descriptors are a second path for content to choose a
host. They are restricted to `aas.origins`, and the AAS credentials are
attached only for those origins and those of the configured registries,
repository and event feed. A redirect to any other host, such as to the
external file of a File element, goes without the token.

### Credentials

Device credentials never come from the AID. AID security definitions say
which scheme an interface uses, such as `basic_sc`, and DataLink looks up the
credential by the AID submodel ID, the interface and the scheme name. The
binding also names the origin the credential is for, as
`scheme://host[:port]`. Origins are compared without the default ports 80,
443, 1883, 8883 (`mqtts`), 4840, 502 and 161 (`snmp`). If the AID's `base` points elsewhere, DataLink refuses to send
the credential and the plan fails. The check runs on the URL of each request,
which has the origin of `base` (see [Resolving References](#resolving-references)),
and HTTP redirects are not followed: Go keeps the `Authorization` header on a
redirect to another port of the same host. Without the origin, whoever can edit the AID could point the interface at an
allowlisted host of their own and receive the password.

A binding has a `username` and a `password` for `basic` and OPC UA's user
name login, or a `key` for a `psk` scheme, such as SNMP's community string;
not both.

Every secret in the configuration, device credentials as well as broker
passwords, OIDC client secrets and the admin token, comes from one of:

* an environment variable (`env`);
* a file (`file`), such as a Kubernetes secret mounted as a volume. The
  kubelet updates such files when the secret changes, unless the volume
  is mounted with `subPath`;
* a field of a secret in a KV version 2 engine of HashiCorp Vault or
  OpenBao (`vault`, with `path` and `key`). DataLink reads it over
  `net/http`, without Vault's client library, with a token from `env` or
  `file`, such as one Vault Agent keeps, or by logging in with the
  Kubernetes auth method and the pod's service account token, again after
  two thirds of the token's lease or when Vault refuses it. Vault refuses
  a path the policy does not allow in the same way, so DataLink first
  looks its token up, and logs in again only if Vault refuses that too;
  each login leaves a token in Vault until it expires. The lookup needs
  the default policy, or `read` on `auth/token/lookup-self`; without it,
  refusals cause a login at most every 5 minutes. A read
  that has a last value never waits for Vault: once the value is a minute
  old, the read gives it and Vault is asked apart, and the next read gets
  the answer. Requests go one at a time, so a Vault that hangs holds up
  only the first read of a secret. While Vault can not be reached, answers
  with a server error or limits the rate, the last value stays in use,
  with a warning in the log, and Vault is asked again every 10 seconds. A
  secret that Vault refuses or no longer has is an error, which stands for
  10 seconds before Vault is asked again. `vault.address` must be https,
  or http on localhost, and redirects are not followed, since Go would
  send the token along.

They are read when needed, for HTTP on each request and for MQTT on each
connection attempt, so a corrected or rotated secret is used without a
restart, from Vault after a minute and one more read. OPC UA reads them when it
creates a session, and gopcua keeps them for its reconnects. The admin
token is read at the start, so a new one needs a restart. Secrets are held
only in the endpoint pool, and those from Vault also in its cache, which
keeps the last value of each until the process ends.
They are never logged, written to the AAS or returned
by the admin API.

### MQTT over TLS

A broker with an `mqtts://` base is connected with TLS 1.2 or later. Its
certificate must name the host of the base and come from a CA of the
system, or of the PEM file `devices.mqtt.ca`, which replaces the system's
for all device brokers and is read at the start. There is no switch to
accept any certificate. The handshake has 10 seconds after the connection
is made.

A broker that asks for a client certificate gets the one that
`devices.mqtt.certificates` has for its origin, `mqtts://host[:port]`, and
none if there is no entry. Since the operator names the origin, AID content
can not choose who sees a certificate. Unlike a password, it is not bound to
an AID: every AID interface with that origin uses it, and so does a browse
with a `base`. If the broker takes the certificate as a login, such as with
Mosquitto's `use_identity_as_username`, give that login only the topics that
all of them may use. The files are read again like those of the
[event brokers](#event-sources).

A password or a permission in `devices.writes.allow` for `mqtts://broker`
does not apply to `mqtt://broker`, and the other way round. The loop checks
take both as one broker if they have the default ports.

### OPC UA Certificates

A channel with a security policy needs DataLink's application certificate
and its RSA key (`opcua.certificate` and `key`). The certificate's URI
subject alternative name is the application URI DataLink sends, and the
servers must trust the certificate. DataLink does not create one, since a
certificate that changes with each replica would have to be trusted again
each time. The files are read at the start.

DataLink gets the server's endpoints over a channel without security, picks
the one with the AID's policy and mode, and checks its certificate before it
connects: the certificate must be valid now and be in `opcua.trust`, or be
issued by a CA in it. Either way it must name the host of the endpoint URL.
Only certificates that are CAs issue others, so the key of a pinned device
certificate can not vouch for another server. There is no trust on first
use and no switch to accept any certificate, since gopcua checks none
itself. A server that is not trusted fails the plan with an error that names
its certificate. Servers in containers often put only the container's own
host name in the certificate they create, as Microsoft's OPC PLC does; such
a server needs a certificate, or a host name, for the name DataLink
connects to.

gopcua does not reconnect secured sessions, since its reconnect does not
repeat the trust check. DataLink closes a lost secured session instead and
connects again, every 5 seconds while plans subscribe, through the
endpoints and the trust check; polled reads connect at their next read.

### AAS Side

DataLink authenticates to the AAS servers with OIDC client credentials
(`aas.auth.oidc`) or with mutual TLS. Any identity provider with a token
endpoint for the client credentials grant works, such as Keycloak, Ory
Hydra, Microsoft Entra ID, Okta, Auth0 or ADFS; `scopes`, `audience` and
`resource` cover what some of them ask for in the token request. The client
authenticates with a secret (`client_secret_basic`) or with a key that
signs an assertion (`private_key_jwt`, RFC 7523), an RSA key with RS256 or
a P-256 key with ES256, and must be registered at the provider for that
method: Okta and Hydra refuse another, and an Auth0 application may
default to `client_secret_post`, which DataLink does not send. Keycloak
and Hydra are tested; the others follow from their documentation. The assertion's audience is the token endpoint, as
RFC 7523 says and Okta and Entra ID expect, or `assertionAudience`, such as
the issuer for Keycloak 26, which follows the update of RFC 7523. Entra ID
identifies a certificate by its thumbprint (`x5t`) rather than a `kid`,
which DataLink does not send yet. The client credentials grant comes
from `golang.org/x/oauth2/clientcredentials`, in a transport that follows
the recipe of the AAS client's design: it sends the token only to the AAS
origins, fetches a new one shortly before the old one expires, and fetches
one more and repeats the request once after a 401, since the identity
provider may revoke a token at any time. If the new token is refused too,
as with a wrong audience, further refusals reach the caller and a new
token is fetched only after a wait of one second, doubling up to a minute
until a token works; after a failed token request, requests fail with its
error for the same kind of wait. So a broken setup does not cost a token
request per AAS request. Requests share one token request
at a time, and each waits for it no longer than its own deadline, so a
stalled identity provider does not hold up requests past theirs. The client
secret goes in the `Authorization` header only (`client_secret_basic`), and
a redirect of the token endpoint is not followed, so the secret reaches no
other host. The secret or key is read again for every new token, so a
rotated one needs no restart.

With `aas.tls.certificate` and `key`, DataLink sends a client certificate
to the AAS servers, the event feed and the identity provider when they ask
for one of its CA (mTLS); a server that asks for one of another CA gets
none, as Go does by default. `aas.tls.ca` replaces the system's CAs for all
three, so it must also hold the identity provider's CA, and is read at
startup. The certificate and key are read again for every TLS handshake,
so a certificate that cert-manager or another tool renews is used from the
next connection on, and once at startup, so that a wrong pair stops
DataLink there. If they can not be read later, such as between the writes
of a renewal that writes one file after the other, DataLink keeps the last
pair it read and logs a warning. Without
`clientSecret` and `clientKey`, the certificate authenticates DataLink at
the token endpoint (`tls_client_auth`, RFC 8705), which then must be
`https`. A provider can also bind the token to the certificate (RFC 8705,
section 3), which is tested with Keycloak. Connections that stay open keep
the certificate they started with, so after a renewal a new token can be
bound to the new certificate while requests still go over a connection
with the old one: where a server or gateway enforces the binding, a
renewal needs a restart of DataLink. BaSyx Go 1.1.7 serves plain
HTTP and does not check such a binding, so with BaSyx Go, mTLS ends at the
ingress or reverse proxy in front of it. Its identity needs read access to the
AIMC, AID and source submodels and write access to the sink elements. With
ABAC on BaSyx Go, the operator can restrict writes to exactly the sinks.
DataLink can not do more than its identity allows, whatever an AIMC says.

## Scaling

DataLink replicas are stateless and run the same configuration. Milestone 4
spreads the plans over them:

* Each replica registers itself with a lease and renews it. With
  `replicas.lease: kubernetes`, that is a Kubernetes Lease in the pod's
  namespace, named `<replicas.group>.<pod>`, with the group as the
  label `basyx.eclipse.org/datalink`. Each installation in a namespace
  needs its own group: with a shared one, its replicas would leave some of
  their AIMCs to the other installation's, which never run them. A Postgres
  advisory lock for installations without Kubernetes may follow.
* The live replicas are the members of a rendezvous hash. The unit of
  ownership is the AIMC submodel: all plans of one AIMC run on the same
  replica. Its ID is stable, unlike the positional plan IDs, and one owner
  per AIMC makes an AIMC's plans restart together.
  An AIMC goes to the replica with the highest SHA-256 of its name and the
  AIMC ID, so when a replica leaves only its AIMCs move, and one that joins
  takes AIMCs only from the others.
* When a lease expires, the remaining replicas recompute the hash and start
  the AIMCs they now own. With a lease duration of 15 s and a renewal every
  5 s, a killed replica's mappings move within the 30 s of #1.
* A replica counts another as live while it sees the other's Lease change
  within 15 s, by its own clock, so that the clocks of the nodes do not
  matter. It dates a change by the end of the sync whose list showed it, and a
  Lease seen for the first time by then too, not by its renewTime, and
  judges the others as of its last good sync. A
  replica counts itself as live only while its renewals land; it renews
  only after a good list, and a renewal whose answer came late counts once
  its next list shows it. Each sync's requests end within 2.5 s, so it steps down at
  most 12.5 s after its last renewal, before the others count it as gone.
  A new replica, and one whose renewals were 15 s apart, takes AIMCs only
  after 15 s: the others see its Lease within 7.5 s, and one cut off from
  the API server steps down by then. Its AIMCs do not run for that time,
  so a rolling update pauses each new pod's share for 15 to 20 s. A new pod
  is ready only once it counts itself, so the update stops the next old pod
  only then. A replica that
  stops deletes its Lease after its plans stopped, so the others take them
  at their next sync, within 7.5 s, and the replicas delete expired Leases, such as those of
  crashed pods.
* The pod's service account needs the verbs list, create, patch and delete
  on `leases` of `coordination.k8s.io` in its namespace.
* With Kubernetes leases the first evaluated value for each AAS sink
  is compared with a fresh GET of the target Property's `$value`. A match
  seeds unchanged-value suppression without counting a PATCH. The reads
  for one evaluation share a two-second deadline. Missing, denied, failed
  or late reads fall back to normal delivery. Further evaluations need
  no extra GET until the plan restarts. Sinks sharing a target within a
  plan use normal delivery because either could invalidate the other's
  read. With registries, suppression requires the same resolved endpoint.
  Device commands keep their own
  initialization rules. There is no extra read in single-instance mode.
* A resumed pod disregards its own expired lease even before the next
  sync. A read and a PATCH are separate requests. An obsolete repository
  response, overlapping owners, concurrent external writers or the loss
  of a response after a successful PATCH can still cause missed or repeated
  writes. This check assumes a fresh repository view and does not provide
  exactly-once execution.
* Each replica lists all AIMCs and follows all events, but compiles and
  runs only the AIMCs it owns, and drops events for the others. When the
  replicas change, it stops the AIMCs it no longer owns at once, even
  while the AAS can not be reached, and runs a full discovery, cancelling
  one that is running. Its writer checks the owner of each value before
  sending it and holds back values of AIMCs that moved, even while plans
  still wait for devices to unsubscribe; a stopping plan's values are
  dropped. So every replica must get all events: `feed`, `kafka`, or
  `mqtt` without a `clientId`. With `amqp` the replicas would
  share the queue's messages, and with one `clientId` take over each
  other's session, so both are refused.
* Limits and calls stay per replica: `aas.writes.maxPerSecond` holds for
  each, so three replicas may write three times as fast, and AIMCs on
  different replicas open their own connections to one device, which a
  device that takes one connection refuses. `POST /reload` and
  `GET /mappings` act on the replica that answers; to reach all, call
  each pod, such as through a headless Service.

The single-replica case is the same code with one member.

### Memory

When `events.resync` reads unchanged mappings again, the runners keep
their original plans while the reconfiguration loop holds the latest plans.
Keeping compiled Lua in both sets used memory proportional to the number
of mappings. Further resyncs replace the latest set.

#### Lua memory with 1,000 mappings

[Issue #90](https://github.com/eclipse-basyx/basyx-datalink/issues/90)
estimated a saving of about 70 MB after resync. The [eight-hour
runs](../benchmarks/reliability/results/memory/README.md) estimated live
heap from half the next GC target and compared different workloads.

We ran the same workload on Linux arm64 at `7415e46` and at that revision
with the compiler change from `35f0614`. Both builds predate the output
dependency analysis in #107. The table gives medians of three runs per build in MiB
([samples in bytes](../benchmarks/reliability/results/memory/lua-prototypes.csv)).
The live heap covers the main process. The container includes its Lua worker.

| Sample | Live heap before | After | Container before | After |
|---|---:|---:|---:|---:|
| Before resync (12 s) | 52.9 | 19.9 | 220.6 | 190.2 |
| After one resync (28 s) | 94.7 | 28.7 | 241.7 | 205.6 |
| After two resyncs (45 s) | 94.6 | 28.6 | 289.9 | 243.8 |
| Container peak over the run | — | — | 312.8 | 244.3 |

After two resyncs the main process retained 66.0 MiB less live heap.
Container memory fell by 46.1 MiB at that point. It varied more between
runs because Go can keep unused pages. All 1,000 final values were correct
in each run. These short runs used one shared script and forced collections,
so they say little about long-term peaks or worker caches with many
different scripts.

To reproduce the measurement, use the same fixture for both builds.

1. Build `7415e46` twice, once unchanged and once with
   `internal/luasandbox/luasandbox.go` from `35f0614`. Use Go 1.27.4 and
   the Dockerfile's build flags. In both test builds enable
   `collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsGC)` in
   `collectors.NewGoCollector` and add a local metrics handler that calls
   `runtime.GC()` on request. The release image has neither change.
2. Use the [MQTT fixture](../benchmarks/reliability/README.md#memory-over-hours)
   with BaSyx Go 1.1.7, PostgreSQL 18 and Mosquitto 2.0.21. Run
   `model.setup(["mqtt"], 1000)` and give every mapping the same
   transformation from `soak.py` (`lua("start")`). Keep the mappings
   unchanged and the broker and repository online.
3. On a dedicated VM with 1 CPU and 2 GiB RAM, start a fresh 1 GiB DataLink
   container for each run, in order A, B, B, A, A, B (A is before). Use
   `benchmarks/datalink.yaml` with metrics enabled, `GODEBUG=disablethp=1`,
   `GOMAXPROCS=1`, `lua.workers=1`, `aas.writes.maxPerSecond=10000`
   and `events.resync=15s`.
4. One second after readiness, publish 200 messages/s for 45 seconds
   round-robin across the topics, QoS 1, each a 256-byte JSON object with
   a changing string in `value`. At seconds 12, 28 and 45, read cgroup v2
   `memory.current`, trigger GC, then read `go_gc_heap_live_bytes` from
   `/metrics`. Read `memory.peak` before stopping the container. Verify
   three successful AIMC reads, 1,000 running plans at each sample and
   1,000 correct final values.

We also [measured the Go heap offline](../benchmarks/reliability/results/memory/lua-script-heap.csv)
after #107, comparing `2eed613` with that revision plus the change to
`luasandbox.Compile`. For 1,000 scripts configured to run in workers,
the median heap increase fell from 70.79 to 2.64 MiB for verified blocks
and from 70.33 to 2.01 MiB for the all-input fallback. This measures one
set of loaded scripts. There was no execution, worker process, resync or
container in this comparison.

Each sample used a fresh Go 1.27.4 test process on macOS arm64 with
`GOMAXPROCS=2`. We used `studioFlow` from `internal/runtime/outputs_test.go`.
For the fallback we replaced `sources["Current"]` with
`sources["Cur" .. "rent"]`. We checked for five verified results or a nil
dependency map respectively. After ten warm-up compilations we ran GC
and read `runtime.MemStats.HeapAlloc`. We compiled 1,000 separate
`strings.Clone` copies with one shared worker pool, ran GC and read
`HeapAlloc` again, calling `runtime.KeepAlive` on the script slice after
the second read. Each figure is the median difference across three runs.

#### Sizing

The earlier eight-hour runs measured container memory at 1,000 MQTT
updates per second across 1,000 mappings to AAS Properties. The Lua run
included outages and mapping changes and predates the change above.
Keep the same headroom until a comparable long run measures peaks.

| | Container, median | Highest | Suggested limit |
|---|---|---|---|
| Without transformations | 120 MiB | 240 MiB | 512 MiB |
| Each mapping with a small Lua transformation, 2 workers in use | 295 MiB | 470 MiB | 1.5 GiB |

* The peaks come from the full rediscovery every `events.resync`, which
  compiles all mappings again next to those that run.
* The limit with transformations leaves room for the 4 workers of the
  default configuration at their limit; see
  [Transformations](#transformations). With other settings, add
  `lua.memoryLimitMiB` plus 30 MiB for each of the `lua.workers` to
  DataLink's own memory.
* Queues for [ordered delivery](#ordered-delivery-to-aas-properties) and
  large values need more.

The image sets `GODEBUG=disablethp=1`. With transparent huge pages set to
`always`, Linux backs memory again that Go has returned, and the container's
memory grows although DataLink does not use it. Set the variable yourself if
you run the binary without the image, and keep it if you set `GODEBUG` for
something else. Go reads it only when the program starts. To check for a
leak, look at `go_memstats_next_gc_bytes` and `go_goroutines` rather than
the container's memory.

## Admin API

The admin API is an HTTP API with an OpenAPI description. Its first slice,
`POST /browse` for OPC UA, comes right after OPC UA in milestone 2, so that
Studio can discover the properties of an asset early; the rest follows in
milestone 3. A sketch:

| Request | Purpose | Role |
|---|---|---|
| `GET /mappings` | status of all plans on this replica | `viewer` |
| `GET /mappings/{id}` | status of one plan | `viewer` |
| `POST /reload` | run a full discovery | `operator` |
| `POST /dry-run` | evaluate an AIMC mapping given in the body once, without writing | `device` |
| `POST /read` | read one AID property once | `device` |
| `POST /browse` | list OPC UA nodes or MQTT topics of an AID interface | `device` |
| `GET /healthz`, `GET /readyz` | probes | none |
| `GET /metrics` | Prometheus | none, on a separate port (`metrics.listen`) |

Every call except the probes and metrics needs a bearer token from the
configured OIDC issuer, with the roles in a configurable claim. Dry runs,
reads and browsing reach devices with the bound credentials, so they need
the `device` role, not just `viewer`. They go through the same allowlist and
credential bindings as the plans: a dry run can not reach anything a stored
AIMC could not. A dry run runs the caller's Lua, with the limits of
[Transformations](#transformations), so the role is for those who may write
AIMC submodels. Dry runs run one transformation at a time, which leaves
workers for the plans.

The API listens on `admin.listen` (`:8081`) and serves its OpenAPI
description at `GET /openapi.yaml`. The probes and the description need no
token, so the listener runs also without authentication configured, and
then serves only them; DataLink logs that at startup. An empty
`admin.listen` turns the listener off.

With `admin.oidc`, a caller sends an access token of `issuer` whose `aud`
has `audience`, signed with an asymmetric key of the issuer (RS, ES, PS or
EdDSA). The keys come from `jwksUrl`, or from the `jwks_uri` that discovery
at the issuer gives. DataLink fetches them at the first token, and again
when no key verifies a token, such as after the issuer rotated its keys,
but at most every 10 seconds, so that forged tokens do not make it ask the
issuer for each. The fetch does not depend on the caller's request. Keys
it can not use, such as encryption keys or keys of other algorithms, are
left out. While
the keys can not be fetched, requests get 503. The audience should be one
that only DataLink accepts, not that of the AAS API, so that a token for
another service does not reach the admin API. `jwksUrl` is for an
issuer that DataLink can not reach at its own address, such as a Keycloak
whose public hostname differs from the one inside the cluster. The URL the
keys come from must be https, or http on localhost. The roles are read from
`rolesClaim`: a claim of that name, such as an Auth0 claim named by a URL,
else a path of claims split by dots, such as `realm_access.roles` (the
default) or `resource_access.datalink.roles` for Keycloak's client roles.
The claim is a list of strings or one string of roles split by spaces. The
roles are named `datalink-viewer`, `datalink-operator` and
`datalink-device`, so that the generic names of other applications in the
same realm do not grant them, and none includes another. Each refused
request is logged at info level with its route and reason, and a missing
role with the roles the token has, so that a claim or role name that does
not match shows in DataLink's log. The token is not logged.

The static token `admin.token` (from an environment variable, a file or
Vault, like other secrets, at least 16 characters, read at the start) has
every role. It is for a
single operator or development; it can not be used together with
`admin.oidc`. As for other settings, `DATALINK_ADMIN_TOKEN_FILE` or
`DATALINK_ADMIN_TOKEN_ENV` set its source.

`GET /mappings` lists each plan on this replica, sorted by ID, with its
state (see [Errors and Status](#errors-and-status)) and since when, the
error and the stale source or failing sink, an invalid plan's findings,
and the numbers of sources and sinks. A plan that is being stopped, such
as one replaced by a changed mapping, is listed in its last state until it
has stopped. `GET /mappings/{id}` gives one; the ID is base64url-encoded, with or
without padding, as AAS Part 2 encodes identifiers, since an AIMC ID may have
slashes that proxies decode. `POST /reload` starts a full discovery on the
replica that answers and returns 202 without waiting for it; it does not
read the configuration again, which needs a restart.

### Source observations

Both mappings routes return `sourceValues` keyed by SourceId. Each entry
keeps its decoded `value` and `at`, the local time the update reached the
runner. An older client can keep reading these fields and ignore the new
ones. DataLink still passes only the decoded values to `aimc_main(sources)`
and to sinks. No AID or AIMC changes are needed.

| Optional field | Meaning |
| --- | --- |
| `receivedAt` | When DataLink received the poll result or push. A runner joining a shared poll gets the original receipt time, even if its own `at` is later. |
| `sourceTimestamp` | When the OPC UA source assigned the value or status its timestamp. |
| `serverTimestamp` | When the OPC UA server knew the value or status to be accurate. |
| `statusCode` | The complete unsigned 32-bit OPC UA status, including Good subcodes and information bits. Zero is Good. |
| `severity` | `Good`, `Uncertain` or `Bad`, from the status code. |

The new timestamps use UTC RFC 3339 with up to nine fractional digits.
OPC UA DateTime has 100 ns resolution. DataLink preserves those timestamps
and leaves out the separate picosecond fields. An absent field means
unknown. Plain MQTT text and ordinary Modbus registers have a receipt time
only. A successful transfer says nothing about measurement quality.

DataLink requests both OPC UA timestamps on reads, monitored items and
refreshes after reconnect. Each delivered update carries its own metadata
through the ordered queue or replaces the previous pending update as a
whole. A new reading can have the same value and different timestamps.
A server may send no notification while a value stays unchanged.

An Uncertain or Bad status, a decoding error or a failed read leaves the
last usable value and all its times intact. `sourceFailures` records the
failure by SourceId with its own `at`, `error` and available metadata, even
before the first usable value. The runner omits the failing source from
evaluation until the next successful observation clears the failure.
A connection error alone has no native measurement status.

Both routes include `sourceFreshness` only for sources outside their
[configured limits](#source-freshness). Each SourceId gives the `reason`
(`silence`, `sourceAge`, `missingTimestamp` or `futureTimestamp`), effective
`limit`, current `age` when measurable, and `since` in UTC. Durations use
the same units as the configuration. A timeout creates no synthetic
reading or failure. A rejected observation carries its own metadata
in `sourceFailures`. A usable observation clears both diagnostics.

Both routes also return `outputs` by SinkId. The [OpenAPI schema](../internal/admin/openapi.yaml)
lists the reasons. Read each entry in three parts.

* `inputs` and `dependencies` identify direct pairs, verified reads or
  the conservative `all` fallback. Current `quality`, `freshness`,
  `receivedAt` and `sourceTimestamp` describe the latest input evidence.
  Check `reason` and the source diagnostics for a rejection or expiry.
  A timeout alone has no evaluation time.
* `lastUsable` keeps the evidence for the last usable calculation.
  A new calculation has its own `evaluatedAt` and local `sequence` even
  if the scalar repeats. A device poll with an unchanged value updates
  input evidence without another calculation or command. If one input
  changed while another was unavailable, an equal recovery can show
  `waiting` until the next calculation with usable inputs.
* `pending`, `active`, `failed` and `written` carry the observations
  for a waiting, in-flight, failed and successful delivery respectively.
  The AAS writer's active item includes its rate-limit wait. A retry
  retains its original observation. A newer pending value can supersede
  it. For ordered commands, the newest pending step is shown. If its
  replacement omits that sink, an outstanding step in the running
  sequence becomes visible again. A failure stays until success. Only a successful write advances
  `writtenAt` and the corresponding scalar in `sinkValues`. A skipped
  duplicate does not relabel an earlier write.

These snapshots add no payloads or credentials. A sequence resets with
the runner and identifies a local decision only. Independent PATCHes
can leave a reader with parts of different samples. See the
[mixed-sample control](freshness-camel.md#control-for-mixed-samples).
An exact target reference and a sequence carried only by a companion
entry cannot establish correlation across those writes.

### Browsing and one-off reads

`POST /browse` takes either a model reference to an interface of a stored
AID (`interface`) or a `base`. With a reference, DataLink reads the AID
submodel as `POST /read` does and takes the base and the security of the
interface's EndpointMetadata from it, and the browse connects as a plan
would: OPC UA with the channel security of `uav_channelsec` and the login of
`uav_authentication`, MQTT with the credential bound to its `basic` scheme
(the first by name if there are several). A reference that points to no AID
1.2 interface, to one with another binding, without a base or with security
DataLink does not support, or whose submodel can not be read, gives 422. With a base,
the browse connects without security and credentials, but for `mqtts` with
[TLS and the broker's client certificate](#mqtt-over-tls). For OPC UA it takes
a node ID, the Objects folder by default, and lists the objects and
variables one level below it, each once, at most 1000, with `truncated` set if there are more. It follows
the server's continuation points. Each node has its node ID, the href for
an AID form (`?id=…`, with `%`, `#`, `&`, `+`, spaces and control
characters encoded), its browse and display names and its node class. With
the node's browse path in the request (`/Objects` for the default), each
node also has its own, escaped as OPC 10000-4 A.2 writes it, for
`uav_browsePath`. A variable also has whether the browse's session can
read and write its value, its data type by name, and the AID type DataLink
reads its values as: that of the first base type among the data type's
supertypes, `array` for a value rank of one or more, and none for data
types DataLink does not read or a variable it can not read. Attributes are
read 100 at a time, under the servers' limits per request; if they can not
be read, the nodes come without them.

Browsing goes through the allowlist. It uses a plan's session to the
server with the same security and login if there is one, else a session of
its own that it closes afterwards, so that browsing leaves no sessions
behind. At most 4 browses run at once; more get 429. A request has 15 seconds, and
stopping DataLink ends it. An address outside the allowlist gives 403,
without the resolved address, an unknown node 404, and a server that can
not be reached or refuses the browse 502, as does a name that does not
resolve, an untrusted certificate or a missing credential. Studio's side is
[eclipse-basyx/basyx-studio#301](https://github.com/eclipse-basyx/basyx-studio/issues/301).

With an `mqtt://`, `tcp://` or `mqtts://` base, `POST /browse` lists the topics of the
broker instead: DataLink subscribes the request's `filter` (`#` by default,
with `+` and `#` as MQTT 5.0 4.7 allows them), listens
for 5 seconds and lists the topics it got messages on, retained ones
included, by name, at most 1000, with `truncated` set if there were more
or topics longer than 1024 bytes. Topics that publish nothing meanwhile are
missing, which is why the caller names the filter and Studio says so.
Shared, queued and exclusive subscriptions (`$share`, `$queue`,
`$exclusive`) are refused with 400, since they would take messages from
other subscribers. The credential is read for each browse and sent only
to the binding's origin, as for the plans. Each topic has the href for an AID form, the topic after
a `/`, so that a topic with a leading `/` or a colon stays as it is, and the
AID type its payloads agree on: `integer` only where every number was
written without a fraction or exponent, `number` where some were not, none
where they disagree or DataLink can not read them. A payload that is not JSON suggests `string` with the content type
`text/plain`, which the form then needs; a message's own content type is
passed on. `nodes` is empty. The connection is DataLink's own, closed
afterwards, through the allowlist, with the limit of 4 and the 15 seconds
of OPC UA browsing; a broker that refuses the connection or the
subscription, or closes the connection while DataLink listens, gives 502.
DataLink holds at most 16 messages it has not looked at, so a busy broker
waits rather than fill the memory, and drops those left when the listening
ends.

`POST /read` takes a model reference to a property of a stored AID and
reads it once, as a plan would. `POST /dry-run` takes a
MappingConfiguration in the AAS JSON format, compiles it as a plan, reads
each source once, runs the transformation and gives each source's value or
error and the lexical value each sink would be written, or why the value
does not fit the sink's value type; nothing is written. Sources that could
not be read are left out of the evaluation. A failed device read
suppresses dependent results even if Lua supplies a default. Dry runs
use the same [dependency rules](#output-observations) as a plan. An
ordered direct mapping needs all inputs before the dry run prepares
any request. Dry runs have no stored mapping ID for the optional YAML checks. The mapping
need not be stored, so Studio can try an edit before saving it, but its
sources and sinks must point to stored submodels: the device addresses and
the credential bindings come from stored AIDs, so a caller with the
`device` role reaches only what a stored AIMC could. AAS sources are not
read, since DataLink would read them with its own identity and not the
caller's. With a transformation, a sink value that does not fit means that
nothing would be written, as in a plan, so the other sinks get no value.
An MQTT source gives the next message on its topic within 10
seconds, or the retained one if no plan subscribes the topic yet. Reads
and dry runs share the limit of 4 at once and the 15 seconds with
browsing. No answer of browse, read or dry run has the address a name
resolved to or the DNS server asked, also when a device refuses the
connection or a name does not resolve; browse and read log it. A read
answers 422 for a reference that does not point to a readable AID
property, 403 outside the allowlist, 504 without an answer, CAN frame or MQTT message
in time and 502 for other errors of the device. A dry run of an invalid
mapping answers 422 with its findings and reads nothing.

Studio calls this API from its AIMC view and its editor, through an HTTP
connection bound to the app. That integration needs an ADR in Studio, since
Studio's ADR 0055 keeps live device access out of Studio.

## Observability

* Logs: `log/slog` with JSON output, one record per plan state change, with
  the plan ID and the error that caused it. Further errors while the state
  stays the same are not logged again, so a failing plan does not flood the
  log; failed writes are logged per retry. Payloads are logged only at debug level. Error
  text is cut to 1 KiB, since a transformation can raise an error of any
  size, and decoding errors name the type and length of a value rather
  than quote it.
  A Lua timeout identifies the execution deadline or the worker response
  deadline, both limits, the parent round trip (`roundTrip`) and whether
  DataLink ended the worker (`workerTerminated`). The evaluation span
  carries the same error and plan ID. On an execution timeout the worker
  reports elapsed time (`workerElapsed`) and process CPU time (`workerCPU`,
  user and system across all threads) from receipt of the request through
  evaluation. If the watchdog fires as the reply arrives, DataLink keeps
  the timings from a complete timeout reply. Without one both are
  `unavailable`, as is CPU time when the system cannot supply it.
* Metrics, with OpenTelemetry's instruments and its Prometheus exporter, at
  `GET /metrics` on `metrics.listen`:
  * `datalink_plans{state}`, the plans on this replica by state;
  * `datalink_evaluation_duration_seconds{result}`, evaluations by result
    (`ok`, `error`, or `waiting` for a source a transformation needs);
  * `datalink_lua_errors_total`, evaluations that failed in the
    transformation: an error it raised, its time limit, or a result that is
    no table of SinkIds or does not fit its sink's type. An error it raises
    while a source has no fresh value counts as `waiting` instead, since
    DataLink can not tell it from reading the missing value;
  * `datalink_reads_total{endpoint,result}`, the values and errors sources
    delivered, by the origin of the device's endpoint, or `aas` for an AAS
    source, and `ok` or `error`;
  * `datalink_writes_total{result}`, writes to the AAS: `ok`, `refused` by
    the server, or `failed` and retried. The AAS client picks the server,
    so writes are not by endpoint;
  * `datalink_sources_stale` counts sources outside their configured
    freshness limits on this replica. `datalink_freshness_transitions_total{result}`
    counts entries into that state (`stale`) and recoveries (`recovered`).
    Stopping a runner removes its sources without counting a recovery.
  * `datalink_source_replaced_total` counts source updates (values or
    errors) overwritten before evaluation, including repeated samples.
  * `datalink_sink_replaced_total` counts changed AAS values that replace
    a waiting value. Retrying a failed PATCH adds no replacement.
  * `datalink_sink_unchanged_total` counts values suppressed because they
    match the waiting value or the last written or recently refused value.
  * `datalink_writes_delayed_total` counts each selected AAS write that
    waits for a rate-limit tick once, even across retries. A delay alone
    does not imply a lost value.
  * `datalink_writes_pending` counts outstanding AAS values on this replica,
    including the active write while it waits for a tick or a response.
    `datalink_writes_oldest_seconds` measures seconds since the oldest
    entered the writer, including backoff. Both gauges read zero when empty.
  * `datalink_queue_pending` and `datalink_queue_oldest_seconds` count
    admitted source updates in ordered mappings and the age of the oldest.
    They include active updates, so do not add them to the writer gauges.
    `datalink_queue_overflows_total` counts incoming updates dropped at capacity.
    Evaluation duration for these mappings includes waiting for the writer.
  * `datalink_connections{protocol}`, the MQTT, Modbus, EtherNet/IP, S7 and OPC UA
    connections DataLink holds. MQTT connections and unsecured OPC UA
    sessions reconnect on their own and count while they do, so a broker
    or server that is down shows in the read errors rather than here.
    HTTP connections are pooled by `net/http` and not counted;
  * `datalink_event_lag_seconds`, from the time of a change in an event of
    BaSyx Go until DataLink takes the event. Events from before DataLink
    started, which the feed and Kafka read again, are left out;
  * the Go runtime and the process.

  The metrics name device origins but no values. Like the probes they need
  no token, so the port should be reachable only by the monitoring.

  To see which stage replaces updates, graph the two rates in updates per
  second with PromQL. These series carry no mapping, topic or value labels.

  ```promql
  rate(datalink_source_replaced_total[5m])
  rate(datalink_sink_replaced_total[5m])
  ```

  For a single source and sink sending distinct values, compare successful
  reads with successful writes after drain. With no errors or empty
  updates, subtract both replacement counts and
  `datalink_queue_overflows_total` from the gap. Failed or empty source
  updates can also overflow. Check errors and retries separately.
  Messages sent but never delivered to the runner are a separate gap.
* Traces, with OpenTelemetry over OTLP/HTTP to `traces.endpoint`, the
  collector's URL for traces, used as it is:
  * `evaluate`, a span per evaluation, with the plan, its result as in the
    metrics, and the error. The last value or error of each source since
    the evaluation before is a `read` event, at the time it came, with the
    SourceId and endpoint;
  * `write`, a span per attempt to write a sink, under the evaluation that
    gave the value, with the plan, SinkId, submodel and path, and the error
    if the server refused the write or it failed.

  Spans name no values, like the logs above debug level. The `OTEL_`
  variables of the OpenTelemetry SDK set the headers, such as a token,
  certificates, the sampler and resource attributes; the service name is
  `datalink` unless they set one. By default every evaluation is traced,
  and a collector that is down loses spans, not evaluations: the batches
  are sent apart from them and dropped when the queue is full.
* `readyz` is ready once a discovery has been applied, fully or in part,
  and the replica counts itself live (see Scaling); until then, also while
  discoveries fail or it has stepped down, it is not. `healthz` reports
  the process alive.

## Packages

DataLink is a service, not a library. All packages are `internal`:

| Package | Purpose |
|---|---|
| `cmd/datalink` | the binary: configuration, wiring, signals |
| `internal/config` | DataLink's configuration file and environment |
| `internal/aimc` | AIMC 2.0 submodel → mapping model |
| `internal/aid` | AID 1.2 interfaces and property definitions |
| `internal/aasclient` | reaching submodels in a repository or at the endpoints of their descriptors, OIDC toward them |
| `internal/discovery` | finding AIMC submodels in registries or a repository |
| `internal/plan` | compiling a mapping into a plan, fingerprints |
| `internal/aasutil` | children, semantic IDs and reference targets of submodel elements |
| `internal/runtime` | supervisor, runners, last source values |
| `internal/endpoint` | the pool, poll scheduler, circuit breakers, decoding |
| `internal/luasandbox` | compiling and running `aimc_main`, the worker processes |
| `internal/writer` | writes to the AAS with coalescing and rate limits |
| `internal/events` | event sources |
| `internal/reconfig` | discovery, resync and events applied to the supervisor, deduplication |
| `internal/netguard` | the allowlist dialer |
| `internal/modbussim` | a minimal Modbus TCP server for tests and the demo |
| `internal/mqtttest` | a minimal MQTT 5 broker for tests |
| `internal/telemetrytest` | what the instruments and spans recorded, for tests |
| `internal/opcuasim` | a minimal OPC UA server for tests and the demo, on gopcua's server |
| `internal/snmpsim` | a minimal SNMPv1 and SNMPv2c agent for tests, on gosnmp's codec |
| `internal/iolinksim` | a minimal IO-Link master for tests: process data and parameters of its REST API |
| `internal/secrets` | credential bindings and secret providers |
| `internal/admin` | the admin API |
| `internal/dryrun` | one-off reads and dry runs for the admin API |

`internal/endpoint` holds HTTP, MQTT, Modbus, OPC UA, CAN, EtherNet/IP, Siemens S7, BACnet/IP, SNMP, IO-Link and AAS
reads in one package. Modbus, OPC UA, CAN, EtherNet/IP, Siemens S7, BACnet/IP, SNMP and IO-Link have files of their
own. The bindings share the
pool, its lock and the value conversion, so splitting them into packages
would mostly move that shared code around.

The model packages (`aimc`, `aid`, `plan`) work on the types of
[aas-core3.2-golang][aas-core] and do no I/O, so they are tested with
submodels from files.

## Dependencies

Each dependency is added to NOTICE.md and cleared with the Eclipse
Foundation in the change that first uses it.

| Area | Module | License | Milestone |
|---|---|---|---|
| AAS API | `github.com/eclipse-aascw/aas-client3.2-golang` | MIT | 1 |
| AAS types | `github.com/eclipse-aascw/aas-core3.2-golang` | MIT | 1 |
| Lua | `github.com/yuin/gopher-lua` | MIT | 1 |
| MQTT | `github.com/eclipse/paho.golang` | EPL-2.0 or EDL-1.0 | 1 |
| Configuration | `go.yaml.in/yaml/v3` | MIT and Apache-2.0 | 1 |
| OPC UA | `github.com/gopcua/opcua` | MIT | 2 |
| AMQP | `github.com/Azure/go-amqp` | MIT | 2 |
| Kafka | `github.com/twmb/franz-go` | BSD-3-Clause | 2 |
| CAN | `golang.org/x/sys/unix` (Linux) | BSD-3-Clause | #45 |
| EtherNet/IP | `github.com/otfabric/go-ethernetip` | MIT | #47 |
| Siemens S7 | `github.com/otfabric/go-s7comm`, `go-cotp` and `go-tpkt` | MIT | #46 |
| BACnet/IP | `github.com/otfabric/go-bacnet` | MIT | #43 |
| SNMP | `github.com/gosnmp/gosnmp` | BSD-2-Clause, BSD-3-Clause (code from Go's ASN.1 package) | #42 |
| OIDC | `golang.org/x/oauth2` | BSD-3-Clause | 3 |
| Admin tokens | `github.com/coreos/go-oidc/v3` | Apache-2.0 | 3 |
| Telemetry | `go.opentelemetry.io/otel` and exporters | Apache-2.0 | 4 |
| Metrics endpoint | `github.com/prometheus/client_golang` | Apache-2.0 | 4 |
| Tests | `github.com/testcontainers/testcontainers-go` | MIT | 2 |

paho, go-amqp and franz-go are the libraries BaSyx Go uses for the same
brokers, and go-oidc the one it verifies tokens with. HTTP, Vault's API
and the Kubernetes Leases use `net/http`. Modbus TCP needs only the four read
and four write functions, a few lines of framing, so DataLink implements them rather than
adding a library, and dials through the allowlist like HTTP and MQTT.

## Testing

* Unit tests for the model packages run on submodels from files. The PM-200
  demo shell of Studio (`test-setup/fixtures/open/studio-asset-interfaces.json`
  in BaSyx Studio) is copied into `testdata/` and kept in sync, so that what
  Studio writes is what DataLink is tested with.
* The Lua sandbox is tested with the scripts Studio's block editor generates,
  and with scripts that try to escape it (file access, `load`, endless loops,
  deep recursion, huge tables). An integration test runs scripts that
  allocate without end in a container with 256 MiB, where another mapping
  must keep delivering.
* Runners, the scheduler and the writer are tested with fake endpoints and a
  fake clock. In the spike they use fake endpoints and short real delays,
  set for the tests, and wait for events rather than sleeping. Where a test
  checks that something does not happen, such as a retry within a window,
  it waits for that window.
* Integration tests use testcontainers: BaSyx Go with the event feed enabled,
  Mosquitto and an HTTP mock, and BaSyx Go with ABAC behind each identity
  provider of BaSyx Go's examples that runs in a container: Keycloak, with
  a client secret, with a client key and with a client certificate, and Ory
  Hydra. With the certificate, Keycloak serves HTTPS and authenticates
  DataLink by it, and BaSyx Go is behind a proxy in the test that requires
  it (mTLS), as an ingress would. Their tokens expire
  after 15 seconds, so the tests see DataLink replace them before BaSyx Go
  refuses one, and a proxy refuses one write with 401 to see DataLink get a
  new token and send it again. Entra ID, the third provider of the
  examples, needs a tenant and is not tested. The Modbus and OPC UA clients are tested
  against `internal/modbussim`, `internal/opcuasim`, `internal/snmpsim` and `internal/iolinksim`, servers in the test
  itself. A restarting or hanging device is a proxy in the test that cuts
  the connection or stops forwarding. They check the acceptance criteria
  of #1, such as values
  arriving within one polling interval and reconfiguration without restart.
  They have the build tag `integration` and run in their own CI job
  (`go test -timeout 15m -tags integration ./cmd/...`). The first one runs DataLink
  against BaSyx Go with the feed: writes to sinks restart nothing, a changed
  mapping restarts only its plan, and a deleted AIMC stops its plans.
  Another runs it against BaSyx Go's registries, behind a proxy in the test
  whose address the descriptors' endpoints have, and reads the HTTP device
  and dry runs a changed mapping through the admin API, whose result must
  not reach the AAS; another with BaSyx Go
  publishing its events to each broker it supports, with the versions of
  its examples: Mosquitto, RabbitMQ 4.2 through an exchange to DataLink's
  own queue in a virtual host, with a user for each side, and Kafka 4.1
  with three partitions. Each broker runs a second time with DataLink
  connecting over TLS, trusting a CA that the test generates, and to Kafka
  with SCRAM-SHA-512. There each broker requires a client certificate of
  that CA, which DataLink sends. Another calls the admin API with an access token of
  Keycloak, whose issuer is the address inside the network, with the keys
  from `jwksUrl`. Another gets a token from Keycloak over HTTPS with the
  client certificate alone and checks that it is bound to the certificate.
  The MQTT clients are tested against
  `internal/mqtttest`, a minimal broker in the test.
  Another writes to, reads from and browses a Mosquitto that takes the
  client certificate as the login.
* A failover test runs two replicas in a kind cluster, with BaSyx Go beside
  it, and AIMCs that copy AAS sources to sinks. A replica that is stopped
  hands its AIMCs over within 20 s; one frozen with `SIGSTOP`, as after a
  crash or a hang, within 45 s, and the others delete its expired Lease.
  It has the build tags `integration` and `kubernetes` and runs in its own
  CI job.
* CI runs `gofmt`, `go vet`, golangci-lint, `go test -race`, govulncheck
  and the REUSE check. The Go checks come with the first code, since `go vet` and
  `go test` fail on a module without packages.

## Milestones

The milestones of #1, with what each one delivers in terms of this design.

1. **Spike.** One binary against one BaSyx Go, in the single-repository setup
   with the AIMC found by `GetAllSubmodelsReference` and its semantic ID. HTTP and MQTT
   device sources, AAS sources, Lua, value writes, the allowlist, and
   credentials from environment variables and files (the demo's HTTP
   interface uses `basic_sc`). No event source yet; `events.resync` picks up
   changes. A Docker Compose file runs BaSyx Go, Mosquitto and an HTTP mock
   with the PM-200 demo: its MQTT mapping and its Lua mapping over HTTP run,
   and its Modbus and OPC UA mappings report their bindings as not yet
   supported. The demo's AID uses the hosts `pm-200.local` and
   `broker.local`, which the Compose network provides as aliases.
2. **Protocols and reconfiguration.** Modbus TCP, OPC UA with subscriptions,
   then the first slice of the admin API: `POST /browse` for OPC UA behind a
   static token, for property discovery in Studio. Then registry discovery,
   the four event sources and fingerprint-based restarts.
3. **Admin API and security.** The rest of the admin API and its roles,
   OIDC and mTLS toward the AAS, the origin check for AAS endpoints, the
   Studio integration.
4. **Scale and delivery.** Leases and rendezvous hashing, Kubernetes secrets
   and Vault, OpenTelemetry, a signed multi-arch image with an SBOM, a Helm
   chart and an entry in the BaSyx starter kit.

The allowlist and the credential bindings come in milestone 1 rather than 3,
because from the first run DataLink connects to addresses taken from AAS
content.

## Changes to the Plan in #1

* No stored checkpoint for the event feed. DataLink starts following events
  before its full discovery at startup, so it never needs to resume (see
  [Event Sources](#event-sources)).
* Writes are coalesced and rate-limited, not batched, since Part 2 has no
  operation to write several element values by path in one request (see
  [Writing Values](#writing-values)).
* The allowlist and environment/file secrets move from milestone 3 to 1.
* Writing from the AAS back to the asset is a goal after the MVP rather than
  a non-goal.
* `POST /reload` runs a full discovery but does not read the configuration
  again: much of it, such as the AAS servers, the event source and the
  listener, is set up once at startup, so a change needs a restart.
* Credential bindings name the origin they are for, in addition to the AID
  submodel, interface and scheme.
* The unit of ownership across replicas is the AIMC submodel, not the single
  mapping.

## Open Questions

* Should DataLink also write its status to the AAS, such as a status
  submodel per AIMC? (from #1)
* Sinks other than `Property`: which kinds are needed first?
* AAS sources are polled. Should they follow the event source instead, which
  would make AAS-to-AAS mappings react immediately but needs a read per event?

[issue]: https://github.com/eclipse-basyx/basyx-datalink/issues/1
[aas-client]: https://github.com/eclipse-aascw/aas-client3.2-golang
[aas-core]: https://github.com/eclipse-aascw/aas-core3.2-golang
[gopher-lua]: https://github.com/yuin/gopher-lua

## Testing MTConnect with the reference agent

Run this optional test from the repository root with Docker. The
[reference agent](https://github.com/mtconnect/cppagent/tree/v2.8.0.7)
runs separately. Its OKUMA adapter receives a spindle speed via SHDR
on the container's loopback interface.

```sh
(
  set -e
  dir=$(mktemp -d)
  curl -fsSL https://raw.githubusercontent.com/mtconnect/cppagent/v2.8.0.7/demo/agent/Devices.xml -o "$dir/Devices.xml"
  cat > "$dir/agent.cfg" <<'CFG'
Devices = /mtconnect/config/Devices.xml
SchemaVersion = 2.7
Port = 5000
Adapters {
  OKUMA {
    Port = 7878
    Host = 127.0.0.1
    ReconnectInterval = 500
  }
  Mazak {
    Port = 7879
    Host = 127.0.0.1
  }
}
logger_config {
  output = cout
  level = warning
}
CFG
  agent=$(docker run -d -p 127.0.0.1:15049:5000 -v "$dir:/mtconnect/config:ro" \
    mtconnect/agent@sha256:f607c14465fd490e8539307ae86a0ca8e531bdc9fb65190a2f118c06be25acfe)
  trap 'docker rm -f "$agent"' EXIT
  docker exec -d "$agent" sh -c 'while :; do echo "|avail|AVAILABLE|S1speed|1200"; sleep 1; done | nc -l -s 127.0.0.1 -p 7878'
  for i in $(seq 1 30); do
    curl -fs http://127.0.0.1:15049/OKUMA/current | grep -q 'dataItemId="LS1speed"[^>]*>1200<' && break
    sleep 1
  done
  DATALINK_TEST_MTCONNECT=1 go test -count=1 -run MTConnect ./internal/endpoint
)
```

## Testing CAN with can-utils and socketcand

On an isolated Linux test machine with iproute2 and can-utils, create a
disposable virtual bus. Never use a physical bus for this test. Run
`candump -L vcan0` in another terminal. For the TCP test start
`socketcand -i vcan0 -l lo -p 29536 -n` there as well, using a version
supporting `fdframe` and `fdsend` (tested at upstream commit
`343fad6ff62fb3dd1275c4e33a08dc382c987020`). The daemon needs CAN BCM
at startup and CAN RAW for the frame exchange.

```sh
sudo ip link add dev vcan0 type vcan
sudo ip link set vcan0 up
DATALINK_TEST_VCAN=1 go test -count=1 -run TestCANVcan ./internal/endpoint
DATALINK_TEST_VCAN=1 DATALINK_TEST_SOCKETCAND=1 go test -count=1 -run TestCANVcan ./internal/endpoint
```

The test uses `cansend` to exercise ID and format filtering and short
frames. Look for `123#AA5E0155` and an extended FD frame with ID
`00000123` and data `112233445566778899002DAA` from each run. Stop the
daemon and candump, then remove the test bus with `sudo ip link del vcan0`.

## Testing EtherNet/IP with cpppo

Start this disposable Python simulator on loopback in a Python 3.11
virtual environment. The test changes the simulated values.

```sh
python -m pip install cpppo==6.0.0
python -m cpppo.server.enip --no-config -U -a 127.0.0.1:44847 -p \
  Temp=REAL Setpoint=REAL Count@100/1/5=DINT Limit@100/1/6=DINT \
  Enabled=BOOL 'Samples=INT[4]'
```

In another terminal run the following from the repository root.
It checks both direct access and routed requests through slot 0,
including a missing tag and recovery.

```sh
DATALINK_TEST_CPPPO=1 go test -race -count=1 -run TestENIPCpppo ./internal/endpoint
```

## Testing the S7 extension with Snap7

Run this disposable fixture with Python 3.12 and `python-snap7==2.0.2`
(the native Snap7 wrapper) in a virtual environment. It binds only to
loopback. The test writes to all four simulated memory areas.

```python
import ctypes
import struct
import time
import snap7
from snap7.type import SrvArea

server = snap7.server.Server()
buffers = {}
for area in (SrvArea.DB, SrvArea.PE, SrvArea.PA, SrvArea.MK):
    data = buffers[area] = (ctypes.c_uint8 * 512)()
    data[:4] = struct.pack(">f", 23.5)
    data[8:14] = b"\x08\x04Test"
    server.register_area(area, 1 if area == SrvArea.DB else 0, data)
server.start_to("127.0.0.1", tcp_port=11046)
try:
    while True:
        time.sleep(1)
finally:
    server.stop()
```

With this fixture running, use
`DATALINK_TEST_SNAP7=1 go test -race -count=1 ./internal/endpoint -run '^TestSnap7$'`.
Stop the fixture with Ctrl+C afterwards.
