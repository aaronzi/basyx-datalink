# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Host controller. Only one mapper runs at a time."""

import csv
import json
import os
import subprocess
import sys
import threading
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

from resources.sample import monitor

systems = ["patch", "datalink", "tuned", "camel", "nodered"]
common = "http,modbus,opcua,snmp"
extra = "mtconnect,iolink,s7,enip,bacnet,can,sparkplug"


def compose(*args):
    return subprocess.check_output(["docker", "compose", *args], text=True).strip()


def measure(out, system, profile, count, mode):
    service = {"patch": "repository", "tuned": "datalink", "rwth": "nodered"}.get(
        system, system
    )

    def save(row):
        file = out / (row.pop("kind") + ".csv")
        data = dict(system=system, mappings=count, **row)
        header = not file.exists()
        with file.open("a", newline="") as stream:
            writer = csv.DictWriter(stream, fieldnames=data, lineterminator="\n")
            if header:
                writer.writeheader()
            writer.writerow(data)
        if file.stem in ("points", "devices"):
            print(data, flush=True)

    print("Starting", system, profile, count, flush=True)
    if system != "patch":
        os.environ["WRITE_LIMIT"] = "10000" if system == "tuned" else "50"
        compose("up", "-d", service)
    flow = None
    if system == "rwth":
        compose("run", "--rm", "-T", "driver", "aimc10", "mqtt", "1")
        flow = compose("run", "--rm", "-T", "generator")
    stop = threading.Event()
    with ThreadPoolExecutor(1) as pool:
        if profile == "mqtt":
            stats = pool.submit(monitor, compose("ps", "-q", service), stop, save)
        try:
            with subprocess.Popen(
                [
                    "docker",
                    "compose",
                    "run",
                    "--rm",
                    "-T",
                    "driver",
                    system,
                    profile,
                    str(count),
                    mode,
                ],
                text=True,
                stdin=subprocess.PIPE,
                stdout=subprocess.PIPE,
            ) as p:
                if flow:
                    p.stdin.write(flow)
                p.stdin.close()
                for line in p.stdout:
                    save(json.loads(line))
                if p.wait():
                    raise RuntimeError(system)
        finally:
            stop.set()
            if system != "patch":
                compose("rm", "-sfv", service)
            if profile == "mqtt":
                stats.result()


def group(out, mode, profile, count, variants):
    compose("up", "-d", "aas-env")
    if profile == common:
        compose("up", "-d", "ua")
    compose("run", "--rm", "-T", "driver", "setup", profile, str(count))
    for system in variants:
        measure(out, system, profile, count, mode)
    compose("down", "-v")


if __name__ == "__main__":
    out, mode = Path(sys.argv[1]), sys.argv[2]
    for count in [1, 10] if mode == "quick" else [1, 10, 100, 1000]:
        group(out, mode, "mqtt", count, systems[:-1] if count == 1 else systems)
    group(out, mode, "mqtt", 1, ["nodered"])
    group(out, mode, "mqtt", 1, ["rwth"])
    group(out, mode, common, 1, ["datalink", "camel", "nodered"])
    group(out, mode, extra, 1, ["datalink"])
