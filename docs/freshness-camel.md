<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors

SPDX-License-Identifier: MIT
-->

# Offline comparison with AAS-Camel-DMP

We ran two rows of the [freshness matrix](freshness.md#validation-matrix-for-a-second-processor)
and one additional control on [AAS-Camel-DMP at 67d26f8][dmp]
(1.0.0-SNAPSHOT). This Java processor uses Apache Camel and
[derives from BaSyx DataBridge][notice]. Its [model reader][model]
recognizes AIMC 2.0 and AID 1.2 independently of DataLink.

## What reached the three targets

* Baseline. The unchanged [example](freshness-example.json) compiled with
  three MQTT sources and three AAS sinks. Changing only `quality` from
  `Good` to `Bad` left `Reading` at 21.5 and `MeasuredAt` at
  `2026-01-01T12:00:00Z`. The final `Quality` was `Bad`.
* Ignored Extension. The processor retained `ExampleMaxSilenceSeconds`
  with value `5` on the parsed `Reading` source. We saw no writes during
  a 5.25 s pause. The next message still reached all three targets.
  This verifies ordinary forwarding with the annotation present. Silence
  at the sinks tells us nothing about internal expiry.

### Control for mixed samples

With policy off, send the initial message, then change all three fields
in one MQTT message.

```json
{"value":22,"timestamp":"2026-01-01T12:00:01Z","quality":"Bad"}
```

In one run the recorder saw nine Property PATCH requests after that second
message. Here are the three successive groups of writes in arrival order.
Times are milliseconds since the test started.

| Reading | MeasuredAt (UTC) | Quality |
| --- | --- | --- |
| 21.5 at 413 ms | 12:00:01 at 415 ms | Good at 416 ms |
| 22 at 418 ms | 12:00:01 at 420 ms | Good at 421 ms |
| 22 at 423 ms | 12:00:01 at 424 ms | Bad at 425 ms |

The publisher never sent 22 with Good quality. A repeat run wrote Bad
while the reading was still 21.5. Both runs ended with the expected values.
Each cell represents a separate request. The order and count can vary.

The [compiler][mqtt] assigned separate subscriptions to the fields.
[Fan-in][fanin] keeps the latest value and local acceptance time per
SourceId. Once all sources have contributed, a new field can trigger
evaluation alongside older fields. For [#95](https://github.com/eclipse-basyx/basyx-datalink/issues/95),
check how a processor keeps one message together before splitting it.
For [#96](https://github.com/eclipse-basyx/basyx-datalink/issues/96), check
how a reader detects a partial update. Comparing final values misses both risks.

## What remains unverified

The other ten rows require proposed policy semantics. We found no equivalent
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

[dmp]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/README.md
[notice]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/NOTICE
[model]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.management/src/main/java/dk/aau/smartproductionlab/dmp/management/model/WireProjection.java#L58-L67
[mqtt]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.management/src/main/java/dk/aau/smartproductionlab/dmp/management/compiler/ConnectorConfigurationFactory.java#L1828-L1848
[fanin]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.core/src/main/java/dk/aau/smartproductionlab/dmp/core/configuration/route/pipeline/FanIn.java#L545-L589
[state]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.management/src/main/java/dk/aau/smartproductionlab/dmp/management/repository/MappingReconciliationService.java#L257-L272
[ua]: https://github.com/AAU-AASPIRE/aas-camel-dmp/blob/67d26f89aecb49f4680a5a35fadd1af8502724a7/dmp.camel-opcua/src/main/java/dk/aau/smartproductionlab/dmp/opcua/canonical/OpcUaSourceEventAdapter.java#L24-L33
