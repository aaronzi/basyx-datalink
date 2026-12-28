<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Reading a WAGO PFC200 over MQTT, OPC UA and Modbus TCP

The stock `eclipsebasyx/datalink:0.4.1` image read the same nine signals over
all three protocols from a WAGO 750-8212. Six distinct samples matched across
all 27 raw AAS properties and five calculated properties. The test ran on
23 December 2026 with firmware 04.03.03 (25) and CODESYS runtime 3.5.18.40.

| Test bench | Connected controller |
| --- | --- |
| [![WAGO PFC200, power supply, circuit breaker and I/O modules on a DIN rail](assets/wago/bench.webp)](assets/wago/bench.webp) | [![Powered controller connected to an Ethernet switch with the link and status LEDs lit](assets/wago/connected.webp)](assets/wago/connected.webp) |

The PLC program generated a new sample about every 1.1 seconds. The readings
are simulated. The program ran on the physical controller in the photos.

## What reached the AAS

One Asset Interfaces Description (AID) described the three connections.
One Asset Interfaces Mapping Configuration (AIMC) contained four mappings.
Each target property had a single writer.

| Mapping | Input | Target submodel | Properties |
| --- | --- | --- | ---: |
| 1 | MQTT subscription, QoS 1, plain text, retain off | `OperationalData` | 9 |
| 2 | OPC UA monitored items, 500 ms requested sampling interval | `OperationalDataOPCUA` | 9 |
| 3 | Modbus TCP input registers, 500 ms polling | `OperationalDataModbus` | 9 |
| 4 | Four signals from the same MQTT interface | `DerivedData` | 5 |

For example, one matched sample had 230 V and 1,371 mA. Mapping 4 converted
the current to 1.371 A and calculated 315.33 W, matching the PLC's
`ActivePower`. The other blocks converted 26 °C to 78.8 °F and mapped error
code 0 to `Ready` and `HasError = false`.

The verifier read a fresh group of nine MQTT messages starting with
`Voltage`, then compared it with the four submodels. It allowed up to
900 ms for independent updates to arrive. It compared raw measurements with
a relative tolerance of 0.000002 or an absolute tolerance of 0.00001.
The error code and name had to match exactly. The six matches included a
change from `Ready` to `UnderVoltage`. These are simulated equipment states.

<details>
<summary>Selected readings from all six matches</summary>

| Sample | Voltage (V) | Current (mA) | PLC power (W) | Block result (W) | PLC state | Block category |
| ---: | ---: | ---: | ---: | ---: | --- | --- |
| 1 | 230 | 1371 | 315.33 | 315.33 | Ready | Ready |
| 2 | 226 | 1518 | 343.068 | 343.068 | Ready | Ready |
| 3 | 222 | 1665 | 369.63 | 369.63 | Ready | Ready |
| 4 | 218 | 1812 | 395.016 | 395.016 | Ready | Ready |
| 5 | 214 | 1959 | 419.226 | 419.226 | Ready | Ready |
| 6 | 250 | 1894 | 473.5 | 473.5 | UnderVoltage | Voltage |

Power values are rounded to three decimal places. In sample 6 the PLC
reported `UnderVoltage` at 250 V. The test checked that the mappings
preserved that simulated status. It did not evaluate electrical thresholds.
The verifier looked for distinct matches, so these rows cannot establish
a delivery rate or the absence of gaps.

</details>

<details>
<summary>Signal names, MQTT topics and Modbus register layout</summary>

Each MQTT topic starts with `Environmental/`. The OPC UA variable names
match the AAS property names. This register layout belongs to the test
program. Addresses start at zero.

| Property | MQTT suffix | OPC UA type | First register | Count |
| --- | --- | --- | ---: | ---: |
| Voltage | Voltage | Float | 0 | 2 |
| Current | Current | Float | 2 | 2 |
| ActivePower | ActivePower | Float | 4 | 2 |
| ActiveEnergy | ActiveEnergy | Float | 6 | 2 |
| Humidity | Humidity | Float | 8 | 2 |
| Temperature | Temperature | Float | 10 | 2 |
| CO2Level | CO2Level | Float | 12 | 2 |
| ErrorCode | ErrorCode/State | Int16 | 14 | 1 |
| ErrorName | ErrorCode/State/Name | String | 15 | 8 |

The program encoded 32-bit floats with the high byte and high word first.
It stored the signed error code in one register and the error name as
16 zero-padded ASCII bytes. It calculated `ActiveEnergy` as
`ActivePower × 0.67`, so that value could decrease.

</details>

## Following one sample in BaSyx Studio

These Full HD screenshots replay a later recording with example hostnames.
The overview shows the eight numeric signals. The ninth, `ErrorName`, is
text. The three interfaces each expose nine properties.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/wago-overview-dark.webp">
  <img alt="BaSyx Studio Overview showing eight live charts, three WAGO interfaces with nine properties each and four mappings" src="assets/readme/wago-overview-light.webp">
</picture>

In Mapping 4, follow `Current` through the conversion from 527 mA to
0.527 A. The calculation block multiplies that by 238 V to produce
125.426 W. Compare it with `ActivePower` above. The simulated error code 5
produces `Current limit` and `HasError = true`.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/mapping-editor-dark.webp">
  <img alt="Studio’s block editor showing DataLink running Mapping 4, with current in amps feeding both CurrentA and the calculation of CalculatedPowerW" src="assets/readme/mapping-editor-light.webp">
</picture>

## Certificate and access checks

### MQTT over mutual TLS

The PLC published to Mosquitto on port 8883. Its certificate identity had
write access only to the nine topics. DataLink's identity had read-only access to
`Environmental/#`. The [broker connection](design.md#mqtt-over-tls) used
`mqtts://` and a client certificate bound to the broker origin.

Mosquitto logged TLS 1.3 for both the PLC and DataLink. A separate read-only
subscriber received 30 messages per topic after the switch to 0.4.1.
All nine values changed. All 270 messages arrived at QoS 1 with retain off.
The broker logs showed no rejected publishes from the PLC. We checked
delivery separately because the PLC's send counter cannot confirm that a
broker access rule allowed a message.

| Check | What happened |
| --- | --- |
| Connect a test client with and without a certificate | Mosquitto accepted the client certificate with TLS 1.2 and 1.3. Without it, the handshake failed on both versions. |
| Point the PLC at a broker with the wrong IP address in its certificate | WAGO DataAgent 1.13 reported `host name verification failed` on all six recorded attempts. The broker logged a TLS failure in each corresponding second. No MQTT session opened and the broker received no publications. |
| Point DataLink at a DNS alias missing from the certificate | DataLink reported `x509: certificate is valid for mqtt-secure, not broker-mismatch`. All nine sources reported errors and the dry run returned no output values. |

For the PLC test, both broker certificates came from the same trusted CA.
We changed only the port to 8884 and restarted DataAgent. Its six errors
fell between 09:31:30 and 09:32:46 UTC. The packet excerpt covers the first
two attempts. Two later connections closed before MQTT during restoration.
We excluded them from the six matched attempts. The logs do not establish
the TLS version of the failed handshakes.

The PLC reconnected with TLS 1.3 at 09:33:06 UTC after we restored port 8883.
One group of nine failed during the switch. The PLC skipped about 93 more
groups while disconnected. It had no offline queue, leaving a permanent
gap of about 100 seconds.

For the DataLink test, two DNS names pointed to the same isolated broker.
We kept the port, certificate, CA, client credentials and recorded messages
fixed. Both stock 0.4.1 and an earlier lab build produced the same error
and two failed handshakes each. With the correct name, each read all nine
values over TLS 1.3 before and after the mismatch. Each phase started a
fresh instance. The live PLC stayed on its usual broker. During the test,
a separate subscriber received eight or nine messages per live PLC topic.
The longest interval on one topic was 1.135 seconds.

### OPC UA with SignAndEncrypt

The original self-signed server certificate encoded the Basic Constraints
boolean `TRUE` as `01` instead of the DER value `FF`. Loading it in
`opcua.trust` stopped DataLink 0.4.1 at startup with
`opcua.trust: x509: invalid basic constraints`.

An earlier lab build pinned the original certificate and read all nine
signals. It rejected a changed certificate, a different hostname and the
IP address. The six matches above used stock 0.4.1 with a new certificate.

We imported a password-protected PKCS#12 file into the controller's
**Own Certificates** store. The new RSA 3072 certificate used a separate
OPC UA CA, SHA-256, `CA:FALSE`, `serverAuth` and no `keyCertSign`. It kept
the original application URI and DNS name. The controller selected it after
a reboot. All 14 advertised endpoints presented the same certificate we
issued. The issuing CA did not need to be installed on the PLC.

DataLink trusted only that server certificate. The endpoint URL used the
DNS name in the certificate. The PLC trusted DataLink's application
certificate. User login was anonymous. The channel used `SignAndEncrypt`
and `Basic256Sha256`. See [OPC UA certificates](design.md#opc-ua-certificates)
for the distinction between discovery and the secure session. The PLC
also allowed unencrypted reads. DataLink required encryption for its session.

| Check on the physical PLC | What happened |
| --- | --- |
| Trust a different server certificate with the same DNS name and application URI | DataLink refused the actual server with HTTP 502 and `x509: certificate signed by unknown authority`. |
| Present a fresh client certificate with the same application identity | DataLink returned HTTP 502 and `EOF`. An independent untrusted client recorded the PLC's `0x80130000` (`BadSecurityChecksFailed`) before timing out. |
| Use the trusted pair | DataLink read all nine signals before and after the rejection tests. |

The PLC status is a general security error. The successful controls and
the single certificate change in each test distinguish the two failures.

### Modbus TCP

DataLink read input registers with function 04 on port 1502, unit ID 1.
The PLC also answered a read for unit ID 2. A read past register 22 returned
exception 2. Separate controller checks on this simulator returned exception 1
for functions 01, 02, 03, 05, 06, 15 and 16. The mapping only issued reads.
This Modbus TCP connection had no encryption or peer authentication.

## Ethernet disconnect and recovery

On 23 December 2026 we disconnected only the PLC's Ethernet cable, then
reconnected it to the same switch port. The PLC stayed powered. The first
unanswered ping and the first successful probe after the outage were about
70 seconds apart. We left DataLink and Mosquitto running and observed the
mappings for another two minutes.

| Observation | Time after the first successful probe |
| --- | ---: |
| First change in the Modbus TCP submodel | 0.3 s |
| MQTT observer received the next publication | 44.5 s |
| First change in the MQTT submodel | 44.5 s |
| First change in the block outputs | 44.8 s |
| First change in the OPC UA submodel and first match across all 32 properties | 49.7 s |
| Fourth distinct match across all 32 properties | 52.7 s |

All four mappings recovered without intervention. During the 125 seconds
after the link returned, 69 distinct samples matched across all 32 AAS
properties and the corresponding MQTT readings and calculations. We
sampled the submodels about every 300 ms. These times describe one trial
and include delays outside DataLink. The ping times approximate when network access changed.

**A running subscription can have stale values.** During the outage, Modbus
and OPC UA reported `degraded`. Both MQTT mappings stayed `running` while
the AAS held the last readings. The observer saw a gap of about 115.6 seconds
between voltage messages. It then received 105 complete groups of nine MQTT
messages in under a second. Of those groups, 40 matched readings already
observed over Modbus after the link returned.

The burst shows why a new arrival can contain an older reading. The payloads
had no source timestamp or sequence number, so we could not establish the
exact age of each reading, where buffering occurred or whether any samples
were lost or duplicated.

## Controlled reboot from WAGO Web-Based Management

We selected **Reboot** in WBM. The controller stayed powered and connected
to Ethernet. Mosquitto recorded the PLC closing its connection. OPC UA and
Modbus switched to `degraded` before the PLC stopped answering pings. Both
MQTT mappings stayed `running` while their values stopped changing.

The first missed ping and the next successful probe were about 25 seconds
apart. Voltage messages stopped for 50.7 seconds. The table uses the first
successful probe after the outage as time zero.

| Observation | Elapsed time |
| --- | ---: |
| Mosquitto logged the PLC reconnecting with TLS 1.3 | 6.6 s |
| The observer received the first MQTT message | 16.9 s |
| The MQTT submodel and block outputs matched the new sample | 17.3 s |
| All nine OPC UA values matched a new MQTT sample | 19.1 s |
| The first Modbus properties changed | 26.7 s |
| All 32 AAS properties matched one sample | 27.6 s |
| Four distinct samples had matched | 30.6 s |

The first changed Modbus snapshot contained the new current of 1,950 mA
and the previous power of 36.3 W. At 242 V the expected power was 471.9 W.
We counted a complete match only after all three sets of nine properties
and the five block outputs agreed with one MQTT sample and its calculations.

Over 125 seconds after the first successful probe, we confirmed 89 distinct
matches. DataLink, Mosquitto and the AAS service kept running.

## Cold start after power loss

We left Ethernet connected and asked the operator to restore PLC power
60 seconds after the first missed ping. The PLC answered about 31 seconds
after that cue. The monitor recorded about 91 seconds between the first missed
ping and the first successful probe. It did not measure the switching
times or the supply voltage.

| Observation | Time after the first successful probe |
| --- | ---: |
| Mosquitto accepted the PLC connection with TLS 1.3 | 6.3 s |
| The first Modbus TCP properties changed | 15.3 s |
| The observer received the first MQTT message | 16.2 s |
| The first MQTT properties and block outputs changed | 16.5 s |
| The first OPC UA properties changed | 18.6 s |
| All 32 AAS properties matched one sample | 18.9 s |
| Four distinct samples had matched | 22.2 s |

Mosquitto still had the old connection when the PLC reconnected with
the same client ID. The broker replaced it. The observer saw a 108.0 second
gap between voltage messages. After the gap, the readings resumed about
1.1 seconds apart.

A single changed property did not establish recovery. One OPC UA snapshot
showed 226 V and 1,068 mA with the previous power of 75.446 W. About 300 ms
later all three submodels and the calculation block agreed on 241.368 W.

In the 125 seconds after the first successful probe, the MQTT observer
received 100 messages per topic. We verified 97 distinct matches across
all 32 AAS properties. The monitor sampled the AAS about every 300 ms,
so these counts cannot establish how many messages, if any, were lost.

DataLink, Mosquitto and the AAS service kept running.
The existing certificate settings worked without operator intervention.

## Restarting only the MQTT broker

We restarted Mosquitto 2.1.4 on port 8883 and kept the PLC, DataLink and
the AAS service running. Both MQTT mappings switched to `degraded`.
The OPC UA and Modbus TCP mappings stayed `running`. During the MQTT gap
we observed 14 distinct samples for which all nine OPC UA and Modbus
properties agreed.

| Observation | Time from the restart request |
| --- | ---: |
| Mosquitto reported it was running again | 0.2 s |
| DataLink reconnected with TLS 1.3 | 1.1 s |
| The PLC reconnected with TLS 1.3 | 15.1 s |
| Both MQTT mappings returned to `running` | 15.2 s |
| All 32 AAS properties matched a fresh sample | 21.6 s |
| Four distinct samples had matched | 25.0 s |

The MQTT observer received the remaining four messages of a group that
started before the interruption, followed by five complete groups. Those
five groups matched readings already seen on OPC UA and Modbus. The next
complete group arrived about 5.8 seconds later.

**Automatic reconnection did not guarantee complete delivery.** We saw
13 distinct samples on both OPC UA and Modbus that the observer never
received as complete MQTT groups during the test. The observations cannot
identify where those samples went missing. During the 126 seconds after
the restart request, we confirmed 96 distinct matches across all 32
AAS properties.

## Restarting only DataLink

We restarted the stock DataLink 0.4.1 container. The PLC, Mosquitto and
the AAS service stayed up. The interface description, mapping configuration
and Studio block script had the same checksums before and after the restart.

| Observation | Time from the restart request |
| --- | ---: |
| Mosquitto logged DataLink reconnecting with TLS 1.3 | 0.44 s |
| The Modbus TCP mapping reported `running` | 0.58 s |
| The OPC UA mapping reported `running` | 1.04 s |
| Both MQTT mappings also reported `running` | 1.35 s |
| The monitor saw new timestamps for all inputs and outputs | 1.77 s |
| All 32 AAS properties matched one fresh sample | 1.93 s |

The independent MQTT observer saw a full group of nine messages while
DataLink was disconnected. That group contained 242 V and 920 mA. We
observed it in the OPC UA and Modbus submodels. We did not observe the
corresponding update in the MQTT or derived submodels. The PLC published
at QoS 1 with retain off. The broker logged a clean start for DataLink.

The next sample reached all four submodels. The blocks converted 1,067 mA
to 1.067 A, calculated 253.946 W at 238 V, converted 21 °C to 69.8 °F
and produced `Voltage` and `HasError = true` for the simulated fault.
We verified 113 distinct matches over 126 seconds after the restart
request. All mappings resumed without manual changes to subscriptions,
certificates or blocks.

## 24-hour endurance run

On 23–24 December 2026, stock DataLink 0.4.1 ran the same four mappings
for 24 hours. **78,506 of 78,539 complete MQTT groups (99.958%)** matched
all 27 raw and five calculated properties in a single AAS polling cycle
within 1.5 seconds of the ninth message.

An independent MQTT subscriber recorded 706,859 messages at QoS 1 with
retain off. Each group started with `Voltage` and contained one message
per signal. We excluded the eight messages of a final incomplete group.

The monitor read the four submodels in sequence over 214,171 cycles.
The median interval between cycle completions was 415.5 ms and the
longest was 2.88 seconds. We replayed each 1.5-second window independently,
including reads that fell in overlapping windows. The replay agreed with
the live monitor on every complete group.

All four mappings reported `running` in all 78,260 status checks. The
monitor recorded no AAS or mapping API read errors. Across 1,438 Docker
samples, DataLink, the broker and the AAS server kept the same start
times and reported zero restarts. DataLink container memory peaked at
31.02 MiB in those samples. It averaged 29.79 MiB in hours 12–18 and
29.71 MiB in hours 18–24.

### Intermediate value preservation

For the 33 remaining groups we checked the five seconds before and after
the ninth message. We counted a value only in its expected property.

| What the AAS reads showed | Groups |
| --- | ---: |
| Each submodel matched in full, across different cycles | 14 |
| Every expected value appeared, but at least one submodel never matched in full | 4 |
| At least one expected value never appeared in that window | 15 |

In five of the 15 groups, the only missing value was on the OPC UA
path. Three involved voltage and two involved energy. For example,
the MQTT and Modbus submodels showed 238, 234 and 230 V. The OPC UA
reads went from 238 to 230 V. Two cycles matched the other 31 properties
while OPC UA still showed 238 V.

The comparison starts with groups the MQTT observer received. During
a separate 5.50-second gap between MQTT voltage messages, the MQTT
submodel stayed at 222 V while both OPC UA and Modbus showed 218, 214,
250 and 246 V. Those four intermediate readings had no corresponding
MQTT group to compare.

These results measure agreement at read time. Values can repeat, and
a short-lived update can fall between reads. Without a PLC sequence
number and a trace of notifications and writes, we cannot distinguish
a missed read from an update that never reached the AAS. This first run used
the default queues in 0.4.1.

## Second endurance run

On 25–26 December 2026 we repeated the 24-hour test with the same
controller, four mappings and 1.5-second comparison window. After four
communication disruptions, the affected mappings recovered automatically.
The share of groups that matched all 32 properties fell from **99.958%
to 99.930%**.

The second run used a local build of [commit 19e82f6](https://github.com/eclipse-basyx/basyx-datalink/commit/19e82f6dcc2a2c9f0016a72ee8efcebb27dca6b1).
Only the OPC UA mapping used [ordered delivery](design.md#ordered-delivery-to-aas-properties).

In the second run the observer recorded 706,853 MQTT messages. Eight
arrived before the first `Voltage` message and three formed an incomplete
group later in the run. Of the 78,538 complete groups, the last arrived
with only 79 ms left. It had no match before shutdown, so we excluded it from
the rate. Neither run recorded a container restart or an AAS or mapping
API read error.

In 12 of the 52 groups with a value absent from the wider window, only
one OPC UA value was missing. The first run had five such groups.
The server can revise the requested sampling interval and queue size.
The build, settings and communication conditions changed together, so
these results cannot isolate the effect of any one change.

### Recovery after communication gaps

On 25 December, 45 of the 55 unconfirmed groups fell within 41 minutes.
During that period Modbus TCP reads timed out four times. The OPC UA
watchdog also timed out during the first incident. The affected mappings
returned to `running` without operator intervention.

| Incident in time order | Gap between MQTT voltage messages | Ordered queue overflows in the surrounding minute | Time to a fresh match |
| --- | ---: | ---: | ---: |
| 1 | 11.87 s | 33 | 4.26 s |
| 2 | 6.31 s | 4 | 1.59 s |
| 3 | 6.11 s | 0 | 1.37 s |
| 4 | 6.64 s | 5 | 1.39 s |

We started the timer when the last affected mapping reported `running`.
We then looked for a new MQTT group that began after that status change.
The timer stopped at the end of the first AAS read cycle that matched
such a group across all 32 properties. These times exclude the outage.

After the longest voltage gap, the MQTT observer received ten complete
groups in 87 ms. About 0.6 s later the OPC UA mapping had 29 updates
queued. We did not record individual OPC UA notifications or establish
the cause of the gaps.

In run 2, the 32 slots in DataLink's ordered queue covered all nine
OPC UA signals and included the update being written. We sampled
`datalink_queue_overflows_total` about once a minute from the second run
onward. It recorded 42 updates in run 2 that DataLink could not admit
because the queue was full. It counts individual updates across the
mapping. Each MQTT group represents nine values. During the third
incident's sampling interval, five groups went unconfirmed even though
the counter did not increase.

## Comparing four 24-hour runs

In run 4, the AAS writes from the OPC UA mapping matched all 511,397
changes observed over MQTT in order per signal. The monitor still
could not confirm 468 complete groups within 1.5 seconds.
A polling cycle checks whether 32 properties agree when read. A trace
can also show updates between reads.

Runs 2 and 3 used the same local build of `19e82f6`. On 26–27 December
2026 we changed only the OPC UA mapping's ordered queue capacity from
32 to 128. On 27–28 December we kept those settings and added tracing
to DataLink and its OPC UA client (gopcua v0.9.5). This diagnostic build
has its own timing and memory costs. We did not measure them separately.

| Setting or observation | Run 1 | Run 2 | Run 3 | Run 4 |
| --- | ---: | ---: | ---: | ---: |
| DataLink | Stock 0.4.1 | `19e82f6` | `19e82f6` | `19e82f6` with tracing |
| Requested OPC UA sampling interval | 500 ms | 200 ms | 200 ms | 200 ms |
| Requested queue size per monitored item | 1 | 4 | 4 | 4 |
| OPC UA delivery to the AAS | Latest value | Ordered, 32 | Ordered, 128 | Ordered, 128 |
| Complete MQTT groups evaluated | 78,539 | 78,537 | 78,542 | 78,543 |
| All 32 properties matched in one cycle | 78,506 | 78,482 | 78,458 | 78,075 |
| Matched within 1.5 s | 99.958% | 99.930% | 99.893% | 99.404% |
| Unconfirmed groups | 33 | 55 | 84 | 468 |
| Most groups completed in 250 ms | 2 | 10 | 2 | 6 |
| Peak ordered queue depth in status polls | N/A | 30 | 18 | 36 |
| Ordered queue overflows | N/A | 42 | 0 | 0 |
| AAS polling cycles | 214,171 | 202,638 | 205,705 | 209,201 |
| Median interval between cycle completions | 415.5 ms | 435.2 ms | 432.4 ms | 427.1 ms |
| Mean DataLink memory in the final 12 hours | 29.75 MiB | 29.27 MiB | 29.49 MiB | 41.29 MiB |
| Peak sampled DataLink memory | 31.02 MiB | 31.20 MiB | 32.20 MiB | 55.82 MiB |
| Mean sampled DataLink CPU | 2.13% | 2.27% | 2.30% | 2.83% |

In run 4 the server granted **300 ms** sampling for all nine items,
four entries per item and a 100 ms publishing interval. We did not
record the negotiated settings in earlier runs. The ordered queue in
DataLink is separate from the nine queues on the server.

### What the polls could confirm

Run 3 recorded 706,894 MQTT messages. Seven preceded the first
`Voltage` message. The last complete group had only 143 ms left and
only the block results matched before the cutoff. We excluded that
group. Run 4 recorded 706,887 messages in complete groups and the last
group matched before the cutoff. Replaying each 1.5-second window
independently reproduced the monitor's classifications in both runs.

For each unconfirmed group we also checked the five seconds before and
after its ninth message. The rows below are mutually exclusive.

| What appeared in the wider window | Run 1 | Run 2 | Run 3 | Run 4 |
| --- | ---: | ---: | ---: | ---: |
| All 32 properties matched in one cycle | 0 | 1 | 0 | 3 |
| Each submodel matched in full across different cycles | 14 | 1 | 17 | 131 |
| Every value appeared, but some submodels never matched in full | 4 | 1 | 13 | 65 |
| At least one value never appeared in its property | 15 | 52 | 54 | 269 |

In run 3, 27 groups missed the deadline only on the OPC UA path and
lacked a single OPC UA value in the wider window. These involved voltage
20 times and humidity seven times. Run 4 had 36 such groups. Only run 4
recorded the individual writes.

### How 234 V fell between reads

In one run 4 group, the OPC UA submodel appeared to jump from 238 to
230 V, just as in the first run. The trace showed what happened in
run 4. Times are relative to the ninth MQTT message.

| Elapsed time | Observation |
| ---: | --- |
| 1.014 s | The OPC UA client received 234 V. |
| 1.396–1.404 s | The monitor read 238 V from the OPC UA submodel. |
| 1.467 s | The AAS acknowledged the write of 234 V. |
| 1.487 s | The AAS acknowledged the write of 230 V. |
| 1.752–1.760 s | The monitor read 230 V. |

The acknowledgements were 20 ms apart. They give no exact measure of
how long 234 V was visible. We cannot reconstruct the first run's writes
from this example.

### Following each change through DataLink

We used the first MQTT reading of each signal as its baseline. We
skipped consecutive equal readings and counted a return to a previous
value as a new change. We aligned the beginning and end of each sequence
by value and time, then compared every change in order.

| Signal | Changes per signal |
| --- | ---: |
| Voltage, current, active power, active energy, humidity and CO₂ | 78,542 each |
| Temperature | 8,727 |
| Error code and error name | 15,709 each |

For each of the 511,397 changes, the decoded notification, callback,
ordered queue admission and successful AAS write agreed in value and
order within that signal. The trace covered the full day with no gaps
in the recorded notification sequence numbers and no reported trace
drops or OPC UA overflow flags.

The trace began before the MQTT comparison and ended after it. Of
511,452 notifications, 32 preceded the aligned baselines, nine supplied
the baselines and 14 followed the observation period. One of those 14
was still queued when the trace ended. All other notifications had a
successful write response.

This comparison starts with changes observed over MQTT. The PLC
supplied no shared sequence number. Equal values, changes missed by
both observers and changes before server sampling limit what we can
infer. The trace covers only the OPC UA mapping. Across all mappings,
the counters recorded 25 source replacements and 4,028 sink replacements
in run 4. Those counters do not identify the affected signals.
The comparison cannot establish that every PLC update reached every
submodel or that a reader could observe all nine signals together.

### Bursts, timeouts and recovery

Run 3 had no degraded mapping transitions. Its longest interval between
MQTT voltage messages was 2.44 s. Run 4 saw two longer gaps alongside
Modbus read timeouts. The Modbus mapping recovered automatically.
We timed fresh matches [as in run 2](#recovery-after-communication-gaps).

| Voltage gap | MQTT groups received after the gap | Time from `running` to a fresh match |
| ---: | --- | ---: |
| 6.56 s | Six groups completed in 222 ms | 1.73 s |
| 6.16 s | Five groups completed in 155 ms | 1.59 s |

During the first burst the trace recorded 37 of 128 slots in use,
one more than the highest status poll. The disturbances differed
between runs. We cannot tell how a 32-slot queue would have handled
these same events.

The block mapping also reported three Lua timeouts in run 4. It
returned to `running` after 0.84, 0.93 and 5.58 s respectively. The
first error reported a context deadline. The other two named a library
function and a 100 ms limit. That message came from the parent process
waiting up to 200 ms for a worker response. It could not identify a
slow function. [Issue #112](https://github.com/eclipse-basyx/basyx-datalink/issues/112)
describes the problem. The build used here did not include the fix in
[PR #113](https://github.com/eclipse-basyx/basyx-datalink/pull/113).

The monitor recorded two AAS read timeouts in run 3 and four in run 4,
plus one mapping API timeout in run 4. Intervals between polling loop
starts exceeded two seconds twice in run 3 and 17 times in run 4.
No read cycle finished in four unconfirmed windows in run 3 and
17 in run 4. We retained four unconfirmed groups in run 3 that coincided
with local preparation for run 4. Timing alone cannot establish a cause.
The sampled start times and restart counts showed no container restarts
in either run.

## Limits

These checks cover this PLC program, firmware and the DataLink builds
described above. Each controlled recovery test ran once. The timings
include PLC startup, network and service delays where applicable. They
do not predict a worst case.

The PLC certificate change required a reboot. We measured 47 seconds of
port downtime and started stock DataLink after the new certificate was
active. We measured reboot recovery separately with the certificates
unchanged. We did not test expired certificates or revocation. Both MQTT
name mismatch tests used a trusted CA. Neither tested an unknown CA.
