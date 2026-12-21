# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Exercise actual bindings. A repeated poll is not a new reading."""

import struct
import time
from time import time_ns as now

from shared.client import Publisher, base, collect, emit, http, path, stored
from shared.observe import match, split_responses


def run(protocols, quick):
    pub = Publisher() if "sparkplug" in protocols else None

    def change(p, v):
        at = now()
        if p == "sparkplug":
            # Payload.metrics[0] = {name: "T", datatype: Double, double_value: v}
            payload = bytes.fromhex("120e0a0154200a69") + struct.pack("<d", float(v))
            info = pub.send("spBv1.0/plant/DDATA/edge/boiler", payload)
            info.wait_for_publish(timeout=2)
            if not info.is_published():
                raise RuntimeError("Sparkplug publication failed")
        else:
            host = "http://ua:8081" if p == "opcua" else base
            http.post(f"{host}/source/{p}/{v}", timeout=5).raise_for_status()
        return at

    collect()
    missing = set(protocols)
    # Use a new value per attempt, also when the previous mapper left
    # the simulated device at its last measured value.
    for i in range(25):
        for p in protocols:
            change(p, 1000 + i)
        time.sleep(0.5)
        for w in collect():
            if (
                200 <= w["Status"] < 300
                and w["Value"].isdigit()
                and 1000 <= int(w["Value"]) < 1025
            ):
                missing.discard(w["Path"].split("/")[-2])
        if not missing:
            break
    if missing:
        raise RuntimeError(f"No successful canary for {sorted(missing)}")
    n = 5 if quick else 30
    for trial in range(1, 2 if quick else 4):
        sent = {p: {} for p in protocols}
        collect()
        for i in range(n):
            v = trial * 100 + i
            for p in protocols:
                sent[p][path(p), str(v)] = change(p, v)
            time.sleep(0.237)
        end = now()
        time.sleep(1)
        writes, beyond = split_responses(collect(), end)
        for p in protocols:
            subset = [w for w in writes if w["Path"] == path(p)]
            first, stats = match(sent[p], subset, end)
            later = [w for w in beyond if w["Path"] == path(p)]
            all_matches, _ = match(sent[p], subset + later, end)
            emit(
                "devices",
                after_grace=len(all_matches) - len(first),
                protocol=p,
                trial=trial,
                sent=n,
                final=float(stored(p)) == v,
                **stats,
            )
            for i, (k, t) in enumerate(sent[p].items()):
                emit(
                    "samples",
                    protocol=p,
                    bytes=0,
                    trial=trial,
                    seq=i,
                    start=t,
                    ack=first.get(k),
                )
    if pub:
        pub.close()
