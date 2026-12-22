# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Control only the disposable Compose project created by run.sh."""

import json
import os
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from statistics import mean

import hot

NS = 10**9
COUNT = 1000
CAPACITY = 8


def summarize(rows, samples, restarts, case, queued, limit):
    trial, final = ([r for r in rows if r["kind"] == k][-1] for k in ("trial", "final"))
    metrics = [r for r in rows if r["kind"] == "metrics"]
    windows = []
    if case == "hour":
        for start in [trial["start"], trial["end"] - 600 * NS]:

            def window(data, start=start):
                return [s for s in data if start <= s["at"] < start + 600 * NS]

            data = window(samples)
            windows.append(
                {
                    "start": start,
                    "working": mean(s["working"] for s in data),
                    "cpu": (data[-1]["cpu"] - data[0]["cpu"])
                    / (data[-1]["at"] - data[0]["at"]),
                    "pending": mean(s["writes_pending"] for s in window(metrics)),
                    "queued": mean(s["queue_pending"] for s in window(metrics)),
                    "writer_age_s": mean(
                        s["writes_oldest_seconds"] for s in window(metrics)
                    ),
                    "queue_age_s": mean(
                        s["queue_oldest_seconds"] for s in window(metrics)
                    ),
                }
            )
    alerts = []
    if windows:
        for key in ["working", "pending", "queued"]:
            if windows[1][key] > windows[0][key] * (1.1 if key == "working" else 1):
                alerts.append(key)
    peak = max(s["queue_pending"] for s in metrics)
    overflows = metrics[-1]["queue_overflows_total"]
    checks = [
        ("driver", all(r["valid"] for r in rows if r["kind"] == "trial")),
        (
            "broker interruption",
            all(r["unavailable"] > 0 for r in rows if r["kind"] == "offline"),
        ),
        ("restarts", restarts == 0),
        ("queue bound", peak <= (CAPACITY * COUNT if queued else 0)),
        ("overflow accounting", case != "repository" or not queued or overflows > 0),
        ("final values", final["correct"] == COUNT),
        ("recovery", (final["recovery_ns"] or 0) <= 60 * NS),
        (
            "delivery",
            case not in ("hour", "smoke")
            or limit == 50
            or trial["success"] * 1000 >= trial["scheduled"] * 999,
        ),
        ("foreign responses", not any(r.get("foreign", 0) for r in rows)),
    ]
    first = next((name for name, ok in checks if not ok), None)
    return {
        "case": case,
        "queued": queued,
        "limit": limit,
        "restarts": restarts,
        "windows": windows,
        "investigate": alerts,
        "peak_queue": peak,
        "overflows": overflows,
        "first_unmet": first,
        "result": "inconclusive" if first == "driver" else "fail" if first else "pass",
        "outage": [r for r in rows if r["kind"] in ("outage", "offline")],
        "trial": trial,
        "final": final,
    }


def check_camel(container, mode, out):
    # The pinned image execs Java as PID 1. Check what the JVM received,
    # including any extra options inherited through the environment.
    def proc(name):
        return (
            subprocess.check_output(
                ["docker", "exec", container, "cat", "/proc/1/" + name], text=True
            )
            .strip("\0")
            .split("\0")
        )

    args = proc("cmdline")
    env = [
        v
        for v in proc("environ")
        if v.startswith(
            ("JAVA_OPTS=", "JAVA_TOOL_OPTIONS=", "_JAVA_OPTIONS=", "JDK_JAVA_OPTIONS=")
        )
    ]
    (out / "jvm.txt").write_text("\n".join(args + env) + "\n")
    opts = ["-Xmx1g"]
    if mode == "camel4096":
        opts.append("-Ddmp.pendingEvaluations=4096")
    if args != [
        "java",
        "-XX:+UseCompactObjectHeaders",
        *opts,
        "-jar",
        "/usr/share/dmp.jar",
    ] or env != ["JAVA_OPTS=" + " ".join(opts)]:
        raise RuntimeError("Unexpected Camel JVM options")


def main(out, case, mode):
    from run import compose, monitor

    queued = mode == "queued"
    count = 1 if case == "hot" else COUNT
    capacity = hot.CAPACITY if case == "hot" else CAPACITY
    service = {
        "camel": "camel",
        "camel4096": "camel",
        "serial": "repository",
        "nodered": "nodered",
    }.get(mode, "datalink")
    config = Path("datalink.yaml")
    if queued:
        entries = "".join(
            f'      "urn:dmp-eval:aas-property:submodel:AIMC#{i}": {capacity}\n'
            for i in range(count)
        )
        config.write_text(
            config.read_text().replace(
                "aas:\n", "aas:\n  writes:\n    queues:\n" + entries
            )
        )
    (out / "datalink.yaml").write_text(config.read_text())
    compose("up", "-d", "aas-env")
    compose("run", "--rm", "-T", "driver", "setup", "mqtt", str(count))
    if mode != "serial":
        compose("up", "-d", service)
    container = compose("ps", "-q", service)
    info = json.loads(subprocess.check_output(["docker", "inspect", container]))[0]
    image = info["Image"]
    if case == "hot" and service != "repository":
        runtime = info["HostConfig"]
        if runtime["NanoCpus"] != 2_000_000_000 or runtime["Memory"] != 2 * 1024**3:
            raise RuntimeError("Unexpected mapper resource limits")
    if (
        service == "datalink"
        and image != (out / "versions.txt").read_text().splitlines()[-1]
    ):
        raise RuntimeError("DataLink image mismatch")
    (out / "running.txt").write_text(f"{service} {image}\n")
    if service == "camel":
        check_camel(container, mode, out)
    rows, samples = [], []
    stop = threading.Event()

    def save(row):
        samples.append(row)
        with (out / "resources.jsonl").open("a") as f:
            print(json.dumps(row), file=f)

    with ThreadPoolExecutor(1) as pool:
        stats = pool.submit(monitor, container, stop, save)
        try:
            cmd = [
                "docker",
                "compose",
                "run",
                "--rm",
                "-T",
                "--entrypoint",
                "python",
                "driver",
                "/bench/hot.py" if case == "hot" else "/bench/sustain.py",
                mode if case == "hot" else case,
            ]
            with (
                subprocess.Popen(
                    cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True
                ) as proc,
                (out / "events.jsonl").open("w") as log,
            ):
                for line in proc.stdout:
                    row = json.loads(line)
                    rows.append(row)
                    print(line.strip(), file=log, flush=True)
                    if row["kind"] == "interrupt" and case in (
                        "mosquitto",
                        "repository",
                    ):
                        service = compose("ps", "-q", case)
                        subprocess.check_call(["docker", "stop", service])
                        print("down", file=proc.stdin, flush=True)
                        time.sleep(30)
                        subprocess.check_call(["docker", "start", service])
                        print("up", file=proc.stdin, flush=True)
                status = proc.wait()
        finally:
            stop.set()
            stats.result()
    restarts = int(
        subprocess.check_output(
            ["docker", "inspect", "-f", "{{.RestartCount}}", container]
        )
    )
    if status:
        failure = next((r for r in rows if r["kind"] == "input_error"), None)
        result = {
            "case": case,
            "restarts": restarts,
            "exit": status,
            "result": "inconclusive" if failure else "fail",
            "first_unmet": "driver" if failure else "driver process",
            "input_error": failure,
        }
    elif case == "hot":
        result = hot.summarize(rows, samples, restarts, mode)
    else:
        result = summarize(
            rows, samples, restarts, case, queued, int(os.environ["WRITE_LIMIT"])
        )
    print(json.dumps(result, indent=2))
    (out / "summary.json").write_text(json.dumps(result, indent=2) + "\n")
    return int(result["result"] != "pass")


if __name__ == "__main__":
    out = Path(sys.argv[1])
    try:
        sys.exit(main(out, *sys.argv[2:]))
    except Exception as exc:
        (out / "summary.json").write_text(
            json.dumps(
                {"result": "fail", "first_unmet": "controller", "error": str(exc)}
            )
            + "\n"
        )
        raise
