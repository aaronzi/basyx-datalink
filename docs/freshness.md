<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# When is a mapped reading still usable?

Project draft for [DataLink #97](https://github.com/eclipse-basyx/basyx-datalink/issues/97).
No IDTA submission, endorsement or new IDTA identifiers.

A subscriber can stay connected to a broker while a publisher goes silent.
On recovery the broker can deliver a reading measured minutes ago. The [recovery trials](wago-pfc200.md#ethernet-disconnect-and-recovery)
show why we need two questions. When did this signal last report? How old
was the measurement?

Keep the Asset Interfaces Description (AID) and Asset Interfaces Mapping
Configuration (AIMC) unchanged. Use DataLink's opt-in deployment limits
for source freshness. The optional [DataQuality submodel](data-quality.md) implements a BaSyx
proposal. Test it with a second processor before agreeing on shared semantics.

## What the published templates carry

[IDTA 02017, AID 1.2][aid] §§2.3 to 2.6 describe the interface, endpoint
and interactions. §§2.8, 2.14, 2.16, 2.19 and 2.20 describe an object with
nested number and string fields. The top-level property has the form.
Its children describe payload fields. A field's `valueSemantics` can
reference a concept. The name `timestamp` alone establishes no time origin.

[IDTA 02027, AIMC 2.0][aimc] §§1.3, 2.5 and 2.7 require a positive interval
in seconds for a synchronous source that needs polling. `PollingInterval`
overrides `DefaultPollingInterval`. MQTT ignores both. Polling every second
requests a read every second. It says nothing about whether that read
succeeds, returns a cached sample or misses a deadline. Even the Modbus
`modv_pollingTime` in AID §2.24.2 concerns polling rate.

AIMC §1.3 calls for re-evaluation on input change. §1.4 specifies stateless
`aimc_main(sources)` in a `text/plain` Blob. Inputs use `SourceId` and the
returned table uses `SinkId`. Without a transformation, source and sink
counts must match and equal IDs pair them one to one. These clauses
define neither an expiry timer nor a quality argument to Lua.

### One message, three ordinary values

[Download the example AAS environment](freshness-example.json). It contains
three instance submodels. Use a simulated transport for `broker.invalid`.
Inject this message on `demo/sample`.

```json
{"value":21.5,"timestamp":"2026-01-01T12:00:00Z","quality":"Good"}
```

The MQTT form selects `subscribe` and `application/json` (AID §§2.23,
2.24.3 and Annex B.2). Endpoint security references the example's
`nosec_sc` (§§2.5, 2.25 to 2.27). Each AIMC source references a nested
collection under `InterfaceMQTT.InteractionMetadata.properties.Sample.properties`
in `https://example.org/aid`. Each sink references a Property in
`https://example.org/data`. There is no script.

| Nested definition | SourceId = SinkId | Expected target and value |
| --- | --- | --- |
| `value` (number) | `Reading` | `Reading` (xs:double) = 21.5 |
| `timestamp` (string) | `MeasuredAt` | `MeasuredAt` (xs:string) = `2026-01-01T12:00:00Z` |
| `quality` (string) | `Quality` | `Quality` (xs:string) = `Good` |

Change only the last string to `Bad`. Ordinary forwarding still maps
the numeric field. The templates give no rule to invalidate it. Separate
updates can also mix samples. A processor needs an explicit agreement to
interpret these fields together and must retain their common message
identity before splitting them. Reading the latest three Properties cannot
establish that identity.

### What changes with the protocol

AID §§2.24.2 to 2.24.4 describe how to access Modbus, MQTT and OPC UA
data. They provide no common AIMC selector for native status or timestamps.

* For a plain MQTT payload `21.5` or an ordinary Modbus register, only
  receipt can be timed locally. Device time and measurement quality remain
  unknown unless the application supplies them.
* [OPC UA Part 4 v1.05.07 §7.11, Table 131 and §§7.11.3 to 7.11.5][ua]
  associates a value with status and distinct source and server times.
  Source time can mark the last change of value or status. Server time
  records when the server received or knew the value to be accurate.
  Neither necessarily dates a new measurement. [§7.10, Table 130][trigger]
  explains why the default `STATUS_VALUE` trigger can stay quiet for a
  healthy, stable signal.

## What DataLink already does

[DataLink #106](https://github.com/eclipse-basyx/basyx-datalink/pull/106)
implemented [source freshness][freshness] for [#94][94]. Configure
`freshness` in DataLink YAML by exact mapping ID and `SourceId`.
Both limits are off by default. Set either or both to positive durations.
The first deadline reached wins. Polling intervals and the OPC UA
monitored item queue size set no deadline. For example, to watch just the numeric field above,
configure a silence limit for the first mapping.

```yaml
freshness:
  "https://example.org/aimc#0":
    Reading: {maxSilence: 5s}
```

* `maxSilence` starts when the runner starts. Each successful observation
  of that source restarts the monotonic timer, even if the value repeats.
  Other topics and keepalives do not count. A retained message can count
  as activity even if its measurement is old.
* `maxSourceAge` waits for the first reading. It currently uses only
  the native OPC UA `sourceTimestamp`. DataLink compares UTC times at
  receipt and counts elapsed time locally after that, including time
  spent in the queue. A missing or future timestamp makes the source
  stale immediately. There is no clock tolerance or fallback to server
  or receipt time.

In the MQTT example, `timestamp` and `quality` remain ordinary mapped
values. Setting `maxSourceAge` on `Reading` would give `missingTimestamp`
even with a valid `MeasuredAt` string. Use `maxSilence` for periodic MQTT
publishers. It cannot detect an old measurement delivered just now.

### Expiry and recovery

At the deadline the runner marks the source stale without waiting for
a message. The mapping becomes `degraded` unless a failure takes precedence.
The last usable reading stays visible but drops out of calculations.
Independent direct pairs can still update. Expiry alone causes no evaluation.
A new usable reading within all enabled limits clears staleness even if
the number is unchanged. Recovery cannot revive pending device commands
invalidated by expiry. If no other source or failure holds the mapping
back, it returns to `running`.

DataLink checks inputs before handing results to the AAS writer and before
device sends and retries. Writes already handed off or in flight can
finish. Ordered device sequences share the earliest deadline of their
participating watched inputs.

### Output policy in DataLink

[DataLink #95][95] implements the quality table below and
[per-output checks](design.md#output-observations). Each direct pair
uses its own input. For Studio blocks DataLink checks the executable Lua,
including guards and intermediate values. The graph in a comment carries
no authority. Unsupported scripts use all inputs. Split mappings if
unrelated failures would then stop an output.

Both `outputPolicy` checks are optional. Set `requireGood` to block Unknown.
Set `maxInputSkew` to bound the spread of native timestamps. Missing time
blocks a required skew check. Neither option binds the MQTT fields of the
example. The [synthetic regression](../internal/runtime/outputs_test.go)
uses native metadata for rejection and retry cases. With no native status,
all four Studio inputs remain Unknown and the five outputs still work.

[Mapping diagnostics](design.md#source-observations) distinguish the
current decision, last usable observation and evidence for each delivery
stage. A Bad observation for 22 leaves the earlier 21.5 and its Good
status together. If the earlier PATCH succeeds later, only that earlier
observation is recorded as written. A later usable 21.5 updates the
calculation even if no new PATCH is needed.

### Diagnostics

[GET /mappings and the individual mapping route][observations] keep
`receivedAt` for acquisition and `at` for arrival at the runner. OPC UA
can add source and server timestamps, full `statusCode` and `severity`.
`sourceValues` retains the last usable reading. `sourceFailures` records
rejected observations, including Uncertain and Bad OPC UA statuses.
A timeout alone creates no failed observation.

Only stale sources appear in `sourceFreshness`, keyed by `SourceId`.
Each entry gives `reason` (`silence`, `sourceAge`, `missingTimestamp` or
`futureTimestamp`), `limit`, UTC `since` and `age` when measurable.
A usable observation clears both diagnostics for that source.
`datalink_sources_stale` counts stale sources per replica.
`datalink_freshness_transitions_total{result}` counts `stale` and
`recovered` transitions. The [#96][96] implementation can publish [output evidence](data-quality.md)
for AAS readers. The template remains a project proposal.

### Change-only sources

An unchanged OPC UA node or BACnet COV signal may be healthy while quiet.
Leave both limits off in that case. Watch a separate periodic heartbeat
with its own silence limit, or use bounded polling of a readable,
non-observable property for periodic verification. A heartbeat verifies
only its own path. DataLink adds no verification reads, changes no
subscription triggers and preserves the device timestamp.

## Where a rule could live

Both specifications point to their AASX definitions in Annex A.1.
Use the [AID 1.2.2][aidpkg] and [AIMC 2.0.1][aimcpkg] artifact corrections
with the unchanged PDFs. The AIMC cover says 1.0, but its version history,
§2.3 semantic ID and §1.4 identify 2.0. The example follows the package
by omitting `Sinks.orderRelevant` (default true in [Part 1, SubmodelElementList][list]).
AIMC §2.8 Table 7 specifies `false`. No example outcome depends on write order.

AIMC §§2.4 to 2.9 require one Sources list and one Sinks list per mapping,
each with at least one entry. A Source has one reference, one nonempty ID
unique within that list and at most one polling interval. A Sink has one
reference and one locally unique nonempty ID. AID §2.14 requires one
`forms` collection and permits one nested `properties` collection for the
object. Neither template defines a deadline child here. Adding one would
need a separate convention even if an AAS parser accepts the collection.

| Option | What travels | If the processor lacks support |
| --- | --- | --- |
| Deployment policy | Nothing in the model. Bind limits to a resolved mapping and source. Recheck references on reload because list positions can change. | The same model can run with different deadlines or none. |
| Namespaced annotation | An Extension on the Source collection could carry a static limit. A ValueQualifier on an instance Property could describe its current quality. | A reader may ignore or drop the annotation and keep forwarding values, even after expiry. Require positive capability confirmation before relying on enforcement. |
| Companion submodel | One entry per target with a full ModelReference, observation times, quality, freshness, reason and effective limits. Existing scalar paths stay intact. | Readers of the scalar alone see the last write. A missing or uncorrelated entry leaves usability unknown. |

Check IDTA 01001 Part 1 [3.1.2 common attributes][common31] and
[constraints][rules31] for the 3.1 template packages, and [3.2 common
attributes][common32] and [constraints][rules32] for DataLink's SDK.

* `Referable` inherits `HasExtensions`. Extension names are unique per
  element (AASd-077). For example, use name `ExampleMaxSilenceSeconds`,
  `valueType` `xs:double`, value `"5"` and an external semantic ID
  `https://example.org/policy/maxSilenceSeconds`. Extensions are proprietary.
* On a `Qualifiable` Property, a `ValueQualifier` could use type
  `ExampleQuality`, `xs:string` value `"Good"` and semantic ID
  `https://example.org/quality`. Qualifier types must be unique per element
  and values match their types (AASd-021, AASd-020). Set the kind explicitly.
  A ConceptQualifier describes static semantics. TemplateQualifier belongs
  to the template here (AASd-119, AASd-129). Do not copy template cardinality
  qualifiers to these instances.
* For a companion entry, use [Reference and Key][ref] (AASd-123, AASd-125,
  AASd-128). Start with Submodel `https://example.org/data`, then Property
  `Reading`. Include intermediate keys and list indices where applicable.
  An idShort alone can match multiple submodels.

These annotations illustrate metamodel options only. Neither template
assigns them semantics or requires processors to preserve them. Template
validator acceptance and round trips remain unverified.

## Proposed rules for comparison

The [implemented limits][freshness] cover silence and native source age.
The rules below propose common behavior across processors. They go
further on replay detection, clock uncertainty and binding payload fields
to a measurement. DataLink still permits a Lua default for a missing
unwatched input with no output checks. A failed or expired dependency
blocks the result. In particular,
DataLink marks missing or future native time stale when age checking
is enabled. The proposal distinguishes unknown evidence from expiry
and blocks use in both cases when that evidence is required.

1. Track each signal separately. An observation is a successfully decoded
   sample for that signal, including a repeated value. Keep its value,
   quality, source time and original receipt together through queues.
   Record rejected attempts separately. Never let a retry, cached delivery,
   known duplicate, broker heartbeat or unrelated topic renew the deadline.
   Without a sequence or trusted timestamp, an undetected replay can look
   like a new observation.
2. Measure silence from the last accepted receipt with a monotonic clock.
   Before the first sample, report unknown and withhold the result. If
   configured, start the silence deadline at activation. At or beyond the
   limit, mark stale even without traffic. For change-only signals, enable a
   silence check only with periodic observations of that signal, such as
   bounded verification reads. A separate heartbeat cannot refresh it.
   A successful read leaves the source timestamp unchanged.
3. Check source age separately when the timestamp has an agreed meaning.
   For UTC age `a = now - sourceTime` and combined clock error bound `e`,
   first exclude missing times, unbounded errors and times more than `e`
   in the future as unknown. Otherwise expire when `a - e >= limit`, pass
   when `a + e < limit` and report unknown for an overlapping interval.
   Never substitute server, receipt, evaluation or sink-write time.
   Recheck age as time passes, including before a queued
   write. A retained or buffered old sample cannot clear expiry.
4. Freshness is stale if any enabled check expires, fresh if all enabled
   checks pass with an observation, otherwise unknown (including no checks).
   Keep the last usable value for inspection. Block dependent results after
   a failure, on expiry or when required evidence is unknown. Recover only
   on a new acceptable observation passing the required checks, even if
   its number is unchanged. Expiry or recovery alone must never issue a device command.

The proposed quality states describe measurement evidence independently
of freshness. Good means the source reports a usable value. Uncertain
means questionable, Bad means unusable and Unknown means no recognized
assessment. A measured equipment
fault can itself be a Good observation. Transport success cannot promote
Unknown to Good.

For each derived output apply the first matching row to its required inputs.

| Inputs | Output quality | Proposed action |
| --- | --- | --- |
| Any Bad | Bad | Suppress |
| Otherwise any Uncertain | Uncertain | Suppress, preserving DataLink's OPC UA rejection |
| Otherwise any Unknown | Unknown | Allow only if quality is optional |
| All Good | Good | Allow subject to freshness and successful acquisition |

For dependent outputs, any stale input makes the result stale. Otherwise
any unknown freshness makes it unknown. The result is fresh only if all inputs are fresh.
Keep the oldest contributing receipt and earliest comparable source time.
If any required source time is absent, derived source time is unknown.
Block results when a required time spread exceeds its limit or cannot be
checked. A new calculation cannot refresh an input.

Use matched IDs for direct mappings. For generated code use dependencies
the processor can verify. For arbitrary Lua assume all sources unless
independence is proven. Split mappings if needed. Keep this state outside
`aimc_main(sources)` and pass the same values. Report the reason for a
suppressed output even when its last scalar stays unchanged.

## Validation matrix for a second processor

We verified forwarding in two of the twelve rows using
[AAS-Camel-DMP at 67d26f8](freshness-camel.md). In a separate
[mixed-sample control](freshness-camel.md#control-for-mixed-samples),
DataLink sent three PATCHes and AAS-Camel-DMP sent nine after the same
message. Both ended at 22 with Bad. Applying the writes one by one
could temporarily pair 22 with Good on either path. This tests ordinary
forwarding only. Compare every write as well as the final values.

The other ten rows describe proposed outcomes. We found no matching
policies in this AAS-Camel-DMP revision. These rows remain unverified, with no
failure assigned. DataLink's [source checks][freshness] cover some of
the same cases but do not interpret the MQTT fields as native metadata.

For the two forwarding cases leave policy off. For policy tests, use a
processor that implements the rules and monitor its decisions before
sink deduplication. Treat each MQTT object as one sample for `Reading`,
with `timestamp` as measurement UTC and `quality` as required evidence.
Use a simulated clock starting at the message time, a 5 s silence limit,
an 8 s age limit and zero clock error unless stated. Advance the message
timestamp with each send unless a case fixes it. Reset each case to
the initial Good sample at t = 0 unless specified. Times below are seconds.

| Case | Stimulus | Expected result |
| --- | --- | --- |
| Baseline (verified) | Send the example, then change only quality to Bad, policy off | Read 21.5 and the original timestamp. Quality becomes Bad. No implicit gate. |
| Startup | Start empty, receive nothing | Unknown and no output, then stale at 5 with no observation |
| Stable signal | Repeat 21.5 every 1.1 with advancing timestamp through 9.9 | Fresh, Good and usable at 10 despite unchanged number |
| Silent publisher | Keep broker and another topic active | Fresh at 4.999, stale at 5. Retain 21.5 and block dependent writes. |
| Buffered sample and recovery | At 12 deliver a sample stamped 1. At 13 deliver 21.5 stamped 13. | Age 11 at receipt, still stale despite Good. Fresh and usable at 13. |
| Age alone | Accept a sample stamped 1 at 7 after silence, then wait | Fresh at 7, stale at 9 despite only 2 of silence |
| Unusable input | At 1 send 22 with Bad, then at 2 send 22 with Uncertain | Keep the latest rejection separate from 21.5 at 0. No dependent output. |
| Unknown evidence | In separate runs at 1 omit timestamp, omit quality or set age to 7.9 with error 0.2 | Missing time or overlapping bound gives unknown age. Missing quality gives Unknown. Block in each case. |
| Plain value | MQTT text or Modbus register, only silence enabled, quality optional | Fresh on receipt, quality Unknown, no source time |
| Change only | Stable OPC UA value, silence only, verified at 4 | Fresh at 5 with original source time. Without further verification expire at 9. |
| Derived | Use fresh Good inputs of 238 V and 0.527 A. Keep voltage and temperature reporting. Stop current for 5 s, then restore it. | 125.426 W, then suppress power and current conversion, then recover. Independent temperature continues. |
| Ignored Extension (forwarding verified) | Add only the example limit Extension, no local rule, reader ignores it | Ordinary forwarding remains possible. No expiry guarantee. |

The example passed the [3.1.2][schema31] and [3.2][schema32] JSON schemas.
An offline DataLink check at `3a600b9` resolved the references and decoded
the three fields. At `c091730` the [runner tests][runner] cover the two
limits, queued readings and recovery. The [loopback MQTT test][mqtt-test]
keeps the broker connected while one topic expires and recovers on the
same value. These tests do not establish atomic writes.
Record processor and version, enabled rules, input and receipt times,
decisions, reasons and observed writes for each run. Record unsupported
features separately from failures.

## Decisions before adoption

* DataLink ([#94][94]) uses positional mapping IDs, expires at the first
  deadline and requires a restart for YAML changes. Rediscovery keeps
  the clock for an unchanged plan. How should a shared rule handle
  reordering, replay and clock uncertainty?
* Compare [#95][95] with a second implementation. How can processors
  verify the same dependencies and agree on explicit payload bindings?
  The [control](freshness-camel.md#implications-for-the-proposals)
  checks ordinary forwarding only.
* [#96][96] Try the [provisional template](data-quality.md) with another
  producer. It uses one typed snapshot with absolute deadlines. A separate
  scalar's observation identity remains unknown. Review the cost of copying
  the value, permissions, clock bounds and native collection replacement before adoption.
* Reconcile the matrix with both implementations before selecting any
  exchange format or identifiers. A request to IDTA needs a separate decision.

[freshness]: https://github.com/eclipse-basyx/basyx-datalink/blob/c0917309324b22f7d613e958dcd604909a206486/docs/design.md#source-freshness
[observations]: https://github.com/eclipse-basyx/basyx-datalink/blob/c0917309324b22f7d613e958dcd604909a206486/docs/design.md#source-observations
[runner]: https://github.com/eclipse-basyx/basyx-datalink/blob/c0917309324b22f7d613e958dcd604909a206486/internal/runtime/freshness_test.go
[mqtt-test]: https://github.com/eclipse-basyx/basyx-datalink/blob/c0917309324b22f7d613e958dcd604909a206486/internal/admin/admin_test.go#L632-L685
[94]: https://github.com/eclipse-basyx/basyx-datalink/issues/94
[95]: https://github.com/eclipse-basyx/basyx-datalink/issues/95
[96]: https://github.com/eclipse-basyx/basyx-datalink/issues/96
[aid]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Description/1/2/IDTA%2002017_Submodel_Asset%20Interfaces%20Description.pdf
[aidpkg]: https://github.com/admin-shell-io/submodel-templates/tree/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Description/1/2/2
[aimc]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Mapping%20Configuration/2/0/1/IDTA%2002027_Submodel%20Asset%20Interfaces%20Mapping%20Configuration.pdf
[aimcpkg]: https://github.com/admin-shell-io/submodel-templates/tree/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Mapping%20Configuration/2/0/1
[ua]: https://reference.opcfoundation.org/specs/OPC-10000-4/7.11
[trigger]: https://reference.opcfoundation.org/specs/OPC-10000-4/7.10
[list]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.1.2/spec-metamodel/submodel-elements.html#SubmodelElementList
[ref]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/referencing.html#Reference
[common31]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.1.2/spec-metamodel/common.html
[rules31]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.1.2/spec-metamodel/constraints.html
[schema31]: https://github.com/admin-shell-io/aas-specs-metamodel/blob/v3.1.2/schemas/json/aas.json
[common32]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/common.html
[rules32]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/constraints.html
[schema32]: https://github.com/admin-shell-io/aas-specs-metamodel/blob/v3.2.0/schemas/json/aas.json
