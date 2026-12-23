<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Offline comparison of DataLink and AAS-Camel-DMP

We ran two rows of the [freshness matrix](freshness.md#validation-matrix-for-a-second-processor)
and one additional control on [AAS-Camel-DMP at 67d26f8][dmp]
(1.0.0-SNAPSHOT). This Java processor uses Apache Camel and
[derives from BaSyx DataBridge][notice]. Its [model reader][model]
recognizes AIMC 2.0 and AID 1.2 independently of DataLink.

## Forwarding on AAS-Camel-DMP

* Baseline. The unchanged [example](freshness-example.json) compiled with
  three MQTT sources and three AAS sinks. Changing only `quality` from
  `Good` to `Bad` left `Reading` at 21.5 and `MeasuredAt` at
  `2026-01-01T12:00:00Z`. The final `Quality` was `Bad`.
* Ignored Extension. The processor retained `ExampleMaxSilenceSeconds`
  with value `5` on the parsed `Reading` source. We saw no writes during
  a 5.25 s pause. The next message still reached all three targets.
  This verifies ordinary forwarding with the annotation present. Silence
  at the sinks tells us nothing about internal expiry.

## Control for mixed samples

We ran the same extra control on [DataLink at c091730][dl] and
AAS-Camel-DMP. With policy off and no transformation, publish the
[first message](freshness.md#one-message-three-ordinary-values) on
`demo/sample`. Wait for 21.5, 12:00:00 UTC and Good to settle. Then
publish one message changing all three fields.

```json
{"value":22,"timestamp":"2026-01-01T12:00:01Z","quality":"Bad"}
```

Both processors ended at 22, 12:00:01 UTC and Bad. The table shows one
run per processor. Each entry is one PATCH after the second message.
Read each column from top to bottom. Times are milliseconds from the
start of each test, shown only to identify the sequence.

| Request | DataLink | AAS-Camel-DMP |
| --- | --- | --- |
| 1 | Reading 22 at 413 ms | Reading 21.5 at 413 ms |
| 2 | MeasuredAt 12:00:01 at 421 ms | MeasuredAt 12:00:01 at 415 ms |
| 3 | Quality Bad at 441 ms | Quality Good at 416 ms |
| 4 | | Reading 22 at 418 ms |
| 5 | | MeasuredAt 12:00:01 at 420 ms |
| 6 | | Quality Good at 421 ms |
| 7 | | Reading 22 at 423 ms |
| 8 | | MeasuredAt 12:00:01 at 424 ms |
| 9 | | Quality Bad at 425 ms |

In all ten runs, DataLink sent each new field once in this order. Replaying
the first PATCH over the settled values gives 22 with the **previous**
time and Good. The second updates the time. Only the third replaces Good.
In a separate run with the race detector, MeasuredAt arrived before
Reading. DataLink [dispatches one MQTT publication to field handlers][dl],
[forwards direct pairs independently][pairs] and [deduplicates pending
or unchanged values per sink][writer].

AAS-Camel-DMP explicitly wrote Good again after writing 22. In a repeat
it wrote Bad while the latest reading was still 21.5. Its [compiler][mqtt]
assigned separate subscriptions to the fields. [Fan-in][fanin] keeps the
latest value and local acceptance time per SourceId. Once all sources
have contributed, a new field can trigger evaluation alongside older fields.

The publisher never sent 22 with Good. Applying the requests one at a
time could expose that combination in both traces. Order and count can
vary.

### Implications for the proposals

* [#95](https://github.com/eclipse-basyx/basyx-datalink/issues/95).
  Where a policy explicitly binds the fields, preserve the observation
  identity before splitting the message. Test the decision before sink
  deduplication and through coalescing, pending writes and retries. With
  required quality, 22 must never inherit Good. Suppress the affected
  result and report why, even if the previous scalar remains. The control
  itself treats `Bad` as ordinary data.
* [#96](https://github.com/eclipse-basyx/basyx-datalink/issues/96).
  A ModelReference identifies the target. A sequence number only on a
  companion entry cannot prove which scalar observation it describes.
  Define evidence a reader can check across both writes, or report the
  association as unknown. Test after each PATCH, including reversed order,
  a failed second write and recovery with an unchanged scalar.

## What remains unverified

The control adds no policy coverage. On AAS-Camel-DMP the other ten rows
require proposed policy semantics. We found no equivalent
per-source silence and age checks, required payload quality or derived
quality propagation in this revision. Its [management state `STALE`][state]
can indicate a failed configuration refresh. It cannot establish the age
of a measurement. The [OPC UA event adapter][ua] filters non-Good values
and passes on the decoded value. The change-only row would also need an
OPC UA fixture, the plain-value row a scalar source and the derived row
a multi-input mapping.

These are coverage gaps. We did not simulate missing policy inside the
test or count unsupported behavior as a failed test. The tests observe
outbound requests. They do not measure storage, atomicity or the processor's
internal decisions.

## Reproduce the comparison

### DataLink

From the DataLink checkout containing this draft, use Go 1.26 or later
(we used 1.27.4). The commit below must be available locally. With the
Go modules cached, these commands run offline in a disposable directory.
If needed, populate the cache separately with `go mod download` from the
extracted tree while online.

```sh
set -eu
work=$(mktemp -d)
git archive c0917309324b22f7d613e958dcd604909a206486 | tar -xf - -C "$work"
cp docs/freshness-example.json docs/freshness_control_test.go "$work/docs/"
(
  cd "$work"
  export GOTOOLCHAIN=local GOPROXY=off
  go test -v -count=10 -run '^TestMixedSample$' ./docs
  go test -race -v -count=1 -run '^TestMixedSample$' ./docs
)
```

The [Go test](freshness_control_test.go) compiles the unchanged example,
redirects the broker address to a temporary MQTT 5 broker on loopback
and waits for all three field handlers. It runs the DataLink runner and
latest-value writer at the default limit of 50 writes per second. A
loopback HTTP recorder returns 204 for each `$value` PATCH. Expect PASS.
Compare the `PATCH` lines after the second `INPUT` in each run. Both
tests allow 350 ms for further writes after observing the expected values.

### AAS-Camel-DMP

Use a POSIX shell, Git and Maven with a JDK targeting Java 25. We used
Maven 3.10.2 and OpenJDK 27.0.1.1. From the DataLink checkout root,
prepare a disposable checkout and populate a separate Maven cache.
This step needs network access. `AidFormsTest` loads the test dependencies.

```sh
set -eu
docs="$PWD/docs"
work=$(mktemp -d)
git clone --quiet https://github.com/AAU-AASPIRE/aas-camel-dmp.git "$work/dmp"
cd "$work/dmp"
git checkout --detach 67d26f89aecb49f4680a5a35fadd1af8502724a7
tests=dmp.management/src/test
cp "$docs/freshness-example.json" "$tests/resources/"
cp "$docs/FreshnessMappingTest.java" "$tests/java/dk/aau/smartproductionlab/dmp/management/compiler/"
mvn -B -ntp -Dmaven.repo.local="$work/m2" -pl dmp.management -am \
  -Dsurefire.failIfNoSpecifiedTests=false -Dtest=AidFormsTest test
```

In the same shell and directory, run the three tests offline. Only
loopback sockets are used. The [JUnit test](FreshnessMappingTest.java)
loads the submodels into a temporary repository, compiles the mapping,
then redirects the compiled subscriptions from `broker.invalid` to a
temporary MQTT 5 broker. An HTTP recorder acknowledges each `$value`
PATCH with 204. All fixtures close when the tests finish.

```sh
mvn -B -ntp -o -Dmaven.repo.local="$work/m2" -pl dmp.management -am \
  -Dsurefire.failIfNoSpecifiedTests=false -Dtest=FreshnessMappingTest test
```

Expect three tests with zero failures, errors or skips. Read the `INPUT`
and `PATCH` lines under `CASE extension=false secondReading=22` for the
control. The assertions check the final values after each publication.
They allow different intermediate sequences. The test uses elapsed
time on the host. The simulated clock in the proposed matrix applies
to future policy tests.

[dl]: https://github.com/eclipse-basyx/basyx-datalink/blob/c0917309324b22f7d613e958dcd604909a206486/internal/endpoint/endpoint.go#L623-L659
[pairs]: https://github.com/eclipse-basyx/basyx-datalink/blob/c0917309324b22f7d613e958dcd604909a206486/internal/runtime/runtime.go#L902-L927
[writer]: https://github.com/eclipse-basyx/basyx-datalink/blob/c0917309324b22f7d613e958dcd604909a206486/internal/writer/writer.go#L181-L214
[dmp]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/README.md
[notice]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/NOTICE
[model]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.management/src/main/java/dk/aau/smartproductionlab/dmp/management/model/WireProjection.java#L58-L67
[mqtt]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.management/src/main/java/dk/aau/smartproductionlab/dmp/management/compiler/ConnectorConfigurationFactory.java#L1828-L1848
[fanin]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.core/src/main/java/dk/aau/smartproductionlab/dmp/core/configuration/route/pipeline/FanIn.java#L545-L589
[state]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.management/src/main/java/dk/aau/smartproductionlab/dmp/management/repository/MappingReconciliationService.java#L257-L272
[ua]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.camel-opcua/src/main/java/dk/aau/smartproductionlab/dmp/opcua/canonical/OpcUaSourceEventAdapter.java#L24-L33
