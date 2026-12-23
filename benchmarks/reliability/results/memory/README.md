<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# Memory over eight hours

On 22 and 23 December 2026 the memory of DataLink stayed flat for eight
hours at 1,000 updates per second, both undisturbed and with outages,
mapping changes and Lua transformations. The growth in the earlier
[hour-long runs](../../../results/comparison.md#sustained-load-and-recovery)
came from transparent huge pages, not from a leak.

[#81](https://github.com/eclipse-basyx/basyx-datalink/issues/81) asks for
at least 24 hours. These runs lasted eight, one night on the machine we had.
To cover more re-reads and restarts in that time, the run with faults read
the mappings again every 3 minutes instead of every 10. That gives about 160
re-reads, against 144 in a day with the default. A slower growth than the
runs can show, such as one that depends on time alone, is not excluded.

## Cause

Go returns unused memory to Linux in small pages. With transparent huge
pages set to `always`, Linux later joins pages to huge ones and backs the
returned memory again. The container's memory grows, while Go neither uses
nor counts that memory. Docker Desktop's Linux VM has this setting, and
some Linux distributions have it too.

Each re-read of the mappings (`events.resync`) needs memory for a short
time and returns it, which is why the memory peaked every ten minutes.

Four runs of 24 minutes each show the effect. The table compares the median
of minutes 3 to 8 with that of the last 5 minutes, in MiB. The live heap is
half of `go_memstats_next_gc_bytes`, since the collector runs when the heap
has doubled. That is a few MiB too high, because Go counts the stacks of the
goroutines too. It is good enough to see growth.

| Huge pages | Re-reads | Container | Live heap | Samples |
| --- | --- | ---: | ---: | --- |
| on | every 10 s | 167 → 308 | 32.7 → 34.0 | [csv](huge-pages-reread-10s.csv) |
| on | none | 100 → 160 | 23.8 → 23.8 | [csv](huge-pages-no-reread.csv) |
| off | every 10 s | 152 → 165 | 33.0 → 32.7 | [csv](no-huge-pages-reread-10s.csv) |
| off | none | 88 → 90 | 22.9 → 23.9 | [csv](no-huge-pages-no-reread.csv) |

The runs with huge pages have heap profiles from minutes 1, 12 and 24. In
the run without re-reads the heap in use was 18, 17 and 19 MiB. In the run
with a re-read every 10 seconds it was 46, 29 and 29 MiB. The first of those
came during a re-read. View them with
`go tool pprof -sample_index=inuse_space -top <file>`.

There is one run per row. Two stacks ran at a time. The runs with huge
pages used 0.4.0 with an added profiling endpoint, those without used the
released 0.4.0 image with `GODEBUG=disablethp=1`. That setting is now part
of DataLink's image.

## Eight hours

`run.sh soak steady 28800` and `run.sh soak faults 28800` ran side by side
on an arm64 Docker Desktop host. See [how they work](../../README.md#memory-over-hours).
Memory is in MiB. The container's memory is the median and the highest of
the samples, which were 10 seconds apart, so shorter peaks can be missing.
In the run with faults it includes the Lua workers.

| Hours | Steady: container | Peak | Live heap | Faults: container | Peak | Live heap | Workers |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 0 to 0.5 | 111 | 203 | 30.3 | 266 | 454 | 93.3 | 50 |
| 0.5 to 2 | 118 | 238 | 30.5 | 290 | 446 | 94.4 | 52 |
| 2 to 4 | 118 | 233 | 30.4 | 294 | 464 | 94.4 | 56 |
| 4 to 6 | 118 | 232 | 30.4 | 294 | 466 | 94.1 | 56 |
| 6 to 8 | 120 | 237 | 30.4 | 294 | 470 | 94.2 | 54 |

We set the pass mark before the runs: in the last two hours the live heap
and the goroutines are at most 5% above hours 2 to 4, DataLink does not
restart, and all 1,000 final values are correct. Both runs passed.

| | [Steady](steady/summary.json) | [Faults](faults/summary.json) |
| --- | ---: | ---: |
| Goroutines | 2,018 to 2,023 | 2,017 to 2,026 |
| Restarts of DataLink | 0 | 0 |
| Correct final values | 1,000 | 1,000 |
| Updates scheduled | 28,800,000 | 28,800,000 |
| Not sent, broker offline | 0 | 714,760 |
| Writes confirmed | 27,789,570 | 26,086,630 |
| Writes refused, then retried | 0 | 107,547 |
| Outages of the broker / repository | 0 / 0 | 23 / 23 |
| CPU cores | 0.20 | 0.34 |

The mappings had no queues, so a newer value replaces one that still waits.
The confirmed writes are no measure of throughput, since both stacks shared
the machine. In the run with faults, 6 of the test's own mapping changes
failed because the repository was offline.

The version tested kept compiled transformations in the main process,
about 35 kB per one-line script, for both running and rediscovered plans.
The [later comparison](../../../../docs/design.md#lua-memory-with-1000-mappings)
measured the effect of dropping those prototypes before DataLink began
tracking input dependencies for each output.

## Not covered

* The CPU cost of running without huge pages was not measured. The steady
  run used 0.20 cores, the earlier hour-long runs about 0.16. Those had the
  machine to themselves and an older build, so the runs do not show why.
* No run of eight hours used huge pages.
* The runs of eight hours have no heap profiles, since DataLink's image has
  no profiling endpoint.
* The sources were MQTT and the sinks AAS Properties.
* An amd64 host and Kubernetes were not tested.

## Files

`versions.txt` has the commit, the dependencies and the ID of the DataLink
image, which `running.txt` repeats for the running container. The commit
aa2ca19 is part of the pull request that added these results. `metrics.csv`,
`resources.csv` and `workers.csv` hold the raw samples with times in Unix
nanoseconds and memory in bytes. `heap-*.pb.gz` are the heap profiles of the
short runs. `outages.txt` lists the outages, and
`events.jsonl` the start, the failed changes and the end. DataLink's log is
left out because of its size.
