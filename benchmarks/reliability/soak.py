# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Load for the memory test: 1,000 updates/s for hours, through outages."""

import base64
import json
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from time import time_ns as now

import model
import paho.mqtt.client as mqtt
import requests
from adapters.base import Scenario, b64url
from shared.client import base, collect, emit, pause
from shared.observe import NS
from sustain import COUNT, metrics, payload

AIMC = f"{base}/submodels/{b64url(model.scenario.aimc)}"


def scripts(part, mark):
    """Give a tenth of the mappings a transformation that no run had before."""
    r = requests.get(AIMC, params={"extent": "withBlobValue"}, timeout=60)
    r.raise_for_status()
    aimc = r.json()
    if part is None:
        chosen = range(COUNT)
    else:
        chosen = range(part % 10, COUNT, 10)
    mappings = aimc["submodelElements"][0]["value"]
    for i in chosen:
        elements = mappings[i]["value"]
        script = next((e for e in elements if e["idShort"] == "Transformation"), None)
        if script is None:
            source = Scenario.load("aas-property").environment["submodels"][1]
            script = model.child(
                source["submodelElements"][0]["value"][0], "Transformation"
            )
            elements.insert(0, script)
        script["value"] = lua(mark)
    requests.put(AIMC, json=aimc, timeout=120).raise_for_status()


def lua(mark):
    text = f"function aimc_main(s) return {{ Value = s.Value }} end -- {mark}\n"
    return base64.b64encode(text.encode()).decode()


def attempt(what, call):
    """During an outage a request can fail. Count it and go on."""
    try:
        return call()
    except (requests.RequestException, KeyError) as err:
        emit("failed", what=what, at=now(), error=str(err)[:200])


def main(mode, seconds):
    client = mqtt.Client(mqtt.CallbackAPIVersion.VERSION2)
    client.max_inflight_messages_set(2000)
    client.reconnect_delay_set(1, 2)
    client.connect("mosquitto")
    client.loop_start()
    start = now() + NS
    emit("start", at=start)
    last, skipped, confirmed, refused = {}, 0, 0, 0
    # Changes run beside the load. They and the outages stop before the end,
    # so that all values can arrive. A short trial has more of them.
    changes = ThreadPoolExecutor(1)
    every = min(180, seconds // 8)
    quiet = seconds - min(600, seconds // 4)

    def drain():
        nonlocal confirmed, refused
        for w in collect():
            if 200 <= w["Status"] < 300:
                confirmed += 1
            else:
                refused += 1

    for seq in range(seconds * COUNT):
        pause(start + seq * NS // COUNT)
        data = payload(seq, now())
        if client.is_connected():
            client.publish(model.topic(seq % COUNT), data, 1)
            last[seq % COUNT] = data
        else:
            skipped += 1
        second, rest = divmod(seq, COUNT)
        if rest == 500:
            attempt("collect", drain)
            if second % 10 == 0:
                attempt("metrics", metrics)
        if mode == "faults" and rest == 0 and 0 < second < quiet:
            part, due = divmod(second, every)
            if due == 0:
                changes.submit(
                    attempt, "change", lambda p=part: scripts(p, f"change {p}")
                )
    changes.shutdown()
    correct, deadline = 0, time.monotonic() + 60
    while correct < COUNT and time.monotonic() < deadline:
        time.sleep(1)
        attempt("collect", drain)
        r = requests.get(
            base + model.target.split("/submodel-elements/")[0], timeout=30
        )
        actual = {p["idShort"]: p.get("value") for p in r.json()["submodelElements"]}
        correct = sum(
            actual.get(model.name(i)) == json.loads(data)["value"]
            for i, data in last.items()
        )
    metrics()
    emit(
        "end",
        at=now(),
        scheduled=seconds * COUNT,
        skipped=skipped,
        confirmed=confirmed,
        refused=refused,
        correct=correct,
    )


if __name__ == "__main__":
    if sys.argv[1] == "prepare":
        scripts(None, "start")
    else:
        main(sys.argv[1], int(sys.argv[2]))
