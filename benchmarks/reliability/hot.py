# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""One Property, a 1 ms period and an independent MQTT reference subscriber."""

import json
import sys
import time
from bisect import bisect_right
from concurrent.futures import ThreadPoolExecutor
from math import ceil
from statistics import mean
from threading import Event
from time import time_ns as now

NS = 10**9
PERIOD = NS // 1000
COUNT = 60_000
CAPACITY = 4096
COUNTERS = (
    "source_replaced_total",
    "sink_replaced_total",
    "sink_unchanged_total",
    "writes_delayed_total",
    "queue_overflows_total",
    "writes_failed",
    "writes_refused",
)


def metrics():
    import requests

    response = requests.get("http://datalink:9090/metrics", timeout=5)
    response.raise_for_status()
    return {"at": now(), **parse_metrics(response.text)}


def parse_metrics(text):
    # Labelled counters appear only after the first failure of each kind.
    fields = {"writes_failed": 0, "writes_refused": 0}
    for line in text.splitlines():
        if line.startswith("datalink_writes_total{"):
            for result in ("failed", "refused"):
                if f'result="{result}"' in line:
                    fields["writes_" + result] += float(line.split()[1])
        elif line.startswith("datalink_") and "{" not in line:
            key, value = line.split()
            fields[key.removeprefix("datalink_")] = float(value)
    keys = (
        *COUNTERS,
        "queue_pending",
        "queue_oldest_seconds",
        "writes_pending",
        "writes_oldest_seconds",
    )
    return {k: fields[k] for k in keys}


def match(write, target, values):
    if write["Method"] != "PATCH" or write["Path"] != target:
        return -1
    return values.get(write["Value"], -1)


def drive(mode):
    import model
    from benchmark import Load
    from shared.client import base, collect, emit, http, path, pause, stored
    from tools.loadgen import message

    mapper = mode in ("latest", "queued")
    load = Load("patch" if mode == "serial" else mode, 1)
    if mode == "nodered":
        from shared.flows import deploy

        deploy(["mqtt"], 1)
    load.warm()
    topic, target = model.topic(0), path(model.name(0))
    pub = load.pub
    if pub:
        pub.seen.clear()
    if collect():
        raise RuntimeError("unexpected responses after warm-up")
    sent, arrivals, values = [], [], {}
    requests, previous, errors = [], [], 0

    def retire(batch):
        nonlocal errors
        for payload, info in batch:
            arrivals.append(pub.seen.pop((topic, payload), 0))
            errors += not info.is_published()

    stop = Event()

    def sample():
        while not stop.wait(0.5):
            emit("metrics", **metrics())

    if mapper:
        emit("metrics", **metrics())
    with ThreadPoolExecutor(1) as pool:
        sampler = pool.submit(sample) if mapper else None
        try:
            start = now() + NS // 5
            end = start + 60 * NS
            for seq in range(COUNT):
                deadline = start + seq * PERIOD
                if deadline > now():
                    pause(deadline)
                at = now()
                payload = message(seq, at, 256, b"x" * 256)
                last = json.loads(payload)["value"]
                values[last] = seq
                if pub:
                    try:
                        requests.append((payload, pub.send(topic, payload)))
                    except RuntimeError as err:
                        emit("input_error", sent=seq, scheduled=COUNT, error=str(err))
                        raise
                else:
                    at, ok = load.patch((target, last))
                    requests.append(ok)
                sent.append(at)
                if pub and len(requests) == 1000:
                    retire(previous)
                    previous, requests = requests, []
            pause(end + NS)
        finally:
            stop.set()
            if sampler:
                sampler.result()
    if pub:
        retire(previous)
        retire(requests)
        lost = pub.lost.is_set()
        pub.close()
    else:
        arrivals = []
        errors = requests.count(False)
        lost = False
    emit("inputs", start=start, sent=sent, arrivals=arrivals, errors=errors, lost=lost)
    # Keep observer order. Match both the exact value and the target.
    for _ in range(121):
        # shared.client.collect normalizes whole-Property PUTs for RWTH.
        response = http.post(base + "/collect", timeout=30)
        response.raise_for_status()
        batch = response.json() or []
        observed = [[match(w, target, values), w["At"], w["Status"]] for w in batch]
        emit(
            "responses",
            writes=observed,
            peak_in_flight=max((w["InFlight"] for w in batch), default=0),
        )
        state = metrics() if mapper else {}
        if mapper:
            emit("metrics", **state)
        if not batch and not (
            state.get("queue_pending") or state.get("writes_pending")
        ):
            break
        time.sleep(1)
    else:
        raise TimeoutError("writer did not drain")
    emit("final", correct=stored(model.name(0)) == last)


def percentile(values, fraction):
    if not values:
        return None
    return sorted(values)[ceil(len(values) * fraction) - 1]


def summarize(rows, samples, restarts, mode):
    inp = next(row for row in rows if row["kind"] == "inputs")
    sent, arrivals, start = inp["sent"], inp["arrivals"], inp["start"]
    end = start + 60 * NS
    assert len(sent) == COUNT
    lag = [at - start - i * PERIOD for i, at in enumerate(sent)]
    reference = [t - s for t, s in zip(arrivals, sent) if t]
    checks = {
        "lag_max_ns": max(lag),
        "lag99_ns": percentile(lag, 0.99),
        "reference99_ns": percentile(reference, 0.99) or 0,
        "reference_late_ns": max(0, max(arrivals, default=0) - end),
        "gaps": COUNT - len(reference) if mode != "serial" else 0,
        "errors": inp["errors"],
        "disconnected": inp["lost"],
    }
    valid = not (
        checks["errors"]
        or checks["disconnected"]
        or checks["gaps"]
        or checks["lag_max_ns"] > 50_000_000
        or checks["lag99_ns"] > 20_000_000
        or checks["reference99_ns"] > 20_000_000
        or checks["reference_late_ns"] > 50_000_000
    )
    first = {}
    failed = repeats = foreign = inversions = 0
    previous = -1
    for row in rows:
        if row["kind"] != "responses":
            continue
        for seq, at, status in row["writes"]:
            if not 200 <= status < 300:
                failed += 1
            elif seq < 0:
                foreign += 1
            elif seq in first:
                repeats += 1
            else:
                first[seq] = at
                inversions += seq < previous
                previous = seq
    times = sorted(first.values())
    latency = [t - sent[i] for i, t in first.items()]
    if min(latency, default=0) < 0:
        raise ValueError("observer precedes dispatch")
    ontime = bisect_right(times, end)
    grace = bisect_right(times, end + NS)
    # Reconstruct the exact backlog from the two streams, including bursts
    # between sample boundaries. A confirmation at the deadline counts.
    backlog = [
        bisect_right(sent, t) - bisect_right(times, t)
        for t in range(start + NS, end + 1, NS)
    ]
    peak = max(i + 1 - bisect_right(times, t) for i, t in enumerate(sent))
    early, late = mean(backlog[:10]), mean(backlog[-10:])
    state = [r for r in rows if r["kind"] == "metrics"]
    delta = {k: state[-1][k] - state[0][k] for k in COUNTERS} if state else {}
    depth = max((r["queue_pending"] for r in state), default=0)
    final = next(r["correct"] for r in rows if r["kind"] == "final")
    data = [s for s in samples if start <= s["at"] < end]
    cpu = (data[-1]["cpu"] - data[0]["cpu"]) / (data[-1]["at"] - data[0]["at"])
    percentiles = {str(p): percentile(latency, p / 100) for p in (50, 95, 99)}
    criteria = [
        ("driver", valid),
        ("restart", restarts == 0),
        ("foreign", not foreign),
        ("failed request", not failed),
        (
            "writer failure",
            not (delta.get("writes_failed") or delta.get("writes_refused")),
        ),
        ("duplicate", not repeats),
        ("order", not inversions),
        (
            "replacement",
            not (
                delta.get("source_replaced_total") or delta.get("sink_replaced_total")
            ),
        ),
        ("queue bound", depth <= CAPACITY),
        ("overflow", not delta.get("queue_overflows_total")),
        ("delivery", grace == COUNT),
        ("final value", final),
        ("backlog growth", late <= early + 10),
    ]
    if mode == "queued" and latency:
        criteria.extend(
            [
                ("p95 latency", percentiles["95"] < 50_000_000),
                ("p99 latency", percentiles["99"] < 100_000_000),
            ]
        )
    unmet = next((k for k, ok in criteria if not ok), None)
    return {
        "case": "hot",
        "mode": mode,
        "result": "inconclusive" if not valid else "fail" if unmet else "pass",
        "first_unmet": unmet,
        "valid": valid,
        "input": checks,
        "restarts": restarts,
        "sent": len(sent),
        "at_end": ontime,
        "in_grace": grace - ontime,
        "after_grace": len(first) - grace,
        "missing": COUNT - len(first),
        "repeated": repeats,
        "failed": failed,
        "foreign": foreign,
        "inversions": inversions,
        "peak_in_flight": max(
            (r["peak_in_flight"] for r in rows if "peak_in_flight" in r), default=None
        ),
        "final": final,
        "latency_ns": percentiles,
        "backlog": backlog,
        "first_mean": early,
        "last_mean": late,
        "peak": peak,
        "drain_ns": max(0, times[-1] - end) if len(first) == COUNT else None,
        "oldest_s": max(
            (max(r["queue_oldest_seconds"], r["writes_oldest_seconds"]) for r in state),
            default=None,
        ),
        "counters": delta,
        "peak_queue": depth if state else None,
        "cpu_cores": cpu,
        "mean_bytes": mean(s["working"] for s in data),
        "peak_bytes": max(s["working"] for s in data),
    }


if __name__ == "__main__":
    drive(sys.argv[1])
