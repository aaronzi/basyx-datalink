<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Reproduce the full comparison

The [comparison](../comparison.md) covers 7b8d564, 685cdc7, d6f6de6
and 7eb6d8b. Each build ran in a separate clean checkout.
Each run directory records the full SHA and image ID in `run.json`.
Both delivery modes use the [Go suite at 0c7509e](https://github.com/eclipse-basyx/basyx-datalink/tree/0c7509e9b6c396a5b7ff89d65ab33e7f60bfe1fd/benchmarks)
with the same driver, observer, payloads, input checks and resource limits.
The extra controller checks record the running container image and write
limit for each DataLink start in `containers.jsonl`. A mismatch stops the
run. The baseline image remains pinned in the original fixture.

Run on a quiet Docker host with the prerequisites in the benchmark guide.
Start at the repository root with the benchmark and tested commits available. The commands
use temporary directories and build DataLink once. The recorded
runs used a clean checkout at the specified SHA. The commands export
the same committed source. Use a separate export
for each mode. Keep the output path printed by each invocation.

```sh
set -eu
evidence=$PWD/benchmarks/results/fixture
sha=7eb6d8b6ef8fca2198d75c2a6d68529465b34f59 # or another tested commit
fixture=0c7509e9b6c396a5b7ff89d65ab33e7f60bfe1fd
src=$(mktemp -d)
git archive "$sha" | tar -xf - -C "$src"
export CANDIDATE_IMAGE="datalink-comparison:$sha"
docker build --label "org.opencontainers.image.revision=$sha" -t "$CANDIDATE_IMAGE" "$src"
export CANDIDATE_ID=$(docker image inspect "$CANDIDATE_IMAGE" --format '{{.Id}}')
for mode in latest queued; do
    work=$(mktemp -d)
    git archive "$fixture" benchmarks go.mod go.sum internal/modbussim | tar -xf - -C "$work"
    (
        cd "$work"
        git apply --unidiff-zero "$evidence/candidate.patch"
        if [ "$mode" = queued ]; then
            git apply --unidiff-zero "$evidence/queued.patch"
        fi
        cd benchmarks
        cp datalink.yaml original.yaml
        cp "$evidence/candidate.yaml" .
        ./run.sh full
    )
done
```

The first patch checks the image and records the configuration. The
second enables ordered queues and skips the non-DataLink controls
already measured in the first run. Each mode retains the fixture's
labels. `datalink` sets 50 writes/s and `tuned` sets 10,000/s. MQTT
uses both limits. Device profiles use 50/s. Queue capacity is 4,096 for
a single MQTT mapping and eight per mapping for the other profiles.

Each directory contains the raw CSV files, Docker host and image
information, distinct mapper configurations and the generated summary.
The manifest groups byte-identical configuration files. To regenerate
a summary, run the fixture's `report.py` with that mode's directory
as its argument. The [baseline file guide](https://github.com/eclipse-basyx/basyx-datalink/tree/0c7509e9b6c396a5b7ff89d65ab33e7f60bfe1fd/benchmarks/results/0.3.0)
describes the columns and changes to grace and drain checks.
