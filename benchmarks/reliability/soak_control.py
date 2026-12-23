# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Memory over hours, with or without outages, in the project of run.sh."""

import json
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from statistics import median

NS = 10**9
COUNT = 1000
GROWTH = 1.05
OUTAGE = 30


def summarize(rows, samples, workers, restarts):
    """Compare the second quarter, after the warm-up, with the last."""
    start = next(r["at"] for r in rows if r["kind"] == "start")
    end = next((r for r in rows if r["kind"] == "end"), None)
    if end is None:
        return {"result": "fail", "first_unmet": "driver process"}
    quarter = (end["at"] - start) // 4
    metrics = [r for r in rows if r["kind"] == "metrics"]

    def middle(data, key, begin):
        return median(s[key] for s in data if begin <= s["at"] < begin + quarter)

    windows = []
    for begin in (start + quarter, end["at"] - quarter):
        windows.append(
            {
                "start": begin,
                # The collector runs when the heap is twice the live heap.
                "live_heap": middle(metrics, "go_memstats_next_gc_bytes", begin) / 2,
                "goroutines": middle(metrics, "go_goroutines", begin),
                "resident": middle(metrics, "process_resident_memory_bytes", begin),
                "working": middle(samples, "working", begin),
                "workers": middle(workers, "count", begin),
                "workers_resident": middle(workers, "resident", begin),
            }
        )
    grown = [k for k in windows[0] if windows[1][k] > windows[0][k] * GROWTH]
    checks = [
        ("restarts", restarts == 0),
        ("final values", end["correct"] == COUNT),
        ("live heap", "live_heap" not in grown),
        ("goroutines", "goroutines" not in grown),
    ]
    first = next((name for name, ok in checks if not ok), None)
    return {
        "result": "fail" if first else "pass",
        "first_unmet": first,
        "windows": windows,
        "investigate": [k for k in grown if k != "start"],
        "peak_working": max(s["working"] for s in samples),
        "restarts": restarts,
        "failed_requests": sum(r["kind"] == "failed" for r in rows),
        "end": end,
    }


def lua_workers(container):
    lines = subprocess.check_output(
        ["docker", "top", container, "-eo", "pid,rss,args"], text=True
    ).splitlines()
    resident = [int(x.split()[1]) * 1024 for x in lines if "lua-worker" in x]
    return {"at": time.time_ns(), "count": len(resident), "resident": sum(resident)}


def outages(seconds):
    """Stop the broker and the repository in turn, every ten minutes.

    A short trial has two outages. The last part of a run has none."""
    services = ("mosquitto", "repository")
    every = min(600, seconds // 4)
    return [
        (at, services[at // every % 2]) for at in range(every, seconds - every, every)
    ]


def main(out, mode, seconds):
    from run import compose, monitor

    (out / "datalink.yaml").write_text(Path("datalink.yaml").read_text())
    compose("up", "-d", "aas-env")
    compose("run", "--rm", "-T", "driver", "setup", "mqtt", str(COUNT))
    driver = ["run", "--rm", "-T", "--entrypoint", "python", "driver", "/bench/soak.py"]
    if mode == "faults":
        compose(*driver, "prepare")
    compose("up", "-d", "datalink")
    container = compose("ps", "-q", "datalink")
    image = json.loads(subprocess.check_output(["docker", "inspect", container]))[0]
    (out / "running.txt").write_text(f"datalink {image['Image']}\n")
    rows, samples, workers = [], [], []
    stop = threading.Event()

    def keep(row):
        # The monitor gives about five samples a second. Ten seconds do here.
        if not samples or row["at"] - samples[-1]["at"] >= 10 * NS:
            samples.append(row)
            with (out / "resources.jsonl").open("a") as f:
                print(json.dumps(row), file=f)

    def watch():
        while not stop.wait(30):
            workers.append(lua_workers(container))
            with (out / "workers.jsonl").open("a") as f:
                print(json.dumps(workers[-1]), file=f)

    def interrupt(begin):
        for at, name in outages(seconds):
            if stop.wait(max(0, begin + at - time.time())):
                return
            service = compose("ps", "-q", name)
            subprocess.check_call(
                ["docker", "stop", service], stdout=subprocess.DEVNULL
            )
            time.sleep(OUTAGE)
            subprocess.check_call(
                ["docker", "start", service], stdout=subprocess.DEVNULL
            )
            with (out / "outages.txt").open("a") as f:
                print(int(begin + at), name, file=f)

    with ThreadPoolExecutor(3) as pool:
        tasks = [pool.submit(monitor, container, stop, keep), pool.submit(watch)]
        try:
            with (
                subprocess.Popen(
                    ["docker", "compose", *driver, mode, str(seconds)],
                    stdout=subprocess.PIPE,
                    text=True,
                ) as proc,
                (out / "events.jsonl").open("w") as log,
            ):
                for line in proc.stdout:
                    rows.append(json.loads(line))
                    print(line.strip(), file=log, flush=True)
                    if rows[-1]["kind"] == "start" and mode == "faults":
                        tasks.append(pool.submit(interrupt, rows[-1]["at"] / NS))
                    if any(t.done() and t.exception() for t in tasks):
                        # Do not load a dead DataLink for hours. run.sh removes
                        # the driver's container.
                        proc.kill()
                        break
        finally:
            stop.set()
            # First of all, since run.sh removes the container.
            logs = subprocess.run(
                ["docker", "logs", container],
                check=False,
                capture_output=True,
                text=True,
            )
            (out / "datalink.log").write_text(logs.stderr)
        state = json.loads(subprocess.check_output(["docker", "inspect", container]))[0]
        # Compose does not restart DataLink, so a crash is no restart.
        if not state["State"]["Running"]:
            code, oom = state["State"]["ExitCode"], state["State"]["OOMKilled"]
            raise RuntimeError(f"DataLink stopped: exit code {code}, OOM {oom}")
        for task in tasks:
            task.result()
    restarts = state["RestartCount"]
    result = {"mode": mode, "seconds": seconds}
    result |= summarize(rows, samples, workers, restarts)
    print(json.dumps(result, indent=2))
    (out / "summary.json").write_text(json.dumps(result, indent=2) + "\n")
    return int(result["result"] != "pass")


def guarded(out, mode, seconds):
    """Leave a summary even if DataLink or Docker fails after hours."""
    try:
        return main(out, mode, seconds)
    except Exception as exc:
        result = {"result": "fail", "first_unmet": "controller", "error": str(exc)}
        (out / "summary.json").write_text(json.dumps(result) + "\n")
        raise


if __name__ == "__main__":
    sys.exit(guarded(Path(sys.argv[1]), sys.argv[2], int(sys.argv[3])))
