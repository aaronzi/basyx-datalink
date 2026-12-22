<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Writing to Assets

Status: implemented, except actions (step 6 of the
[order of work](#order-of-work)), with the decisions of the maintainer
(see [Decisions](#decisions)).

DataLink 0.1.0 maps in one direction: from the asset, or from the AAS, to
an AAS element. The compiler refuses a sink that is not a Property in a
submodel (`only a Property can be a sink yet` in `internal/plan`). The
[design](design.md#goals-and-non-goals) lists writing back to the asset as
a goal after the MVP that needs its own design: which values may be
written, by whom, and how a write that the device refuses is reported.
This document is that design. It extends [design.md](design.md) and uses
its terms.

## Contents

* [What the Standards Say](#what-the-standards-say)
* [Mappings That Write to a Device](#mappings-that-write-to-a-device)
* [What Triggers a Write](#what-triggers-a-write)
* [Loops](#loops)
* [Writes per Binding](#writes-per-binding)
* [Delivery and Retries](#delivery-and-retries)
* [Who May Write](#who-may-write)
* [Errors and Status](#errors-and-status)
* [Testing](#testing)
* [Order of Work](#order-of-work)
* [Decisions](#decisions)
* [Open Questions](#open-questions)

## What the Standards Say

Neither standard describes writing to an asset yet. Both leave room for
it.

IDTA 02027 AIMC 2.0 (the 2.0.1 files of May 2026):

* Section 1.2 names two use cases, asset to AAS and AAS to AAS, and says
  that an AIMC maps data in one direction.
* Table 1 lists "Data Writing" as an upcoming use case: setpoints from an
  MES written to a machine. It is upcoming because the AID does not
  support writing to assets.
* Section 1.3 has the Data Mapping Processor write its results to target
  locations in the AAS.
* Section 2.7 allows any SubmodelElement as a source, AID property
  definitions included. Section 2.9 defines the Sink as a reference to
  the SubmodelElement used as data sink, with no restriction on what it
  points to. A MappingConfiguration whose sink points to an AID property
  definition is therefore valid by the template.

IDTA 02017 AID 1.2 (October 2026):

* Section 1.3 puts actions and events out of scope. AID 1.2 is for
  monitoring and concentrates on properties.
* The note at the end of section 2.23 says that AID 1.0 to 1.2 cover only
  reading and monitoring.
* Annex D, Table 60, maps the WoT term `op` to nothing (EXTERNAL): only
  reads and subscriptions are considered. Table 61 does the same for
  `readOnly` and `writeOnly`. So an AID can not say whether a property is
  writable, nor which operation a form performs, except through the
  binding's own terms.
* Those terms do include writes. `htv_methodName` (Table 23, and Annex D
  Table 65) takes GET, PUT, POST, DELETE and PATCH. `modv_function`
  (Table 26) takes `writeSingleCoil`, `writeMultipleCoils`,
  `writeSingleHoldingRegister` and `writeMultipleHoldingRegisters`, and
  `modv_entity` names Coil and HoldingRegister, which are writable.
  `mqv_controlPacket` (Table 27) takes `publish`, with `mqv_qos` and
  `mqv_retain`. The OPC UA binding (Table 28) has only `uav_browsePath`
  and no term for the operation.
* `InteractionMetadata` has an `actions` collection (Table 5, WoT
  `ActionAffordance`), but AID 1.2 defines no elements inside it.
* A property has exactly one `forms` (sections 2.9 to 2.14). For HTTP and
  MQTT, a datapoint that is read and written is two property definitions,
  one with a read form and one with a write form.
* A property can restrict its values: `min_max` for integer and number,
  `enum`, and `const` (sections 2.9 to 2.12).

Writing to assets is therefore a BaSyx extension of AIMC 2.0 and AID 1.2.
It adds no elements to either template: a sink that points to an AID
property definition is written with the operation its form names, and
`orderRelevant` of the Sinks list asks for writes in order (see
[Delivery and Retries](#delivery-and-retries)). Other Data Mapping
Processors may refuse such an AIMC. Actions wait for an AID version that
defines them.

## Mappings That Write to a Device

A device sink is a sink that points to an AID property definition,
with the same test as for a device source (see
[Resolving References](design.md#resolving-references)). A write plan
is a plan with at least one device sink. A MappingConfiguration expresses
the AAS to asset direction with the elements it already has:

```
MappingConfiguration
  Transformation   optional Lua; aimc_main returns a value per SinkId
  Sources
    Source  -> setpoints submodel / TargetTemperature  (SourceId "target")
  Sinks
    Sink    -> AID / InterfaceModbus / InteractionMetadata / properties / setpoint
               (SinkId "target")
```

Without a transformation, the value of the AAS element goes to the device
sink with the same ID. With one, the value is what `aimc_main` returns for
the SinkId, as for AAS sinks, so the Lua that Studio's block editor
generates works unchanged.

The compiler accepts a device sink only if:

* the sinks of the mapping are all device sinks. A mapping that writes to
  the AAS and to a device is two mappings, so that the two directions do
  not share a status or a retry,
* the property is a top-level property or a direct child of a CAN
  object, of type `boolean`, `integer`, `number` or `string`, without `const`,
* its form writes (see [Writes per Binding](#writes-per-binding)),
* the property is not inside `actions`, which gives the finding that AID
  1.2 does not define actions,
* the operator allows writes to it (see [Who May Write](#who-may-write)),
* an event source is configured (`events.source` is not `none`) if the
  mapping has AAS sources, since they are followed by events (see the
  next section),
* the mapping passes the loop check (see [Loops](#loops)).

Sources may be AAS elements or AID properties. A mapping with a device
source and a device sink reads one device and writes another, or another
datapoint of the same one, without a detour through the AAS.

A device source still needs a read form, as today. The two checks are on
the form, not on the property, so one Modbus or OPC UA property can be the
source of a read plan and the sink of a write plan, such as a setpoint
register that is written from the AAS and read back into another element.

The plan's fingerprint covers the device sink's interface
`EndpointMetadata` and property definition, as for a device source, so an
edit of the AID restarts the write plan.

## What Triggers a Write

A write plan reacts to changes of its sources. Device sources deliver
values as in any plan, polled or pushed (see
[Polling and Push](design.md#polling-and-push)). AAS sources follow events
instead of being polled.

BaSyx Go publishes one `io.admin-shell.submodel.updated.v1` per change of
a submodel, with the submodel ID, its semantic ID and its assets, but
without the element or the value. So an event says only that something in
the submodel changed, and DataLink reads the values it needs:

* The submodels of the AAS sources of write plans form a third index next
  to the two of [Applying an Event](design.md#applying-an-event). An
  update event for such a submodel recompiles nothing. It goes to the
  runners of the write plans that read it.
* The runner reads each of its AAS sources in that submodel with
  `GET …/$value`, as it polls AAS sources today. At most one read per plan
  is in flight; events that arrive during it cause one more read after it,
  so a busy submodel costs a plan at most one read at a time.
* The values go to the runner like those of device sources.

In a write plan, a value that equals the source's last value is not new
and causes no evaluation, whatever delivered it: an event for another
element of the submodel, or a poll of a device that did not change. A new
value evaluates the mapping, and the runner hands the results to the
device writer.

A write plan writes only what a change of a source causes. When a source
delivers its first value after the plan started, the runner evaluates
silently: the results become the last written values of their sinks, and
nothing is sent. A plan that restarts, moves to another replica or starts
with DataLink therefore does not send the current values to the device
again, which matters for a value that starts a motion. A change that
happened while no replica ran the plan is not written; this is wanted.

How fast a write follows a change of an AAS source depends on the event
source: with `mqtt`, `amqp` and `kafka` it follows within the broker's
latency, with `feed` within `events.feed.interval` (2 seconds by default).
The periodic resync reads no values and triggers no writes. A write plan
with AAS sources is invalid with `events.source: none`.

Only the owner of the AIMC reacts, as for every plan; the others drop the
events (see [Scaling](design.md#scaling)).

## Loops

A loop through DataLink is a chain of mappings that leads from a device
sink back to a source of the same write plan. Two kinds exist: through
the AAS, where the device reports a value, a read plan writes it to
element P, and a write plan reads P and writes the device; and through
devices alone, where a write plan reads device A and writes device B, and
another reads B and writes A. The rules:

* At compile time, the mappings of one AIMC must not form a cycle that
  contains a write plan. The nodes are AAS elements and AID property
  definitions, and each mapping links each of its sources to each of its
  sinks, whatever the transformation does with them. A Modbus register or
  coil and an OPC UA node are one node by their address on the device,
  an HTTP property by its URL and an MQTT property by its broker (with
  or without TLS, on the default ports) and topic, also when two property definitions read and write them, so a
  mapping that reads and writes the same register, URL or topic is a
  cycle. A write to an AAS element also reaches the collections and
  lists above it, which a source may read whole. All plans of an AIMC are compiled together and run on
  one replica, so the check does not depend on other AIMCs.
* At run time, DataLink never writes a value back to a device that it
  derived from that device: the AAS writer, which keeps the last value
  written to each sink, can also look it up by element. If a write plan
  reads a value that equals the last value this replica wrote to that
  element, the change came from DataLink. It is a loop if the plan's
  device sinks lead to that element through the mappings of the plans
  running on the replica, of all AIMCs, linked as at compile time; a
  write to a device leads to each mapping that reads it. Since a device
  may report what it was sent under another address, such as a state
  and a command topic, also over another protocol, a write to a device
  also leads to each mapping that reads from the same asset: the same
  AID submodel, over any of its interfaces. This holds for the plan's own
  device sinks and for every device on the way. The plan leaves that value out,
  so the other sources' changes are still written, and is `failing` with
  an error that names the element and the plan that wrote it until no
  source's last value is such a loop. A chain without a
  cycle is passed on, such as one AIMC that writes a sensor's value to
  the AAS and another that writes it on to a fan, as long as the sensor
  and the fan are not described by one AID. This covers loops through the
  AAS across AIMCs that run on the same replica, also those that pass
  through other devices on the way.
* Other loops are not detected: across AIMCs on different replicas,
  through devices alone across AIMCs, through a collection that another
  AIMC writes into, between an address that is read and another that is
  written, such as a state and a command topic, when the loop does not
  pass through the AAS or the two are in different AIDs, and through the
  physics of the plant. In a mapping without
  order, the device writer skips a value that equals the last one written
  to the sink, and
  `devices.writes.maxPerSecond` limits each device endpoint, so such a
  loop writes at that rate and shows in the metrics and the status.

DataLink's own AAS writes to a submodel that also holds sources of a write
plan cause an event and a read, but no write, since the source did not
change. Keeping setpoints in a submodel of their own, apart from the
measured values, saves those reads; the documentation should say so.

## Writes per Binding

A value is converted to the property's `type` first. `boolean` takes a
boolean, `integer` an integral number up to 2^53 - 1, `number` any finite
number, and `string` a string. A value outside `min_max` or not in `enum`
is refused by DataLink before anything is sent. The AAS source's value
comes as `GET …/$value` gives it, typed by its `valueType`; a Lua result
as the runner gets it today.

| Binding | A form writes if | The request |
|---|---|---|
| HTTP | `htv_methodName` is PUT, POST or PATCH | the method on the resolved `href`, the value as the body |
| Modbus TCP | `modv_function` is a write function, or `modv_entity` is Coil or HoldingRegister | function 05, 06, 15 or 16 |
| OPC UA | always; the binding has no operation term | Write service on the Value attribute of the node |
| MQTT | `mqv_controlPacket` is `publish` | PUBLISH to the topic, with `mqv_qos` and `mqv_retain` |
| CAN | a scalar or direct child of an object | one signal in a configured frame template |
| EtherNet/IP | the same tag or CIP attribute as for a read | one scalar per request |
| Siemens S7 | the same absolute address as for a read | a single bit or a scalar in one request |
| BACnet/IP | `bacv_useService` is `WriteProperty` | WriteProperty of the scalar named by `bacv_hasDataType`, without a priority override |
| SNMP | `snmpv_pduType` is `SetRequestPDU` or not set | SET of the OID, with the type the agent reports for it |
| IO-Link | `iolv_accessRights` is `W`, `WO` or `RW`, without case, and `iolv_method` is `POST` or not set | POST of the device's output process data, or of the parameter, to the master's REST API |

HTTP: the body is the value as JSON for `application/json` and its lexical
form for `text/plain`, and has the content type of the form, else of the
endpoint, else JSON. GET and DELETE give no write. `htv_headers` gives an
invalid mapping, as for reads. Redirects are not followed, so a 3xx is
refused like a 4xx. A 2xx is written; 408, 429 and 5xx are failures.
408 and 429 say the device did not take the request, so a POST or PATCH
is retried after them, too.

Modbus: `modv_function` decides if it is set. With `modv_entity` alone,
DataLink takes 05 for a coil, 06 for one register and 16 for several. A
value is one coil, or one register without `modv_type`; a sink with more
gives an invalid mapping. DiscreteInput and InputRegister can not be written and give
an invalid mapping, and so does `writeSingleHoldingRegister` with a type
of more than one register: a 32-bit value goes in one request, so the
device never holds half of it. Values are encoded with `modv_type` and the
byte and word order terms, the inverse of
[Decoding Values](design.md#decoding-values). The device's answer must
echo the address and quantity. An exception answer with code 01, 02 or 03
is refused; 04 (device failure), 06 (busy) and no answer within
`modv_timeout` are failures. Writes share the connection and its
serialization with the reads.

OPC UA: DataLink reads the node's DataType once, keeps it until it restarts, and converts
the value to it: Boolean, the integer types with a range check, Float,
Double and String. A write to a node of another data type is refused. Any Good status, such as Good_Clamped, is written.
`Bad_NotWritable`, `Bad_UserAccessDenied`, `Bad_TypeMismatch`,
`Bad_OutOfRange` and `Bad_WriteNotSupported` are refused; a timeout or a
lost session is a failure. Whether the server lets DataLink write is up to
the node's UserAccessLevel, which browsing already shows. Writes over a
channel without security (no `uav_channelsec`, or `None`) are allowed,
since many devices offer nothing else, but anyone on the network path can
change such a write. DataLink logs a warning when such a write plan
starts, and Studio warns in the mapping editor when a sink is a property
of such an interface.

For ordinary MQTT the payload is encoded as for HTTP. The topic is the form's `href`
as for subscriptions, and a topic with `+` or `#` gives an invalid mapping.
With QoS 1 or 2, the broker's acknowledgement counts as written; MQTT 5
reason codes from 0x80, such as 0x87 (not authorized), are refused. With
QoS 0, the default of `mqv_qos`, there is no acknowledgement and the write
counts as sent, not written. In no case does DataLink learn whether the
device took the value. A retained message is delivered again to the device
when it subscribes, which is what the AID's author asked for with
`mqv_retain`.

For Sparkplug B, use the MQTT binding with `mqv_controlPacket` set to
`publish`, `contentType` set to `application/vnd.sparkplug.b` and the
string Property `sparkplug_metric` set to the exact name, such as
`Control/Setpoint`. Use a device topic such as
`spBv1.0/plant/DCMD/edge/boiler`. Only QoS 0 and retain false are allowed.
The origin in `devices.writes.allow` is the MQTT broker. A dry run shows
the name, type and value. The actual command includes a millisecond
timestamp and one named metric. Use a device that accepts named commands
of the matching type. DataLink sends `number` as Double, `integer` as
Int64, `boolean` as Boolean and `string` as String. Alias-only targets
are unsupported. The loop check treats DDATA and DCMD for the same
broker, group, node, device and metric as one datapoint.

For CAN, grant access to `can://can0` for local SocketCAN or
`socketcand://can-gw.plant.example:29536/can0` for a gateway. Match
`devices.can` exactly, including the bus. For a nested property list
`Frame.Setpoint` in `properties`. The usual `aid`, `interface`, `from`
and event requirements apply. TCP also needs the gateway on the allowlist.

On the [CAN route](design.md) configure a full hex `template`.
Only use frames the application owns with fixed companion bytes.
Every write starts from that template. It never merges signals from
a previous frame. For `template: "aa000055"`, a two-byte little-endian
signal at offset 1 with value offset −50 encodes 26 as `AA4C0055`.
Check the complete frame in a dry run. Loop and duplicate checks use the
bus, gateway if any, identifier and standard or extended format. Avoid
aliases for the same bus. The result `sent` confirms submission to the
socket. Neither transport confirms delivery to the device.

For EtherNet/IP use the [AID extension](design.md) with the same address
terms as for a read. For example, allow origin `enip://plc.example.org`
and property `Setpoint` of type `number`, with `enip_tag=Setpoint` and
`enip_type=REAL`. For Set Attribute Single supply the decimal class,
instance and attribute in place of the tag. Verify the type in the
device manual. The write sends the raw bytes of that type. Use a dry
run to inspect the route, target, type and converted value.

Loop and duplicate checks compare host, port, route and either the
case-insensitive tag or the three numeric identifiers, independently
of the type. A bare array name and its first element count as the same
target. They cannot detect PLC aliases or different routes to
the same physical target.

For Siemens S7 use the [AID extension](design.md) with the same address
terms as for a read. For example, allow origin `s7://plc.example.org`
and list a `Setpoint` property of type `number` at DB1.DBD40
(`s7_area=DB`, `s7_db=1`, `s7_offset=40`, `s7_type=REAL`).
The dry run shows the target address and the value after conversion.
The PLC determines which areas are writable. A BOOL write changes one bit.
A STRING write replaces the two length bytes and the entire configured
capacity. Check that capacity against the PLC project before enabling
writes. A value larger than one negotiated request is refused at send time.

The loop and duplicate checks use host, port, rack, slot, area, block,
starting byte and, for BOOL, bit. They do not detect overlapping ranges
or a byte and one of its bits. Assign each field a separate address range.

BACnet/IP: use a separate form for writing, for example a property of
type `number` with href `/2,1/85` and the supplemental semantic ID
`http://www.w3.org/2022/bacnet#Real` on `bacv_hasDataType`. If
`devices.bacnet` maps instance 1234 to `hvac.local:47808`, the allowed
origin is `bacnet://hvac.local`. A device refusal ends the write. A
missing reply leaves the result unknown and the command is not repeated.

SNMP: a SET must name the object's type, which the AID does not give.
DataLink reads it with a GET once, keeps it until it restarts, and
converts the value to it: INTEGER takes an integer of 32 bits, Gauge32,
TimeTicks and Unsigned32 one from 0 to 2^32 - 1, and an OCTET STRING the
value's lexical form, as `text/plain` does. Other types, such as the
counters, which SMIv2 makes read-only, are refused. No object at the OID is refused too. The community is the
key bound to the form's or endpoint's `psk` scheme, as for reads; agents
commonly let a separate community write, such as `private`, so the AID
can give the writable objects a form `security` of their own. An error
status of the agent, such as `notWritable`, `noAccess`, `wrongType`,
`wrongValue` or `tooBig`, is refused; `genErr`, `resourceUnavailable`,
`commitFailed`, `undoFailed` and no answer within 5 seconds are failures.
An agent drops a request with a community it does not know, so a wrong
community shows as a failure without an answer, not as a refusal. SNMPv1
and v2c send the community in clear text, so anyone on the network path
can read it and change a write; DataLink logs a warning when an SNMP write
plan starts.

IO-Link: the value is encoded by `iolv_type` and `iolv_byteLength`, the
inverse of [Decoding Values](design.md#decoding-values),
and sent as `{"iolink":{"valid":true,"value":[…]}}` for process data or
`{"value":[…]}` for a parameter. A string is padded with NULs to
`iolv_byteLength`, and an enumerated value is written as its number. The
form must cover the whole payload: a byte offset or a bit length gives an
invalid mapping, since the other bits of
the payload may belong to another writer, such as the other valves of a
valve block.
A boolean sets every bit of its bytes: `true` is `0xff` in each byte and
`false` is `0x00`. A boolean sink on a byte that drives eight outputs, such
as the valves of a valve block, therefore switches all eight on or off
together. To set one output, write the whole byte from an integer property
whose value has the bits of all outputs, with `iolv_type` `uint8`, or
`UIntegerT` and `iolv_byteLength` 1; an `iolv_bitLength`, as an IODD gives
it, makes the form an invalid sink.
The master's answers count as for HTTP: a 2xx is written, a 4xx, such as
400 with the API's error code 206 for a value of the wrong length, is
refused, and 408, 429 and 5xx are failures. Setting process data or a
parameter that can be read is idempotent, so an unclear failure is retried,
unlike an HTTP POST. A parameter with `iolv_accessRights` `W` or `WO` is
taken as a command, such as SystemCommand (index 2) for a teach-in or a
reset, which would run again; its unclear failures are not retried. Version 1.0.0 of the API's schema names the key `ioLink`, its text
and version 2 `iolink`; DataLink sends `iolink`, and a master that takes
only `ioLink` refuses the write.

Actions: AID 1.2 defines nothing inside `actions`, so an action as a sink
gives an invalid mapping. When an AID version defines them, an action
would be invoked once per change, never at the start of a plan and never
again after a request that may have reached the device, with the Lua
result as its input.

`readOnly` and `writeOnly` are not part of AID 1.2 (Annex D, Table 61), so
DataLink does not look for them. If a later AID adds them, a `readOnly`
property can not be a sink and a `writeOnly` property can not be a source.

## Delivery and Retries

The device writer works like the AAS writer of
[Writing Values](design.md#writing-values), with these differences:

* It keeps one pending value per device sink; a newer one replaces it.
  It skips a value equal to the last one written to that sink.
* It limits writes per device endpoint (HTTP origin, MQTT broker, Modbus
  host, port and unit, CAN bus including its gateway, EtherNet/IP origin, OPC UA endpoint, SNMP agent) to
  `devices.writes.maxPerSecond`. The AAS writes keep their own limit.
* A write that failed before any byte reached the device, such as a
  refused connection, the allowlist or an open circuit breaker, is
  retried with backoff from one second to 30 seconds with jitter, unless
  a newer value arrives.
* A write that may have reached the device and got no clear answer, such
  as a timeout after sending, is retried only if the operation is
  idempotent: HTTP PUT, Modbus writes, the OPC UA Write service, MQTT
  publishes, SNMP SETs and IO-Link writes. CAN, EtherNet/IP, S7 and BACnet writes, HTTP POST and PATCH and IO-Link
  commands are not retried. The plan is `failing`
  with the error that the outcome is unknown, until the next value.
* A refused write is not retried. It is sent again only when the value
  changes, since a device refuses most values for good (out of range,
  not writable). Unlike AAS writes, there is no resend after 30 seconds.
* With `orderRelevant` false, as the template sets it, the sinks of one
  evaluation are written in no defined order, each on its own.
* As for AAS writes, the writer checks the owner of the AIMC before each
  write, and a stopping plan's pending values are dropped. With the
  silent evaluation at start, a change is written by at most one
  replica.

Some devices need writes in order, such as "write the setpoint, then set
the trigger bit". A mapping asks for that with `orderRelevant` set to true
on its Sinks list, or left out, since the metamodel's default is true; the
template sets it to false (IDTA 02027, Table 7), so this is part of the
BaSyx extension. In such a mapping:

* An evaluation that sends writes every sink it returns, in the order of
  the list, also those whose value did not change, since the sequence is
  one whole.
* Each write waits for the one before it to be written (or sent, for MQTT
  with QoS 0). If one is refused or ends unknown, the rest of the
  sequence is dropped and the plan is `failing`. A write that failed is
  retried as above, and the sequence goes on from it; a newer evaluation
  during the retries drops the rest.
* A newer evaluation waits until the running sequence ends, and replaces
  an evaluation that waits.
* Two sinks may point to the same property, so a pulse, such as setting
  a bit and clearing it, is two sinks. A stateless transformation could
  not produce it otherwise. In a mapping without order, two sinks that
  point to the same property give an invalid mapping.
* The rate limit applies to each write of the sequence.

## Who May Write

Today, whoever can write an AIMC or AID decides which hosts DataLink
connects to and which AAS elements it writes, within the allowlist and
the credential bindings. Device writes add two groups: whoever edits an
AIMC decides which device datapoints are written from which AAS elements
or devices, and whoever can change the value of a source element drives
the device.
The second group is usually larger, such as everyone who may edit an
operational submodel in Studio. DataLink does not learn who changed a
value; BaSyx Go's events do not carry the caller.

The design keeps the decision on the operator's side. Writes are off until
the operator allows them per AID interface in DataLink's configuration:

```yaml
devices:
  writes:
    maxPerSecond: 10   # per device endpoint
    allow:
      - aid: urn:example:sm:pm-200:aid
        interface: InterfaceModbus
        origin: modbus+tcp://pm-200.plant.example.com:502
        properties: [setpoint, enable]   # all of the interface if left out
        from: [urn:example:sm:pm-200:setpoints]   # submodels that may drive them
```

* A device sink without a matching entry gives an invalid mapping.
* `origin` pins the device as the credential bindings do (see
  [Credentials](design.md#credentials)). The resolved address of every
  write must have it, so an edit of the AID's `base` can not send writes
  to another allowlisted host.
* `properties` lists the property definitions by idShort. An AID author
  can still change the register, node or topic behind a listed name;
  operators who need to prevent that restrict who may edit the AID.
* `from` lists the submodels whose elements may be sources of writes to
  this interface. It is required. For a device source, that is the
  submodel of its AID, so a device drives another only if the operator
  names it. With it, the operator names the
  submodels whose write access in the AAS server they control, such as
  with BaSyx Go's ABAC rules, and an AIMC author can not wire a submodel
  that everyone may edit to a device.
* The allowlist still applies to every connection.
* Credentials come from the existing bindings. A form whose `security`
  names another scheme than the endpoint gets that scheme's binding, so a
  device with separate users for reading and writing needs no new
  configuration.

DataLink's AAS identity needs only read access to the sources of write
plans.

The admin API does not write to devices. `POST /dry-run` of a write plan
takes the values of its AAS sources in the request body, since it does not
read AAS sources with DataLink's identity, reads its device sources once
as dry runs do today, evaluates the mapping, and
returns for each device sink the request it would send: method and URL,
Modbus function, address and registers, OPC UA node and data type, MQTT
topic, QoS and retain, or SNMP agent, OID and type, with the payload. It sends nothing and needs the
`datalink-device` role, as today. A one-off write endpoint is not part of
this design; if it comes, it needs a role of its own, since holders of
`datalink-device` may today reach devices only to read.

## Errors and Status

Device sinks use the plan states of [Errors and Status](design.md#errors-and-status).
A refused or failed write makes the plan `failing` until a write of that
sink succeeds. For each device sink, the status lists:

* the target without credentials: binding, origin, and the path, register,
  node or topic,
* the last value handed to the writer and when,
* the last result and when: `written`, `sent` (MQTT QoS 0), `refused` with
  the device's answer (HTTP status and up to 1 KiB of the body, Modbus
  exception code, OPC UA status code, MQTT reason code, SNMP error
  status), `failed` with the
  error, `unknown` after an unclear failure of a write that is not
  retried, or `loop` with the element and plan,
* the pending value, if one waits for the rate limit or a retry.

Metrics and traces:

* `datalink_device_writes_total{endpoint,result}`, with the results above
  except `loop`, which shows only in the status, by the origin of the
  device's endpoint. `datalink_writes_total` keeps
  counting AAS writes only.
* The `write` span gets the attribute `target` (`aas` or `device`) and,
  for a device, the endpoint and the result.

Each device write is logged at info level as a record of what DataLink
sent to which device: the plan, SinkId, endpoint, target, the value, the
result, and the event or the source that caused it (`lost events` after
DataLink missed events). Unlike other
payloads, the value is logged above debug level; it is cut to 1 KiB, as
error text is. A log is no tamper-proof audit trail by itself, so an
installation that needs one ships these records to a store that is.

Status in the AAS: the person who changes a setpoint in Studio does not
see whether the device took it. Studio can show the status from
`GET /mappings` through its DataLink connection (Studio ADR 0062), which
needs no change to the AAS content. Writing a status to the AAS stays the
open question of #1.

## Testing

* Plan tests with submodels from files: each binding's writing and
  non-writing forms, the `const` rule, mixed sinks, two sinks of one property with and without
  `orderRelevant`, device-to-device mappings, a missing or
  non-matching `devices.writes.allow` entry (`origin`, `properties`,
  `from`), `events.source: none` with and without AAS sources, and the
  cycle check within one AIMC, including a mapping that reads and writes
  one register.
  The tests turn mappings of the PM-200 demo in `testdata/` into write
  mappings.
* Encoding tests: for every `modv_type`, byte and word order, encoding
  and then decoding with the existing decoder gives the value back; OPC
  UA conversions to each data type with their ranges; `min_max` and
  `enum`.
* Runner and writer tests with fake endpoints, in real time: an event
  causes one read and at most one more after it, unchanged values and
  unchanged polls cause no write, first values evaluate silently, ordered
  sequences with a refusal in the middle, coalescing, the
  rate limit, retries of idempotent writes, no retry of POST after an
  unclear failure, no retry of a refused write, the ownership check, and
  the runtime loop guard, with a fake lookup of DataLink's AAS writes and
  the running plans that close the loop or only feed the plan.
  The type rule and nested properties have no plan tests of their own,
  and `actions` none since DataLink does not run them.
* The simulators learn writes: `internal/modbussim` functions 05, 06, 15
  and 16 with configurable exceptions, `internal/opcuasim` writable and
  non-writable nodes, `internal/mqtttest` records publishes and can refuse
  them, and `internal/snmpsim` has writable and read-only objects and a
  read and a write community.
* Integration tests (testcontainers): BaSyx Go with the feed; the test
  PATCHes a source Property, which one mapping writes to the register of
  the Modbus simulator, the node of the OPC UA simulator, an HTTP
  endpoint and a topic of the MQTT test broker, all in the test's
  process. The value at the start is not written, and a refusal of the
  Modbus device leaves the others written. Another test reads the agent
  of `internal/snmpsim` into the AAS and sets an object of it, with the
  community from a credential binding. The other event sources and dry
  runs of write plans are not covered there.
* The failover test has a mapping that writes to an HTTP endpoint in the
  test's process. The replica that runs it is stopped, and later frozen;
  after each, the other replica writes the next change, and the device
  gets every change exactly once.

## Order of Work

1. Plan and encoding: device sinks for Modbus and OPC UA, the
   `devices.writes` configuration, the loop rule. Without a writer, plans
   stay invalid with a finding that writes are not enabled.
2. Triggering and the device writer, with the status and metrics, behind
   the configuration of step 1.
3. HTTP and MQTT writes.
4. Device sources in write plans, and ordered sinks.
5. Dry runs of write plans, and Studio: device sinks in the AIMC editor,
   the order of sinks, the warning for OPC UA without security, the
   status in the AIMC view, and the Node-RED export, which today writes
   only to the AAS.
6. Actions, once an AID version defines them.

## Decisions

The maintainer settled the questions of the first draft on 2026-12-16:

* Writing to assets is a BaSyx extension. The gaps in AID and AIMC are
  not brought to the IDTA working groups for now.
* A write plan sends nothing when it starts.
* A mapping may read one device and write another.
* OPC UA writes over a channel without security are allowed, with a
  warning in DataLink's log and in Studio.
* The log records the value of each device write.
* Sinks can be written in order, with `orderRelevant` of the Sinks list
  (2026-12-17). A tool that checks AIMC instances against IDTA 02027 may
  flag it, since the template sets it to false.

## Open Questions

* Writing a status to the AAS stays the open question of #1.
