# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Check the sample matrix and report time to the first matching update."""

import argparse
import csv
from collections import defaultdict
from math import ceil
from statistics import median


def summarize(rows, quick=False):
    sizes = [256] if quick else [256, 16384]
    warmup, count, trials = (10, 20, 1) if quick else (50, 100, 3)
    systems = ["datalink", "camel", "nodered", "patch"]
    expected = set()
    for system in systems:
        for trial in range(1, trials + 1):
            for index, size in enumerate(sizes):
                for i in range(warmup + count):
                    phase = "warmup" if i < warmup else "measure"
                    seq = index * (warmup + count) + i
                    expected.add((system, trial, size, phase, seq))
    samples = defaultdict(list)
    by_trial = defaultdict(list)
    previous = {}
    for row in rows:
        key = (row["system"], int(row["trial"]), int(row["bytes"]), row["phase"], int(row["seq"]))
        if key not in expected:
            raise ValueError(f"Unexpected or duplicate sample {key}")
        expected.remove(key)
        elapsed = int(row["elapsed_ns"])
        system_trial = key[:2]
        if system_trial in previous:
            prev_size, prev_time = previous[system_trial]
            if elapsed <= prev_time or (key[2] != prev_size and elapsed - prev_time < 1_000_000_000):
                raise ValueError(f"Invalid send interval at {key}")
        previous[system_trial] = key[2], elapsed
        events = int(row["events"])
        latency = int(row["latency_ns"]) if row["latency_ns"] else None
        if events < 0 or bool(events) != (latency is not None) or (latency is not None and latency <= 0):
            raise ValueError(f"Inconsistent event count or latency for {key}")
        if row["phase"] == "measure":
            samples[key[0], key[2]].append((events, latency, int(row["late_ns"])))
            if latency is not None:
                by_trial[key[:3]].append(latency / 1e6)
    if expected:
        raise ValueError(f"Missing {len(expected)} samples")
    for size in sizes:
        for system in systems:
            group = samples[system, size]
            times = sorted(ns / 1e6 for _, ns, _ in group if ns is not None)
            if not times:
                raise ValueError(f"No matching updates for {system} at {size} bytes")
            medians = []
            for trial in range(1, trials + 1):
                matched = by_trial[system, trial, size]
                medians.append(f"{median(matched):.2f}" if matched else "-")
            yield [system, size, len(group), len(times), sum(max(n - 1, 0) for n, _, _ in group),
                   f"{median(times):.2f}", f"{times[ceil(0.95 * len(times)) - 1]:.2f}",
                   f"{max(late for _, _, late in group) / 1e6:.2f}", ",".join(medians)]


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("samples", type=argparse.FileType("r"))
    parser.add_argument("--quick", action="store_true")
    args = parser.parse_args()
    print("system bytes sent matched extra_events median_ms p95_ms max_late_ms trial_medians_ms")
    for result in summarize(csv.DictReader(args.samples), args.quick):
        print(*result)
