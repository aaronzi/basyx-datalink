<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Notices for Eclipse BaSyx

This content is produced and maintained by the Eclipse BaSyx project.

* Project home: https://projects.eclipse.org/projects/dt.basyx

## Trademarks

Eclipse BaSyx is a trademark of the Eclipse Foundation.

## Copyright

All content is the property of the respective authors or their employers.
For more information regarding authorship of content, please consult the
listed source code repository logs.

## Declared Project Licenses

This program and the accompanying materials are made available under the
terms of the MIT License which is available at
https://opensource.org/licenses/MIT.

SPDX-License-Identifier: MIT

See [REUSE.toml](REUSE.toml) for the license of each file.

## Source Code

The project maintains the following source code repositories:

* https://github.com/eclipse-basyx/basyx-datalink

## Third-party Content

aas-client3.2-golang (MIT) and aas-core3.2-golang (MIT), part of Eclipse
AAS Core Works:

* https://github.com/eclipse-aascw/aas-client3.2-golang
* https://github.com/eclipse-aascw/aas-core3.2-golang

go-bacnet, go-ethernetip, go-s7comm, go-cotp and go-tpkt (MIT), Copyright (c) 2026 OT Fabric

* https://github.com/otfabric/go-bacnet
* https://github.com/otfabric/go-ethernetip
* https://github.com/otfabric/go-s7comm
* https://github.com/otfabric/go-cotp
* https://github.com/otfabric/go-tpkt

The CIP vendor list in go-ethernetip comes from pycomm3 (MIT),
Copyright (c) 2020 Ian Ottoway. See its
[third-party notices](https://github.com/otfabric/go-ethernetip/blob/v0.20.4/THIRD_PARTY_NOTICES.md).

gopher-lua (MIT). `internal/luasandbox/pm` is a modified copy of its
pattern matcher, Copyright (c) 2015 Yusuke Inuzuka.

* https://github.com/yuin/gopher-lua

Eclipse Paho MQTT Go client (EPL-2.0 OR BSD-3-Clause), part of Eclipse
Paho:

* https://github.com/eclipse-paho/paho.golang

go.yaml.in/yaml/v3 (MIT AND Apache-2.0)

* https://github.com/yaml/go-yaml

golang.org/x/oauth2 (BSD-3-Clause), for the OIDC client credentials toward
the AAS servers:

* https://cs.opensource.google/go/x/oauth2

go-amqp (MIT), the AMQP 1.0 client for the `amqp` event source:

* https://github.com/Azure/go-amqp

franz-go (BSD-3-Clause), the Kafka client for the `kafka` event source,
and the compression libraries it uses, klauspost/compress (BSD-3-Clause,
Apache-2.0 and MIT) and lz4 (BSD-3-Clause):

* https://github.com/twmb/franz-go
* https://github.com/klauspost/compress
* https://github.com/pierrec/lz4

go-oidc (Apache-2.0), which verifies the access tokens of the admin API,
and go-jose (Apache-2.0), which it uses. go-oidc's NOTICE file says: "CoreOS
Project. Copyright 2014 CoreOS, Inc. This product includes software
developed at CoreOS, Inc. (http://www.coreos.com/)."

* https://github.com/coreos/go-oidc
* https://github.com/go-jose/go-jose

Gorilla WebSocket (BSD-2-Clause) and golang.org/x/net (BSD-3-Clause), which
the Paho client uses:

* https://github.com/gorilla/websocket
* https://cs.opensource.google/go/x/net

gopcua (MIT), the OPC UA client, and its server for the tests and the
demo's simulator. The server uses Google's uuid (BSD-3-Clause):

* https://github.com/gopcua/opcua
* https://github.com/google/uuid

GoSNMP (BSD-2-Clause, and BSD-3-Clause for its code from Go's ASN.1
package), the SNMP client, whose message codec the test agent
uses too:

* https://github.com/gosnmp/gosnmp

OpenTelemetry for Go (Apache-2.0) and its Prometheus exporter, and the
Prometheus Go client libraries (Apache-2.0), for the metrics. The NOTICE
files of the Prometheus libraries say: "This product includes software
developed at SoundCloud Ltd. (http://soundcloud.com/)." They use perks
(MIT), goautoneg (BSD-3-Clause), go-abnf (MIT) and Go's Protocol Buffers
(BSD-3-Clause):

* https://github.com/open-telemetry/opentelemetry-go
* https://github.com/prometheus/client_golang
* https://github.com/prometheus/client_model
* https://github.com/prometheus/common
* https://github.com/prometheus/procfs
* https://github.com/prometheus/otlptranslator
* https://github.com/beorn7/perks
* https://github.com/munnerz/goautoneg
* https://github.com/pandatix/go-abnf
* https://github.com/protocolbuffers/protobuf-go

OpenTelemetry also brings in xxhash (MIT), logr and stdr (Apache-2.0), the
OpenTelemetry Go auto SDK (Apache-2.0) and golang.org/x/sys (BSD-3-Clause):

* https://github.com/cespare/xxhash
* https://github.com/go-logr/logr
* https://github.com/go-logr/stdr
* https://github.com/open-telemetry/opentelemetry-go-instrumentation
* https://cs.opensource.google/go/x/sys

The OTLP exporter of OpenTelemetry, for the traces, uses the OTLP
Protocol Buffers definitions (Apache-2.0), gRPC for Go (Apache-2.0), whose
NOTICE file says "Copyright 2014 gRPC authors.", Google's API definitions
for Go (Apache-2.0), the gRPC Gateway (BSD-3-Clause), backoff (MIT) and
golang.org/x/text (BSD-3-Clause):

* https://github.com/open-telemetry/opentelemetry-proto-go
* https://github.com/grpc/grpc-go
* https://github.com/googleapis/go-genproto
* https://github.com/grpc-ecosystem/grpc-gateway
* https://github.com/cenkalti/backoff
* https://cs.opensource.google/go/x/text

Testcontainers for Go (MIT), used only by the integration tests and not
part of the binary:

* https://github.com/testcontainers/testcontainers-go

The optional [benchmarks](benchmarks/README.md) run these external
tools separately from the DataLink image.

* [AAS-Camel-DMP and its evaluation tools](https://github.com/AAU-AASPIRE/aas-camel-dmp/tree/67d26f89aecb49f4680a5a35fadd1af8502724a7) (MIT)
* [nodered-dmp](https://github.com/rwth-iat/nodered-dmp) and [nodered-flowgen](https://github.com/rwth-iat/nodered-flowgen) (MIT)
* [Node-RED](https://github.com/node-red/node-red) and [Requests](https://github.com/psf/requests) (Apache-2.0)
* [Eclipse Mosquitto](https://github.com/eclipse-mosquitto/mosquitto) and [Eclipse Paho MQTT Python](https://github.com/eclipse-paho/paho.mqtt.python) (EPL-2.0 or EDL-1.0)
* [OPC UA nodes](https://github.com/mikakaraila/node-red-contrib-opcua) and [SNMP nodes](https://github.com/node-red/node-red-nodes/tree/master/io/snmp) (Apache-2.0)
* [Modbus nodes](https://github.com/BiancoRoyal/node-red-contrib-modbus) (BSD-3-Clause)
* [asyncua](https://github.com/FreeOpcUa/opcua-asyncio) (LGPL-3.0-or-later)
* [Eclipse BaSyx Go](https://github.com/eclipse-basyx/basyx-go-components) (MIT) and [PostgreSQL](https://www.postgresql.org/) (PostgreSQL License)

## Cryptography

Content may contain encryption software. The country in which you are
currently may have restrictions on the import, possession, and use, and/or
re-export to another country, of encryption software. BEFORE using any
encryption software, please check the country's laws, regulations and
policies concerning the import, possession, or use, and re-export of
encryption software, to see if this is permitted.
