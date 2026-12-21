# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Render Markdown tables from the raw CSV files with the Python standard library."""

import csv
import json
import sys
from collections import defaultdict
from pathlib import Path
from statistics import mean, median

from shared.observe import NS, percentile


def read(folder, name):
    def parse(v):
        if v in ("True", "False"):
            return v == "True"
        if v and v.lstrip("-").isdigit():
            return int(v)
        return v

    with (folder / (name + ".csv")).open() as f:
        return [{k: parse(v) for k, v in row.items()} for row in csv.DictReader(f)]


def group(rows, *fields):
    result = defaultdict(list)
    for row in rows:
        result[tuple(row[k] for k in fields)].append(row)
    return result


def line(*cells):
    print("| " + " | ".join("—" if c is None else str(c) for c in cells) + " |")


def table(title, *columns):
    print(f"\n## {title}\n")
    line(*columns)
    line(*(["---"] * len(columns)))


def latency(rows):
    matches = [(r["ack"] - r["start"]) / 1e6 for r in rows if r["ack"]]
    if not matches:
        return 0, None, None
    if min(matches) < 0:
        raise ValueError("observer and sender clocks disagree")
    return len(matches), f"{median(matches):.2f}", f"{percentile(matches, 0.95):.2f}"


def throughput(r):
    return (r["success"] - r["late"]) * NS / (r["end"] - r["start"])


def limits(rows):
    valid = [r for r in rows if r["valid"]]
    rates = group(valid, "rate")

    def highest(ok):
        return max(
            (rate for (rate,), trials in rates.items() if all(ok(r) for r in trials)),
            default=None,
        )

    def complete(r):
        return r["success"] == r["sent"]

    def stable(r):
        return (
            r["success"] * 1000 >= r["sent"] * 999
            and r["end_pending"] <= r["mid_pending"]
        )

    first = min((r["rate"] for r in valid if not complete(r)), default=None)
    peak = max(map(throughput, valid), default=None)
    return highest(complete), highest(stable), first, peak


def usage(samples, window):
    left, right = window["start"], window["end"]
    data = [s for s in samples if left <= s["at"] <= right]
    if len(data) < 2:
        raise ValueError(f"Missing resource samples for {window}")
    intervals = [
        (b["cpu"] - a["cpu"], b["at"] - a["at"])
        for a, b in zip(data, data[1:])  # noqa: RUF007 (support Python 3.9)
    ]
    if any(t <= 0 or c < 0 for c, t in intervals):
        raise ValueError("Non-monotonic Docker counters")

    def at(t):
        # Linear interpolation keeps the first and last partial intervals,
        # important for a 1 Hz workload with only four writes.
        for a, b in zip(samples, samples[1:]):  # noqa: RUF007 (support Python 3.9)
            if a["at"] <= t <= b["at"]:
                fraction = (t - a["at"]) / (b["at"] - a["at"])
                return a["cpu"] + fraction * (b["cpu"] - a["cpu"])
        raise ValueError(f"No Docker counters bracketing {t}")

    cpu = (at(right) - at(left)) / (right - left)
    p95 = percentile([c / t for c, t in intervals], 0.95)
    mem = [s["working"] / 2**20 for s in data]
    ok = window.get("success", 0) - window.get("late", 0)
    cost = cpu * (right - left) / ok / 1e6 if ok else None
    return mean(mem), max(mem), 100 * cpu, 100 * p95, cost


def fmt(x):
    return None if x is None else f"{x:.2f}"


def report(folder):
    points = read(folder, "points")
    samples = read(folder, "samples")
    counters = group(read(folder, "resources"), "system", "mappings")
    print("""<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->
""")
    metadata = folder / "run.json"
    if metadata.exists():
        version = json.loads(metadata.read_text())["version"]
        print(f"# DataLink {version} on BaSyx Go\n")
        print(
            "See the [baseline notes](README.md), [pinned inputs and host](run.json) and [method](../../README.md).\n"
        )
    else:
        print("# BaSyx Go benchmark results\n")
    print(
        "A dash means no qualifying observation. The patch rows measure the repository container."
    )
    if (folder / "unavailable.csv").exists():
        table(
            "Startup checks that did not complete",
            "Path",
            "Mappings",
            "Canary index",
            "Attempts",
        )
        for r in read(folder, "unavailable"):
            line(r["system"], r["mappings"], r["mapping"], r["attempts"])
    table(
        "Latency in milliseconds",
        "Path",
        "Protocol",
        "MQTT bytes",
        "Matched",
        "Median",
        "p95",
        "Trial medians",
    )
    for (s, p, b), rows in group(samples, "system", "protocol", "bytes").items():
        n, m, t = latency(rows)
        medians = [latency(trial)[1] or "—" for trial in group(rows, "trial").values()]
        line(s, p, b or None, f"{n}/{len(rows)}", m, t, ", ".join(medians))
    table(
        "One hot mapping in updates per second",
        "Path",
        "100% in any valid trial",
        "100% in all valid trials",
        "≥99.9% and flat or falling pending count",
        "First gap",
        "Peak confirmed/s",
        "Input-limited trials",
    )
    hot = [r for r in points if r["work"] == "hot"]
    for (s,), rows in group(hot, "system").items():
        all_ok, stable, first, peak = limits(rows)
        best = max(
            (r["rate"] for r in rows if r["valid"] and r["success"] == r["sent"]),
            default=None,
        )
        line(
            s, best, all_ok, stable, first, fmt(peak), sum(not r["valid"] for r in rows)
        )
    if (folder / "drain.csv").exists():
        table(
            "Late arrivals after the observation window",
            "Path",
            "Mappings",
            "Work",
            "Rate",
            "Trial",
            "Extra distinct",
            "Still missing",
            "HTTP errors through drain",
        )
        for r in read(folder, "drain"):
            line(
                r["system"],
                r["mappings"],
                r["work"],
                r["rate"],
                r["trial"],
                r["extra"],
                r["missing"],
                r["total_errors"],
            )
    if (folder / "devices.csv").exists():
        table(
            "Device writes including repeated polls",
            "Path",
            "Protocol",
            "Distinct",
            "Duplicate writes",
            "Other values",
            "HTTP errors",
            "Final checks passed",
        )
        for (s, p), trials in group(
            read(folder, "devices"), "system", "protocol"
        ).items():
            line(
                s,
                p,
                *[
                    sum(r[k] for r in trials)
                    for k in ("success", "duplicates", "foreign", "errors")
                ],
                all(r["final"] for r in trials),
            )

    table(
        "Warm idle resources",
        "Container path",
        "Mappings",
        "Mean MiB",
        "Peak MiB",
        "Mean CPU %",
        "p95 CPU %",
    )
    memory = {}
    for r in read(folder, "idle"):
        key = r["system"], r["mappings"]
        data = usage(counters[key], r)
        memory[key] = data[0]
        line(*key, *map(fmt, data[:4]))
    table(
        "Memory growth from the smallest to largest configuration",
        "Container path",
        "Mappings",
        "Warm idle MiB per 1,000 added mappings",
        "Loaded MiB per 1,000 added mappings",
    )
    scale = group([r for r in points if r["work"] == "scale"], "system", "mappings")
    for (s,) in group(points, "system"):
        sizes = sorted(n for system, n in memory if s == system)
        if len(sizes) > 1:
            lo, hi = sizes[0], sizes[-1]

            def loaded(n, s=s):
                return mean(usage(counters[s, n], row)[0] for row in scale[s, n])

            factor = 1000 / (hi - lo)
            line(
                s,
                f"{lo}–{hi}",
                fmt((memory[s, hi] - memory[s, lo]) * factor),
                fmt((loaded(hi) - loaded(lo)) * factor),
            )
    for work, title in [
        ("scale", "One update per second per mapping"),
        ("hot", "One hot mapping"),
        ("latency", "MQTT at ten updates per second"),
    ]:
        table(
            title,
            "Path",
            "Mappings",
            "Bytes",
            "Rate",
            "Trial",
            "Input OK",
            "Final GET matches",
            "Distinct",
            "Late",
            "Mid → end pending",
            "Confirmed/s",
            "Mean MiB",
            "Peak MiB",
            "Mean CPU %",
            "p95 CPU %",
            "CPU ms/write",
        )
        for r in points:
            if r["work"] == work:
                key = r["system"], r["mappings"]
                line(
                    *key,
                    r["bytes"],
                    r["rate"],
                    r["trial"],
                    r["valid"],
                    r["final"],
                    f"{r['success']}/{r['sent']}",
                    r["late"],
                    f"{r['mid_pending']} → {r['end_pending']}",
                    fmt(throughput(r)),
                    *map(fmt, usage(counters[key], r)),
                )


if __name__ == "__main__":
    report(
        Path(
            sys.argv[1]
            if len(sys.argv) > 1
            else Path(__file__).parent / "results" / "0.3.0"
        )
    )
