<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Changelog

## 0.1.0 (2026-12-16)

* Replicas can share the AIMCs: with `replicas.lease: kubernetes`, each
  replica holds a Kubernetes Lease in its namespace and runs the AIMCs it
  owns by a rendezvous hash over the live replicas of `replicas.group`.
  When a replica stops, the others take its AIMCs within 7.5 seconds;
  when it crashes, within about 30. Each installation in a namespace needs
  its own group. A new pod's share waits 15 to 20
  seconds, until the others have stopped it. The service account needs
  list, create, patch and delete on Leases. `readyz` is ready only while
  the replica counts itself live, so it is not while it can not renew its
  Lease. Every replica needs all events, so `events.source: amqp` and a
  set `events.mqtt.clientId` are refused with it. `aas.writes.maxPerSecond`
  and device connections count per replica, and `POST /reload` acts on
  the replica that answers. The default, `none`, runs every AIMC on one
  replica.

* Secrets can come from a KV version 2 engine of HashiCorp Vault or
  OpenBao: `{ vault: { path, key } }` wherever `env` or `file` is allowed,
  with `vault.address` and a token or a Kubernetes login. DataLink reads a
  secret again after a minute and keeps the last value while Vault can not
  be reached. The design document says how mounted Kubernetes secrets are
  read.

* DataLink serves Prometheus metrics at `GET /metrics` on the port in
  `metrics.listen`, without a token; it is off by default. They count the
  plans by state, evaluations and their duration, Lua errors, reads by
  endpoint and writes by result, open connections and the lag of BaSyx Go's
  events. The design document lists them.
* DataLink sends traces over OTLP/HTTP to the collector in
  `traces.endpoint`; they are off by default. Each evaluation is a span,
  with the reads that led to it as events, and each write to the AAS is a
  span under the evaluation that gave the value. The `OTEL_` variables set
  headers, certificates, the sampler and resource attributes.

* The plan status of the admin API has the last value of each source and
  the last value written to each sink, with their times, in
  `sourceValues` and `sinkValues`. The admin API is now 0.6.0.
* Releases publish a signed image `eclipsebasyx/datalink` for amd64, arm64
  and arm/v7, with an SBOM and build provenance. The README says how to
  verify it.
* The admin API logs each request it refuses, at info level, with the
  route, status and reason, and for a missing role the roles the
  token has. A token whose roles do not match DataLink's role names now
  shows in DataLink's log. Tokens are not logged.
* `POST /browse` also takes `interface`, a model reference to an interface
  of a stored AID, instead of `base`. DataLink then browses with the
  interface's base and security: secured OPC UA servers with
  `uav_channelsec` and `uav_authentication`, and MQTT brokers with the
  credential bound to the interface's `basic` scheme. A reference that
  DataLink can not resolve gives 422. The admin API is now 0.5.0.
* OPC UA interfaces can use security: `uav_channelsec` sets the security
  mode and policy (`Basic256Sha256`, `Aes128_Sha256_RsaOaep` or
  `Aes256_Sha256_RsaPss`), and `uav_authentication` with
  `uav_userIdentityToken` `username` logs in with a credential binding
  whose origin is `opc.tcp://host:port`. Set DataLink's application
  certificate and RSA key in `opcua.certificate` and `key`, and the server
  certificates or CAs to trust in `opcua.trust`. A server certificate must
  name the host DataLink connects to. A user name login needs
  `SignAndEncrypt`.
* `POST /browse` lists the topics of an MQTT broker for an `mqtt://` or
  `tcp://` base: DataLink subscribes the request's `filter` (`#` by
  default) for 5 seconds and lists the topics it got messages on, with the
  type and content type their payloads suggest. The admin API is now 0.4.0.
* Answers of `POST /browse`, `/read` and `/dry-run` no longer contain the
  address a device name resolved to or the DNS server asked, also when the
  device refuses the connection or the name does not resolve.
* DataLink can send a client certificate to the event brokers over TLS:
  set `certificate` and `key` under `events.mqtt`, `events.amqp` or
  `events.kafka`. As with `aas.tls`, the pair is read for every
  connection, so a renewed certificate needs no restart.
* DataLink can send a client certificate to the AAS servers, the event feed
  and the identity provider: set `aas.tls.certificate` and `key`, and
  `aas.tls.ca` for CAs to trust instead of the system's, the identity
  provider's included. The certificate and key are read for every
  connection, so a renewed certificate needs no restart, unless a server
  enforces certificate-bound tokens. Without
  `clientSecret` and `clientKey`, the certificate authenticates DataLink at
  the token endpoint (`tls_client_auth`, RFC 8705).
* New admin API calls for the role `datalink-device`: `POST /read` reads a
  property of a stored AID once, and `POST /dry-run` evaluates a mapping
  configuration from the request once and gives what it would write,
  without writing. Both reach devices through the allowlist and with the
  credential bindings, as the plans do. A dry run does not read AAS
  sources, and since it runs the caller's Lua, give the role only to those
  who may write AIMC submodels.
* The admin API accepts access tokens of an OIDC issuer: set
  `admin.oidc.issuer` and `audience`, and optionally `jwksUrl` and
  `rolesClaim` (`realm_access.roles` by default). Callers need the role
  `datalink-viewer`, `datalink-operator` or `datalink-device` for the call.
  The static `admin.token` now has every role and can not be combined with
  `admin.oidc`.
* New admin API calls: `GET /healthz` and `GET /readyz` without a token,
  `GET /mappings` and `GET /mappings/{id}` for the state of each plan, and
  `POST /reload` for a full discovery.
* The admin API now listens on `admin.listen` (`:8081`) also without
  `admin.token`, serving only the probes then. Set `admin.listen` to `""`
  to turn it off.
* Follow BaSyx Go's events over AMQP 1.0 or Kafka. Set `events.source` to
  `amqp`, with `events.amqp.broker`, `address` (a queue of DataLink's own,
  bound to the exchange BaSyx Go publishes to), and optionally `hostName`,
  `username` and `password`; or to `kafka`, with `events.kafka.brokers`,
  `topic` (`basyx.events` by default), and optionally `tls`, `sasl` (`PLAIN`,
  `SCRAM-SHA-256` or `SCRAM-SHA-512`), `username` and `password`. DataLink
  reads all partitions of the topic without a consumer group.
* Trust a broker's own CA: `events.mqtt.ca`, `events.amqp.ca` and
  `events.kafka.ca` name a PEM file whose CAs DataLink trusts instead of the
  system's.
* Authenticate to the AAS servers with OIDC client credentials. Set
  `aas.auth.oidc` with `tokenUrl`, `clientId`, `clientSecret` (`env` or
  `file`) and, if the identity provider needs them, `scopes`, `audience`
  (Auth0) or `resource` (ADFS, RFC 8707). The client authenticates with
  `client_secret_basic`, or instead of the secret with `clientKey`, a key
  that signs an assertion (`private_key_jwt`), with `keyId` and, for
  Keycloak 26, `assertionAudience` set to the issuer. Register the client
  at the identity provider for the method you use; an Auth0 application
  may default to `client_secret_post`, which DataLink does not send.
  Keycloak and Ory Hydra are tested. DataLink sends the token only to the
  origins of the configured registries, repository, event feed and
  `aas.origins`, and fetches a new token after a 401, with a growing wait
  if the new one is refused too.
* Send a polled request once per tick for all sources that share it. Sources
  with the same endpoint, form, credential and interval, such as several
  mappings that read the same HTTP resource or Modbus registers, now cause
  one request instead of one each.
* Stop polling an HTTP or OPC UA device that can not be reached for a
  while. After three failed reads in a row, the reads of its plans fail at
  once with the last error for a backoff from one second to 30 seconds,
  instead of each waiting for the timeout, and then one read tries again.
* Follow BaSyx Go's events over MQTT (`events.source: mqtt`), on the broker
  it publishes to with `BASYX_EVENTING_SINKS=mqtt`. Set `events.mqtt.broker`
  (`mqtt://`, or `mqtts://` or `tls://` for TLS), and `topicPrefix`,
  `username` and `password` if they differ from BaSyx Go's defaults. Each connection runs a full
  discovery, since events while DataLink was not subscribed are missing.
* Find the AIMC submodels through an AAS registry, a submodel registry or
  both (`aas.aasRegistry`, `aas.submodelRegistry`) instead of one
  repository. DataLink reads and writes each submodel at the endpoint of its
  descriptor, and only at origins in `aas.origins`, by default those of the
  registries. With registries and the event feed, `events.feed.url` is
  required. BaSyx Go needs `aas.submodelRegistry`: the descriptors in its
  shells have no semantic ID. An AIMC whose submodels are on a server that
  can not be reached keeps its running plans, and the others are applied.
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
