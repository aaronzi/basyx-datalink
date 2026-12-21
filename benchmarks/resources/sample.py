# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import http.client
import json
import os
import socket
import subprocess
from datetime import datetime


def monitor(container, stop, save):
    url = (
        os.getenv("DOCKER_HOST")
        or subprocess.check_output(
            ["docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"],
            text=True,
        ).strip()
    )
    if not url.startswith("unix://"):
        raise ValueError("Run on a local Docker Engine with a Unix socket")
    while not stop.is_set():
        conn = http.client.HTTPConnection("localhost", timeout=10)
        with socket.socket(socket.AF_UNIX) as sock:
            sock.settimeout(10)
            sock.connect(url[7:])
            conn.sock = sock
            conn.request(
                "GET", f"/v1.45/containers/{container}/stats?stream=false&one-shot=true"
            )
            res = conn.getresponse()
            if res.status != 200:
                raise RuntimeError(res.read())
            data = json.load(res)
        mem = data["memory_stats"]
        # Docker reports UTC, with up to 9 fractional digits.
        stamp, _, fraction = data["read"].rstrip("Z").partition(".")
        at = datetime.fromisoformat(stamp + "." + fraction[:6].ljust(6, "0") + "+00:00")
        save(
            {
                "kind": "resources",
                "at": int(at.timestamp() * 1e9),
                "cpu": data["cpu_stats"]["cpu_usage"]["total_usage"],
                "working": mem["usage"]
                - mem["stats"].get(
                    "inactive_file", mem["stats"].get("total_inactive_file", 0)
                ),
            }
        )
        stop.wait(0.2)
