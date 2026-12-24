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
and aas-client3.2-golang v1.0.0-rc.2. The integration and failover
suites use floating `latest` tags for both BaSyx Go images. The loopback
checks below used [1.1.6][go] and [1.1.8][release] with the 3.2 API. No new 3.1 server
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
| Snapshot | SubmodelElementCollection | 1 | Complete publisher-owned subtree. Initially empty |
| Record | SubmodelElementCollection | 0..1 in Snapshot | Decision and delivery history as of publication |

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

Each snapshot uses native [Part 1 elements][elements].
A generic browser can inspect
`Meter.Snapshot.Record.Current.ValidUntil` and discover its semantic ID.
A consumer still needs the decision rules below. The example CLI prints
a JSON summary for convenience.

In the following tables each name is both a fixed idShort and a suffix
in the namespace above. Use SubmodelElementCollections for groups and
Properties for scalars. Each child occurs once unless marked optional
(0..1). Omit absent children and never infer their values. All Properties
have values. Times use `xs:dateTime` in UTC with `Z` and up to nine
fractional digits without trailing fractional zeros. Flags use
`xs:boolean` with `true` or `false`. Limits use positive `xs:long`
nanoseconds in canonical decimal form. Parse without rounding. Absence
disables a limit. Pass on every limit that affects a decision.

| Record child | Type | Meaning |
| --- | --- | --- |
| TargetSubmodel, TargetPath | xs:string | Exact target identifier and idShort path, repeated to detect a moved binding |
| ValueType | xs:string | Target DataTypeDefXsd name such as `xs:double` |
| PublishedAt | time | Start of this publication attempt, before acknowledgement |
| PropertyCount | xs:int | Number of other descendant Properties of Record, including list items' Properties |
| Policy | group | Required flag `RequireGood` and optional limit `MaxInputSkewNs` for the spread of source times, equality allowed |
| Current | observation group | Current decision, including rejected inputs |
| Reason | optional xs:string | Suppression reason below. Absence means no suppression |
| LastUsable | optional observation group | Latest accepted evaluation, even before delivery or after a skipped duplicate |
| Pending, Active, Failed | optional observation groups | Waiting, selected or in flight, and most recent unsuccessful delivery since success. A retry can occupy two roles |
| Written | optional observation group | Last acknowledged scalar write. Also requires `WrittenAt` (acknowledgement time) and `Value` (Property with the target datatype) |
| SameValue | flag | Converted value of LastUsable equals Written.Value exactly. False if either is missing or conversion is unconfirmed |

The machine-readable template shows the `xs:double` specialization used
in the example. For a different target, specialize only the datatype of
`Written.Value` to the exact target type when provisioning the template.
The profile requires this match. The generic schema cannot express a
datatype that depends on a referenced Property. Read the unit and quantity
from the referenced concept. Keep the lexical form passed to the scalar
client, including string content and decimal digits. A repository may
normalize a number. The example reports any lexical mismatch. Failed and
pending values are never copied. When `SameValue` is true the record
also represents the latest evaluation's value. Keep both sets of times.
No sequence spans producer restarts.

| Observation child | Type | Meaning |
| --- | --- | --- |
| Quality | xs:string | First applicable of Bad, Uncertain, Unknown (missing assessment or no inputs), Good |
| Freshness | xs:string | `stale` if an input expired or failed its required age check, `fresh` if every input has an observation and passing enabled limits, `unknown` otherwise |
| ReceivedAt, SourceTime | optional times | Oldest original receipt and oldest native source time, each omitted if incomplete |
| EvaluatedAt | time, optional in Current | Required for a result. Timer or input decisions may have none |
| Inputs | optional SubmodelElementList | One collection per dependency in stable producer order, omitted for none. Include all possible contributors if independence is unproven |
| ValidUntil | optional time | Earliest applicable deadline. Absent when none is known. A rejected attempt gives no renewal |

`Inputs` is ordered. Set typeValueListElement to SubmodelElementCollection
and semanticIdListElement to the `Input` concept. Each list item has
that semantic ID and no idShort. Identify it by position within the policy.
Each item has one `Quality` and optional times `ReceivedAt`, `SourceTime`
and `ServerTime` (the upstream server's own timestamp), and optional
limits `MaxSilenceNs` and `MaxSourceAgeNs`. The record carries no input
values or device addresses.

Require a receipt for each monitored input in an accepted observation,
even when another input supplies an earlier deadline. Compute each
silence deadline from that input's original receipt and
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

Check every `fresh` claim against the attempt's own inputs, including
failed reads and quality rejections. Each input must have a receipt, an
enabled limit and a passing source-age check when required. Recompute
the deadline from the inputs even if a failed attempt omits `ValidUntil`.
A fresh claim requires `EvaluatedAt` strictly before that deadline. For
an unevaluated attempt use `PublishedAt`. Neither clock renews the last
successful reading.

Check suppression reasons in order. Bad or Uncertain takes precedence,
then stale input, then source failure or missing input (no new deadline).
For `missingInput`, require `unknown` freshness and no aggregate receipt.
A missing, future or already expired source time under an enabled age
limit blocks calculation even if the silence deadline is still ahead.
Under an age limit, a missing source time or a source time later than
a known receipt can explain a stale claim immediately. In all other
cases a deadline must have passed by publication, even if `ValidUntil`
is absent. A missing receipt alone cannot establish expiry.
Expiry of an earlier success does not make a newer attempt stale.
Require `missingQuality` only for Unknown under RequireGood. With a
positive skew limit, incomplete source times give `missingTimestamp`.
Only a newest source time later than the oldest plus the limit gives
`inputSkew`. Compare timestamps directly so that a very large spread
cannot saturate at the maximum representable duration.
Use calculation and waiting reasons only after these checks. A contradiction
gives unknown even after the earlier reading's deadline.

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
   `LastUsable`, `SameValue`, an acknowledged write, no outstanding
   delivery or failure, and valid inputs, policy and computed deadline.
   Each usable evaluation must precede its own expiry. The written
   evaluation and delivery attempts cannot be newer than `LastUsable`.
   When present, `Current.EvaluatedAt` must be at least as recent as
   `LastUsable.EvaluatedAt`. A write may finish after a later evaluation
   or after its inputs expire, without extending their lifetime.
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

Use [SSP-001 PutSubmodelElementByPath][put] at
`PUT /submodels/{id}/submodel-elements/{entry}.Snapshot`. Send the
entire collection in the standard application/json representation.
The only permitted level is deep, also the default. PUT can create
(201) or replace (204). This profile requires replacement. Send
[`If-Match: *`][rfc] to require an existing element and accept only 204.
A 201 means a server has already created an element against this policy.
Require enforcement by the repository and restrict permissions accordingly.
The wildcard checks existence only. It cannot detect recreation, bind
the scalar or prevent concurrent writers.

Require single-request replacement with old-or-new visibility for the
whole snapshot, including removal of omitted children. Read it in one
response. Never assemble it from successive child requests. Check the
PropertyCount to detect filtered fields. A count cannot detect every
torn record, substituted field or unauthorized writer. The API defines
no cross-submodel commit or shared revision token. Validate the store
before deployment, including authorization and any read replicas.

[BaSyx Go 1.1.8][release] handles [PUT in a transaction][tx] and
[reconciles child elements][reconcile]. Its [value-only PATCH decoder][patcher]
updates supplied fields, so omission can retain an earlier timestamp.
The [history profile][history] is optional. Neither history nor a response
code establishes the identity of a separately read scalar.

On disposable loopback Submodel Repositories 1.1.6 and 1.1.8 with strict
verification and PostgreSQL 18.3, a synthetic replacement removed a timestamp and
shortened a list. A malformed update returned 400 and preserved the
previous value. A conditional PUT at an absent path returned 412. During
40 alternating replacements on each version, 151 overlapping GETs on
1.1.6 and 148 on 1.1.8 observed only complete old or new combinations
of value, quality, list length and timestamp. These observations cover
two runs with one database each and no access filters.
They give no general guarantee for other stores or deployments.

### Access filters

The target and the copy have separate access rules. In the example, protect
both `Reading` in the operational submodel and
`Meter.Snapshot.Record.Written.Value` in the companion. A ModelReference
does not transfer permissions. Prefer denying the whole companion to
readers outside its access domain. If readers need some metadata, check
the raw responses for each role, including direct element reads, lists
and `$value`. Check history, exports, events and downstream caches separately.

A reader can still see `Freshness = fresh` after a filter removes a
deadline or a failed attempt. Studio and other consumers must validate
the complete entry and target before displaying a verdict. Return
`unknown` without a snapshot on a denied read, a masked value, a missing
required field or a count mismatch. Never recompute `PropertyCount` on
the filtered view. A filter on an optional field that the publisher
already omitted leaves the record intact.

On a disposable [BaSyx Go 1.1.8][release] Submodel Repository with strict
verification, PostgreSQL 18.3 and access filters, the publisher replaced
the collection in one conditional PUT (204). With only the original
hidden, the raw companion still contained the reading even though the
example consumer returned `unknown`. Hiding both Properties or masking
both values withheld the reading in all 11 tested GET views.

The run covered 19 identities across five cases (95 checks). During 40
alternating replacements, 788 concurrent reads matched one of the two
expected responses for their identity. With writes stopped, the complete
reader went from `usableSnapshot` to `stale`. Eight restricted or partial
views stayed `unknown`. These results cover synthetic AAS reads on one
repository. They do not establish the permissions of another deployment
or cover history, exports or events.

## DataLink deployment

Use the [YAML example][yaml] with a fixed Submodel Repository. Omit
`dataQuality` for zero extra requests. Provision the [instance][instance]
alongside the [unchanged control](freshness-example.json). Only `Meter`
has a configured writer. `Other` shows a complete reading of 22 in
a different submodel. At 12:00:05Z on 1 January 2026 it expires.
Do not load the template object as a destination.

1. Restrict writes to immutable bindings and trusted mappings. Grant
   DataLink read access to both models, update access to the exact scalar
   and replacement rights on the entire `Meter.Snapshot` subtree. Deny
   creation, deletion of the slot and changes to `Target`. Keep all
   operator-owned annotations outside the replaced subtree. Reserve the entire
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
redirects and registry configuration. Before each PUT it reads the
companion and target submodels and checks the address and type. Protect
the structure against concurrent changes between those requests.
Stop publication before moving an entry or changing permissions. Revoke
or remove old snapshots when retiring a mapping. A restarted runner
does not inherit a prior success. An initial scalar GET in lease mode
that suppresses a PATCH leaves `Written` absent until an actual success.

The runner uses [verified dependencies](design.md#output-observations) in
local and worker mode. Its sequence stays local. `writer.Delivery` pairs
the successful value and acknowledgement under one lock. A separate
record of the latest converted result before deduplication lets the
publisher check `SameValue` by observation identity and lexical value.
This also covers the interval after a calculation and before enqueue.
No rejected observation, delayed retry or unrelated calculation renews
the earlier write. No timer submits a device command.

### Capacity and failures

One serial worker samples the latest state per configured output in
round-robin order. Allow 100 ms between attempts plus request time.
Each attempt has a two-second total timeout, up to two model GETs and
one PUT. Budget at most ten attempts/s per replica in addition to
scalar writes, excluding transport or authentication retries. Limit
each observation to 64 contributors, the copied lexical value to 65,536
UTF-8 bytes and the encoded Snapshot to 256 KiB. These implementation
limits apply together. A large history can reach the byte limit first.
Every check reads whole models. Size the companion for all entries at
their maximum size. Both clients limit decoded responses to 4 MiB.
Before growing a snapshot, the publisher checks the projected compact
companion size with 64 KiB of headroom. Formatting, concurrent writers
and server normalization can still change the response size. Keep the
models small. Native fields cost more bytes than a packed string.

Repeated equal readings with unchanged quality can wait until halfway
from publication to the old deadline. With no deadline they can wait
for the 30 s recheck. An idle check repairs a cleared or replaced
snapshot without refreshing its inputs. An unchanged document needs
no PUT. Idle checks treat exactly equal decimal representations of
float, double and decimal values as unchanged, including `1e+06` returned
as `1000000`. The reader still checks lexical equality. A `waiting` decision gets 200 ms to settle. Changes, failures,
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
and a request in progress, `available` the last successful check or PUT,
`unavailable` a read failure, `invalid` a model or encoding problem and
`failed` a refused or failed PUT. `lastSuccess` is the UTC acknowledgement
time of the last successful companion PUT by this runner. Recovery
clears the failure state. No raw response goes into this diagnostic.

## Reproduce the checks

Run from the checkout with Go 1.26 or later. These tests use synthetic
data and disposable loopback endpoints.

```sh
go test -race -v ./examples/dataquality
go test -race -v ./internal/runtime -run 'OfflineAndRecovery|Interleavings|CompanionIsolation|Publication|StudioOutputs|OutputDelivery'
go test -race -v ./docs -run '^TestMixedSample$'
```

Ordinary tests run 133 seeds for `FuzzReading`. They vary input limits,
quality, delivery state and clock uncertainty. The reader must accept the
intact record and discard contradictory or partial evidence, even after
the previous reading expires. To explore more inputs for 30 seconds, run

```sh
go test ./examples/dataquality -run '^$' -fuzz '^FuzzReading$' -fuzztime=30s -parallel 4
```

`TestPublicationModel` compares the runner and writer with an independent
delivery model under a virtual clock. It exercises 1,200 schedules and
210 restarts. In each subtest name, `sS` marks scalar commit and reply,
`cpP` marks companion capture, commit and reply, and `a` or `b` adds a
new reading after A → B. The cases include dropped writes, lost replies
and retries. The reader pairs every observed scalar value with every
stored record just before and at expiry. These bounded schedules assume
each repository write becomes visible as a whole.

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
The hosted integration job runs `TestDataQualityReplacement` against
BaSyx Go `latest`. It replaces the example through the SDK and reads back both
the two-input and one-input forms. `TestDataQualityAccessFilters` uses the
same floating images with Keycloak, synthetic client identities and the
BaSyx Go access rules. It checks raw visibility, the consumer at publication
and expiry, and concurrent reads during replacement. The image versions
and read counts can differ from the 1.1.8 run above. To run both tests
on a disposable Docker host use

```sh
go test -count=1 -tags integration -run '^TestDataQuality(Replacement|AccessFilters)$' -v ./cmd/datalink
```

For a provisioned test service use

```sh
go run ./examples/dataquality -repository "$REPOSITORY" -entry Meter -target https://example.org/data -path Reading -uncertainty 10ms
```

Choose a defensible uncertainty. Omitting it disables positive decisions.
A receipt at 12:00:00Z with five seconds of silence expires at 12:00:05Z
with zero clock error. A new equal receipt at 12:00:04Z can extend the
snapshot to 12:00:09Z. It never changes `WrittenAt`.

| [#96][issue] criterion | Evidence |
| --- | --- |
| 1. Reuse, semantics and validation | Catalogue review above, `TestNativeTemplate`, `TestTemplateAndInstance`, SDK verification and schema checks |
| 2. Exact targets and attempt evidence | `TestExactTarget`, `TestOutputDelivery`, `TestStudioPublication` with different source-age and silence clocks |
| 3. Correlation and offline expiry | `TestPublicationModel`, `FuzzReading`, `TestInterleavings`, `TestReaderRejectsPartialEvidence`, `TestOfflineAndRecovery` and the [mixed-sample control](freshness-camel.md#control-for-mixed-samples) |
| 4. Bounded transitions and isolation | `TestPublicationBudget`, `TestPublicationBacklog`, `TestPublicationCannotTriggerDevice` and compiler reservations |
| 5. Opt-in, failures and lifecycle | `TestDataQualityAccessFilters`, `TestConfiguration`, `TestCompanionIsolation`, `TestPublicationRetirement` and unchanged `TestMixedSample` |
| 6. Consumer and mapping compatibility | `TestReader`, `TestTemplateAndInstance`, `TestStudioOutputs` and `TestStudioPublication` |

At a five-second silence limit, 100 equal observations in ten simulated
seconds produced eight GETs, four companion PUTs and one scalar PATCH.
A burst of 1,000 coalesced to one companion PUT in a run. Ten seconds of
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
[core]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/core.html
[common]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/common.html
[rules]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/constraints.html
[ref]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/referencing.html
[guide]: https://industrialdigitaltwin.io/aas-guides-antora/HowTo_SMT/1.1/index.html
[rfc]: https://www.rfc-editor.org/rfc/rfc9110.html#section-13.1.1
[elements]: https://industrialdigitaltwin.io/aas-specifications/IDTA-01001/v3.2/spec-metamodel/submodel-elements.html
[put]: https://github.com/admin-shell-io/aas-specs-api/blob/v3.2.1/SubmodelRepositoryServiceSpecification/V3.2_SSP-001.yaml#L907-L943
[release]: https://github.com/eclipse-basyx/basyx-go-components/releases/tag/v1.1.8
[go]: https://github.com/eclipse-basyx/basyx-go-components/tree/v1.1.6
[reconcile]: https://github.com/eclipse-basyx/basyx-go-components/blob/v1.1.8/internal/submodelrepository/persistence/submodel_element_reconciliation.go#L43-L107
[patcher]: https://github.com/eclipse-basyx/basyx-go-components/blob/v1.1.8/internal/common/model/model_value_only_decoder.go#L147-L206
[tx]: https://github.com/eclipse-basyx/basyx-go-components/blob/v1.1.8/internal/submodelrepository/persistence/submodel_element_write_database.go#L504-L570
[history]: https://github.com/eclipse-basyx/basyx-go-components/blob/v1.1.8/docu/user/aas_api_v3_2.md#history-configuration
[aid]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Description/1/2/IDTA%2002017_Submodel_Asset%20Interfaces%20Description.pdf
[aimc]: https://raw.githubusercontent.com/admin-shell-io/submodel-templates/e629f8ecfa05253b0e3b3e9aa1e2307404855bdd/published/Asset%20Interfaces%20Mapping%20Configuration/2/0/1/IDTA%2002027_Submodel%20Asset%20Interfaces%20Mapping%20Configuration.pdf
