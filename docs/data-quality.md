<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# DataQuality 1.0, a provisional BaSyx Submodel Template

A stored 21.5 can outlive its publisher. Read the [companion instance][instance]
and the operational Property through the AAS API. The companion holds a
complete observation with its own value. A clock can expire it after the
mapping processor stops. A separate read of 21.5 cannot establish which
observation wrote it.

This is a BaSyx proposal for review across producers, protocols and tools.
It has no IDTA assignment, endorsement or submission. The [template][template]
and the following reader rules do not require DataLink, an AIMC or an admin API.

## What we could reuse

We checked the [IDTA catalogue][catalogue] and [published artifacts][published]
at `e629f8e` (10 December 2026). The dates below come from the PDF version histories.

* [Sensor 4.0 Part 1, IDTA 02029-1, 1.0][sensor] (11 December 2025,
  package 1.0.1) defines `MeasurementTimestamp` (IEC CDD
  `0112/2///61360_7#CBA007`, supplemental `CBA008`) for the measurement
  instant and `Quality` (`0112/2///61360_7#CBA006`) for measured value
  quality. A source may instead timestamp its last change. A derived
  decision may use several measurements or lack a native verdict.
  Reusing those IDs for receipt, a deadline or an aggregate would change
  their meaning.
* [Time Series Data, IDTA 02008, 1.1][series] (1 March 2023, package
  1.1.3, §§2.2 to 2.4) groups values and times into records. Its
  `ValueQualityQualifier` (`0112/2///61360_4#ADA350`) supplies the
  good, bad and uncertain vocabulary. We reuse those distinctions.
  Unknown means no assessment. A record ID would identify a record
  within a series. Neither candidate defines the effective input limits,
  rejected attempt and successful delivery for an existing Property.
* [AID 1.2][aid] (5 October 2026, §§2.14, 2.23 and 2.24) describes access,
  payloads and protocol-specific additions to forms. [AIMC 2.0][aimc]
  (21 May 2026, §§1.3, 1.4 and 2.4 to 2.9) covers references, polling
  and stateless `aimc_main(sources)`. Polling requests a sample and sets
  no lifetime. Neither defines an output validity child. See the [package
  corrections and Sinks order discrepancy](freshness.md#where-a-rule-could-live).

### Metamodel validity and template conformity

[#96's Part 1 v3.1.1 link][old] ([1 August 2025][oldrelease]) describes common
attributes. The [draft](freshness.md) checks the template packages against
[v3.1.2][patch] (10 November 2025). For this separate model we select
[Part 1 v3.2.0][part1] (21 July 2026) and [Part 2 v3.2.1][part2]
(2 December 2026). The operations used below also appear in [API v3.2.0][api0]
(21 July 2026). [DataLink](../go.mod) uses aas-core3.2-golang v1.0.0-rc.1
and aas-client3.2-golang v1.0.0-rc.2. [BaSyx Go 1.1.6][go], the target of
the repository integration suite, advertises 3.2. No new 3.1 server
compatibility claim follows from the older examples.

[Part 1 Submodel][core] distinguishes Template and Instance. A schema
check cannot check a template's required children, semantics and
multiplicities by itself. Follow the specific template for additions.
The [IDTA authoring guide 1.1][guide] §9.2 Table 9 and §9.4 describe
`SMT/Cardinality` and repeatable names. Its rules for reusing a dropin
apply to that reuse. They give no general permission to add a mandatory
child to another template.

[Common attributes][common] and [constraints][rules] permit proprietary
Extensions with unique names (AASd-077). They confer no portable behavior.
A ValueQualifier can describe a value. Its type must be unique on the
element and its value must match the datatype (AASd-021 and AASd-020).
Keep TemplateQualifiers on the template (AASd-119 and AASd-129 here).
A processor may ignore annotations, as in the [ignored Extension control](freshness-camel.md).
This proposal adds a separate submodel. Existing AID 1.2, AIMC 2.0 and
operational submodels need no additions or edits.

## Portable profile

The Eclipse BaSyx DataLink project maintains the proposed identifiers in
its GitHub namespace. Append the suffix below to
`https://github.com/eclipse-basyx/basyx-datalink/semantics/DataQuality/1/0/`.
Each semantic ID is an ExternalReference with one GlobalReference key.
`Template` identifies the template object. Assign each instance a distinct
global ID. Use a new version for incompatible changes. The identifiers
are names, with no lookup or dereferencing requirement.

| Suffix | Element | Count in parent | Definition |
| --- | --- | --- | --- |
| Submodel | Submodel, kind Instance | 0..* per asset | One access domain for output observations |
| Entry | SubmodelElementCollection | 1..* | One stable, locally unique idShort per target |
| Target | ReferenceElement | 1 | Fixed ModelReference to a Property |
| Snapshot | Property, xs:string | 1 | One JSON document, value absent before first publication |

`Target` and `Snapshot` are fixed idShorts. `Entry__000__` is a template
placeholder. Use a stable idShort such as `Meter`. Match the submodel ID,
entry and target together. Reject duplicate targets, changed bindings
and unrecognized structures. Descriptions, display names and proprietary
Extensions cannot override these rules. Version 1.0 is closed to extra
children and snapshot members. Keep vendor diagnostics outside this model.

Follow [Part 1 Reference and Key][ref], especially AASd-123, 125 and 128.
Start with Submodel and its exact global identifier. Use a key of the
actual concrete type at every level, ending in Property. In this profile
intermediate keys are SubmodelElementCollection or SubmodelElementList.
After a list use a zero-based decimal position without leading zeros.
Other keys use exact case-sensitive idShorts. The [example][instance] has
`Reading` in `https://example.org/data` and `Channels[0].Reading` in
`https://example.org/meter/β?slot=1#lab`. The latter uses keys Submodel,
SubmodelElementList, SubmodelElementCollection and Property. Do not
URL-decode key values. Encode the UTF-8 submodel ID as unpadded base64url
for transport. Recheck positions after reordering. A reused position or
identifier can be indistinguishable from the original asset.

### Snapshot vocabulary

The semantic definition of `Snapshot` includes the following members.
This is one portable record encoded as UTF-8 JSON in an AAS string.
Generic clients can read the Property. They need this profile to interpret
the record and cannot query its members as individual AAS elements.
Required fields occur once. Optional fields occur zero or one time.
Omit missing optional fields. No nulls, duplicate names or inferred times.
Times are UTC RFC 3339 strings with `Z` and up to nine fractional digits,
without trailing fractional zeros. Durations are positive integer
nanoseconds. Parse them as integers without rounding. Absence disables
that limit. A producer must preserve all limits on which its decision relies.

| Member | Type | Meaning |
| --- | --- | --- |
| target | object | Required strings `submodel` and `path` repeat the exact target ID and idShort path so retargeting can be detected |
| valueType | string | Target DataTypeDefXsd name such as `xs:double` |
| publishedAt | time | Producer's start of this publication attempt, before acknowledgement |
| requireGood, maxInputSkewNs | boolean, optional duration | Require native Good on every input, and optional maximum spread of source times, equality allowed |
| current | observation | Evidence for the current decision, including rejected inputs |
| reason | optional string | Suppression reason below. Absence means no suppression |
| lastUsable | optional observation | Latest accepted evaluation, even before delivery or after a skipped duplicate |
| pending, active, failed | optional observations | Waiting, selected or in flight, and most recent unsuccessful delivery since success. A retry can occupy two roles |
| written | optional success | Last acknowledged scalar write, with its own observation and two additional required fields, `writtenAt` (time of acknowledgement) and `value` (string) |
| sameValue | boolean | Producer confirms the converted value of `lastUsable` equals `written.value` exactly. False if either is missing or conversion is unconfirmed |

`written.value` uses the XSD lexical form the producer passed to its
scalar client, in the unit of the target concept. Preserve strings and
decimal digits. The server may normalize numbers or round floats. The
example reader conservatively reports any lexical mismatch. Failed and
pending values are never copied. When `sameValue` is true the record
also represents the latest evaluation's typed value without repeating
the string. Keep both sets of times. No sequence spans producer restarts.

| Observation member | Type | Meaning |
| --- | --- | --- |
| quality | string | First applicable of Bad, Uncertain, Unknown (missing assessment or no inputs), Good |
| freshness | string | `stale` if any input expired, `fresh` if all have observations and passing enabled limits, `unknown` otherwise |
| receivedAt, sourceTime | optional times | Oldest original receipt and oldest native source time, each omitted if incomplete |
| evaluatedAt | optional time | Evaluation time. Required for a result. Timer or input decisions may have none |
| inputs | optional ordered array | One item per dependency in stable producer order, omitted for none. Include all possible contributors if independence is unproven |
| validUntil | optional time | Earliest applicable deadline. Absent when none is known. A rejected attempt gives no renewal |

Each input carries `quality` and optional `receivedAt`, `sourceTime`,
`serverTime` (the upstream server's own timestamp), `maxSilenceNs` and
`maxSourceAgeNs`. Input identity is its position within this result's
policy. The record carries no input values or device addresses.
Compute each silence deadline from that input's original receipt and
each age deadline from its own source time. Take the minimum across all
enabled limits. Adding the smallest limit to the oldest time can give
the wrong answer. Never rebase on a retry, an evaluation, a successful
write or publication. A receipt can document activity even for a retained
sample. A native time can mark a change instead of measurement. A replay
without identity or trustworthy time may look new.

Bad and Uncertain block use. Unknown can pass if Good is optional.
Missing time blocks required skew or age checks. A future source time
fails the age check. Skew compares the newest and oldest source times.
A valid equipment fault can have Good quality. Quality is independent
of expiry. The reason vocabulary is `waiting` (no completed decision yet),
`missingInput`, `sourceFailure`, `rejectedQuality`, `stale`, `missingQuality`,
`missingTimestamp`, `inputSkew`, `noResult`, `evaluationError` and
`sequenceBlocked`. A brief wait during reevaluation alone proves no expiry.

## Reading safely

Use [Part 2 SSP-001][api] `GetSubmodelById` for the companion and the
expected target. Require HTTP 200 and check both models. On a missing,
ambiguous, malformed or unreadable entry return unknown. Pin the expected
target independently. Never follow a URL supplied by a reference.
Before reporting expiry or use, validate the vocabulary, contributor
summaries and accepted history, including any delivery attempts. Return
unknown on contradictions even if the record says stale.

1. Compare the typed lexical value with the separately read Property.
   Report inconsistent on disagreement. On agreement the separate
   scalar's observation identity is still unknown.
2. Keep the acknowledged observation visible as history. Report stale
   on explicit expiry only if the stored observation's deadline had
   passed by publication. Missing source time can block an input without
   proving expiry. Check the stored deadline even during rejection.
   A same-value renewal uses the new evaluation's deadline. Exclude a
   missing or unbounded clock from positive decisions.
3. For use, require a complete, unblocked current decision equal to
   `lastUsable`, `sameValue`, an acknowledged write, no outstanding
   delivery or failure, and valid inputs, policy and computed deadline.
   Each evaluation must precede its own expiry. The written evaluation
   cannot be newer than the last usable evaluation. A write may finish
   after its inputs expire, without extending their lifetime.
   No deadline or incomplete coverage gives unknown. Treat the record
   as a statement by a trusted producer. A reader cannot verify omitted
   events, authenticity or actual sensor behavior from syntax alone.
4. Given combined clock uncertainty `e`, expire when `now - e >= validUntil`.
   Only use the embedded observation when `now + e < validUntil`.
   The overlap gives unknown. Recheck as time passes without any HTTP
   traffic. A stale record can stay stale even after an unseen recovery.

The [reader][reader] returns `usableSnapshot` only for the embedded
reading. Its `scalarIdentity` always stays `unknown`. Two reads, matching
times, hashes, equal values and local counters cannot distinguish
A, B, A from A alone. After scalar success with a lost companion update
a different value reveals disagreement. An old equal record may still
pass until its original deadline. Publishing pending evidence first
also leaves a window where the scalar has its previous value. A read
spanning either order can see both generations. A disconnected producer
can miss a rejection entirely. No deadline can detect that before expiry.

For [Studio #386][studio], show the observation time, quality, expiry and
effective thresholds as text beside the snapshot. Distinguish stale,
unknown, inconsistent and equipment status. Never promote a separate
live scalar to Good on this evidence. Clear the badge after a failed
refresh, ambiguous match or target change. Keep read permissions in force
for cached displays and offline packages. Connectivity is a separate signal.

### What the repository guarantees

[SSP-001][api] specifies a core-level `PatchSubmodelElementByPath-ValueOnly`
at `PATCH /submodels/{id}/submodel-elements/{entry}.Snapshot/$value`.
The application/json body is one JSON string under [PropertyValue][schema],
with success 204. No multi-field patch convention is needed.
[RFC 5789 §2][rfc] requires atomic application within one PATCH.
Require a repository that returns a complete old or new Property value.
Discard truncated documents. A valid but torn record from a nonconforming
store or an unauthorized writer may be undetectable.

The operation defines no shared revision token or conditional link to
the scalar. [BaSyx Go 1.1.6's handler][handler] uses a [database transaction][tx]
for a value update. Its [history profile][history] is optional and off by
default. Neither history nor the 204 response establishes cross-submodel
identity. These are source observations. The tests below use fixtures
and make no claim about concurrent visibility in a deployed repository.

## DataLink deployment

Use the [YAML example][yaml] with a fixed Submodel Repository. Omit
`dataQuality` for zero extra requests. Provision the [instance][instance]
alongside the [unchanged control](freshness-example.json). Only `Meter`
has a configured writer. `Other` demonstrates a distinct nested target.
Do not load the template object as a destination.

1. Restrict writes to immutable bindings and trusted mappings. Grant
   DataLink read access to both models, update access to the exact scalar
   and `Meter.Snapshot`, and no right to change `Target`. Reserve the entire
   companion from device, AAS and other writers. Restrict readers of every
   copy, including projections, history, exports and events, to those
   entitled to read the corresponding values and evidence. Use separate
   deployments for different access domains. The API cannot prove ACL
   equivalence. If you cannot enforce it, leave copying disabled.
2. Set `dataQuality.submodel` and `allowValueCopy: true` only after those
   checks. The scalar overrides are `DATALINK_DATAQUALITY_SUBMODEL` and
   `DATALINK_DATAQUALITY_ALLOWVALUECOPY`. Configure `entries` in YAML.
   Each key is the entry idShort. Pin the exact mapping ID, SinkId and
   target address. Recheck positional mapping IDs after edits. Restart for
   YAML changes. The compiler rejects conflicting mappings and companion
   sources, including reads of whole collections. Unmatched entries are
   idle. Do not configure device sinks as publication targets.
3. Set [freshness](design.md#source-freshness) and [output policies](design.md#output-observations)
   explicitly. Change-only sources may need a separate periodic read.
   OPC UA queue depth controls sampling retention. It sets no lifetime.
   Only native severity supplies quality. The existing MQTT `timestamp`
   and `quality` fields remain ordinary values. OPC UA subcodes remain
   in source diagnostics.

The publisher uses the existing AAS identity and lease owner. It refuses
redirects and registry configuration. Before each PATCH it reads the
companion and target submodels and checks the address and type. Protect
the structure against concurrent changes between those requests.
Stop publication before moving an entry or changing permissions. Revoke
or remove old snapshots when retiring a mapping. A restarted runner
does not inherit a prior success. An initial scalar GET in lease mode
that suppresses a PATCH leaves `written` absent until an actual success.

The runner uses [verified dependencies](design.md#output-observations) in
local and worker mode. Its sequence stays local. `writer.Delivery` pairs
the successful value and acknowledgement under one lock. A separate
record of the latest converted result before deduplication lets the
publisher check `sameValue` by observation identity and lexical value.
This also covers the interval after a calculation and before enqueue.
No rejected observation, delayed retry or unrelated calculation renews
the earlier write. No timer submits a device command.

### Capacity and failures

One serial worker samples the latest state per configured output in
round-robin order. Allow 100 ms between attempts plus request time.
Each attempt has a two-second total timeout, up to two model GETs and
one PATCH. Budget at most ten attempts/s per replica in addition to
scalar writes, excluding transport or authentication retries. Limit
each snapshot to 65,536 UTF-8 bytes before outer encoding. Use small
submodels. Every check reads whole models. Publication and the example reader
limit each decoded HTTP response to 4 MiB before parsing.

Repeated equal readings with unchanged quality can wait until halfway
from publication to the old deadline. With no deadline they can wait
for the 30 s recheck. An idle check repairs a cleared or replaced
snapshot without refreshing its inputs. An unchanged document needs
no PATCH. A `waiting` decision gets 200 ms to settle. Changes, failures,
expiry and recovery take the next available turn. A transient transition
can be coalesced away. A slow repository, many entries or short deadlines
can cause temporary expiry. Size the cycle below half the shortest
remaining lifetime. This is a latest-state view even for ordered mappings.

Failures back off per entry from one second to 30 seconds. Each retry
samples current evidence. A failed companion leaves scalar and device
delivery running. An unchanged resync preserves deadlines and backoff.
A replacement cancels the previous worker request. A timed-out request
already at the server could still commit late. Rechecks repair detectable
divergence. Readers cannot infer that the latest generation is visible.

Both [mapping routes](../internal/admin/openapi.yaml) add
`outputs[SinkId].publication` for bound outputs. `pending` covers startup
and a request in progress, `available` the last successful check or PATCH,
`unavailable` a read failure, `invalid` a model or encoding problem and
`failed` a refused or failed PATCH. `lastSuccess` is the UTC acknowledgement
time of the last successful companion PATCH by this runner. Recovery
clears the failure state. No raw response goes into this diagnostic.

## Reproduce the checks

Run from the checkout with Go 1.26 or later. These tests use synthetic
data and disposable loopback endpoints.

```sh
go test -race -v ./examples/dataquality
go test -race -v ./internal/runtime -run 'OfflineAndRecovery|Interleavings|CompanionIsolation|Publication|StudioOutputs|OutputDelivery'
go test -race -v ./docs -run '^TestMixedSample$'
```

To repeat the Part 1 schema check with Python and jsonschema installed, run

```sh
schema=$(mktemp)
curl -fsSL https://raw.githubusercontent.com/admin-shell-io/aas-specs-metamodel/v3.2.0/schemas/json/aas.json > "$schema"
python3 - "$schema" examples/dataquality/template.json examples/dataquality/instance.json docs/freshness-example.json <<'PY'
import json, sys, jsonschema
for path in sys.argv[2:]:
    jsonschema.validate(json.load(open(path)), json.load(open(sys.argv[1])))
    print(path, "OK")
PY
```

`TestReader` runs a complete HTTP example against a disposable repository.
For a provisioned test service with the example IDs, use

```sh
go run ./examples/dataquality -repository "$REPOSITORY" -entry Meter -target https://example.org/data -path Reading -uncertainty 10ms
```

Choose a defensible uncertainty. Omitting it disables positive decisions.
A receipt at 12:00:00Z with five seconds of silence expires at 12:00:05Z
with zero clock error. A new equal receipt at 12:00:04Z can extend the
snapshot to 12:00:09Z. It never changes `writtenAt`.

| [#96][issue] criterion | Evidence |
| --- | --- |
| 1. Reuse, semantics and validation | Catalogue review above, `TestTemplateAndInstance`, SDK verification and schema checks |
| 2. Exact targets and attempt evidence | `TestExactTarget`, `TestOutputDelivery`, `TestStudioPublication` with different source-age and silence clocks |
| 3. Correlation and offline expiry | `TestInterleavings`, `TestReaderRejectsPartialEvidence`, `TestOfflineAndRecovery` and the [mixed-sample control](freshness-camel.md#control-for-mixed-samples) |
| 4. Bounded transitions and isolation | `TestPublicationBudget`, `TestPublicationBacklog`, `TestPublicationCannotTriggerDevice` and compiler reservations |
| 5. Opt-in, failures and lifecycle | `TestConfiguration`, `TestCompanionIsolation`, `TestPublicationRetirement` and unchanged `TestMixedSample` |
| 6. Consumer and mapping compatibility | `TestReader`, `TestTemplateAndInstance`, `TestStudioOutputs` and `TestStudioPublication` |

At a five-second silence limit, 100 equal observations in ten simulated
seconds produced eight GETs, four companion PATCHes and one scalar PATCH.
A burst of 1,000 coalesced to one companion PATCH in a run. Ten seconds of
refusal produced four attempts. The Studio calculation gave 238 V × 0.527 A
= 125.426 W. Expiring Current suppressed both dependent outputs while
temperature continued. These tests establish client behavior only.

[issue]: https://github.com/eclipse-basyx/basyx-datalink/issues/96
[studio]: https://github.com/eclipse-basyx/basyx-studio/issues/386
[template]: ../examples/dataquality/template.json
[instance]: ../examples/dataquality/instance.json
[yaml]: ../examples/dataquality/datalink.yaml
[reader]: ../examples/dataquality/main.go
[catalogue]: https://industrialdigitaltwin.org/en/content-hub/submodels
[published]: https://github.com/admin-shell-io/submodel-templates/tree/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published
[sensor]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/sensor4.0/Part%201%20Measurement%20Value/1/0/1/IDTA%2002029-1_Template_Sensor4.0_MeasurementValue.pdf
[series]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Time%20Series%20Data/1/1/3/IDTA%2002008-1-1_Submodel_TimeSeriesData.pdf
[old]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.1.1/spec-metamodel/common.html
[oldrelease]: https://github.com/admin-shell-io/aas-specs-metamodel/releases/tag/v3.1.1
[patch]: https://github.com/admin-shell-io/aas-specs-metamodel/releases/tag/v3.1.2
[part1]: https://github.com/admin-shell-io/aas-specs-metamodel/releases/tag/v3.2.0
[part2]: https://github.com/admin-shell-io/aas-specs-api/releases/tag/v3.2.1
[api0]: https://github.com/admin-shell-io/aas-specs-api/blob/v3.2.0/SubmodelRepositoryServiceSpecification/V3.2_SSP-001.yaml
[api]: https://github.com/admin-shell-io/aas-specs-api/blob/v3.2.1/SubmodelRepositoryServiceSpecification/V3.2_SSP-001.yaml
[schema]: https://github.com/admin-shell-io/aas-specs-api/blob/v3.2.1/Part2-API-Schemas/openapi.yaml
[core]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/core.html
[common]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/common.html
[rules]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/constraints.html
[ref]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/referencing.html
[guide]: https://industrialdigitaltwin.io/aas-guides-antora/HowTo_SMT/1.1/index.html
[rfc]: https://www.rfc-editor.org/rfc/rfc5789#section-2
[go]: https://github.com/eclipse-basyx/basyx-go-components/tree/v1.1.6
[handler]: https://github.com/eclipse-basyx/basyx-go-components/blob/v1.1.6/internal/submodelrepository/api/api_submodel_repository_api_service.go#L2021-L2046
[tx]: https://github.com/eclipse-basyx/basyx-go-components/blob/v1.1.6/internal/submodelrepository/persistence/submodel_element_write_database.go#L972-L1015
[history]: https://github.com/eclipse-basyx/basyx-go-components/blob/v1.1.6/docu/user/aas_api_v3_2.md#history-configuration
[aid]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Description/1/2/IDTA%2002017_Submodel_Asset%20Interfaces%20Description.pdf
[aimc]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Mapping%20Configuration/2/0/1/IDTA%2002027_Submodel%20Asset%20Interfaces%20Mapping%20Configuration.pdf
