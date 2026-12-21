# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Run inside the pinned AAS-Camel-DMP evaluation image."""

import csv
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import sys
import threading
import time

import paho.mqtt.client as mqtt
import requests

from adapters.base import Repository, Scenario, b64url
from adapters.nodered_dmp import FUNCTIONS, aimc_1_0
from tools.common import scheduled
from tools.loadgen import message

scenario = Scenario.load("aas-property")
repository = Repository("http://aas-env:8081")
target_id = b64url(scenario.target_submodel)
target = f"{repository.url}/submodels/{target_id}/submodel-elements/Value/$value"
updates = f"sm-repository/+/submodels/{target_id}/submodelElements/Value/updated"


def registry():
    # The Java repository does not implement DataLink's filtered reference
    # query. Supply its three descriptors at startup, outside the timed path.
    descriptors = []
    for sm in scenario.environment["submodels"]:
        href = f"{repository.url}/submodels/{b64url(sm['id'])}"
        endpoint = {"interface": "SUBMODEL-3.0", "protocolInformation": {"href": href}}
        descriptor = {"id": sm["id"], "endpoints": [endpoint]}
        if "semanticId" in sm:
            descriptor["semanticId"] = sm["semanticId"]
        descriptors.append(descriptor)

    class Registry(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path != "/submodel-descriptors":
                return self.send_error(404)
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps({"result": descriptors, "paging_metadata": {}}).encode())

    HTTPServer(("", 8000), Registry).serve_forever()


def deploy_flow():
    flow = json.load(sys.stdin)
    function, = [node for node in flow if node["type"] == "function"]
    function["func"] = FUNCTIONS[scenario.id]
    for _ in range(60):
        try:
            requests.post("http://nodered:1880/flows", json=flow, timeout=10).raise_for_status()
            return
        except requests.ConnectionError:
            time.sleep(1)
    raise RuntimeError("Node-RED did not start")


def measure(system, trial, quick):
    received = {}
    ready = threading.Event()
    interrupted = threading.Event()
    observer = mqtt.Client(mqtt.CallbackAPIVersion.VERSION2, protocol=mqtt.MQTTv5)

    def record(client, userdata, msg):
        now = time.monotonic_ns()
        value = json.loads(msg.payload)["value"]
        received.setdefault(value, []).append(now)

    observer.on_disconnect = lambda *_: interrupted.set()
    observer.on_message = record
    observer.on_subscribe = lambda *_: ready.set()
    observer.connect("mosquitto")
    observer.subscribe(updates, qos=1)
    observer.loop_start()
    if not ready.wait(10):
        raise RuntimeError("No subscription acknowledgement")
    publisher = mqtt.Client(mqtt.CallbackAPIVersion.VERSION2, protocol=mqtt.MQTTv5)
    publisher.on_disconnect = lambda *_: interrupted.set()
    publisher.connect("mosquitto")
    publisher.loop_start()
    session = requests.Session()

    def send(seq, size):
        payload = message(seq, time.time_ns(), size, b"x" * size)
        value = json.loads(payload)["value"]
        start = time.monotonic_ns()
        if system == "patch":
            session.patch(target, json=value, timeout=5).raise_for_status()
        else:
            result = publisher.publish(scenario.topic, payload, qos=scenario.qos)
            if result.rc != mqtt.MQTT_ERR_SUCCESS:
                raise RuntimeError(result.rc)
        return value, start

    # A unique canary must travel through the entire mapping and repository.
    for attempt in range(60):
        canary, _ = send(-1, 256)
        time.sleep(0.5)
        if canary in received and session.get(target, timeout=5).json() == canary:
            break
    else:
        raise RuntimeError(f"No matching {system} canary")

    sent = []
    for size in ([256] if quick else [256, 16384]):
        # scheduled() returns immediately after its last send. Drain that
        # update before starting the next size with a new schedule.
        if sent:
            time.sleep(1)
        schedule = [{"phase": "warmup", "rate": 10, "seconds": 1 if quick else 5},
                    {"phase": "measure", "rate": 10, "seconds": 2 if quick else 10}]
        for phase, due in scheduled(schedule, threading.Event()):
            late = time.time_ns() - due
            value, start = send(len(sent), size)
            sent.append((size, phase, value, start, late))
    time.sleep(2)
    # End the observation window before deliberate disconnects. A reconnect
    # cannot recover events missed while the observer was offline.
    observer.on_disconnect = publisher.on_disconnect = None
    if interrupted.is_set() or not observer.is_connected() or not publisher.is_connected():
        raise RuntimeError("Benchmark MQTT connection interrupted")
    observer.disconnect()
    observer.loop_stop()
    publisher.disconnect()
    publisher.loop_stop()
    if session.get(target, timeout=5).json() != sent[-1][2]:
        raise RuntimeError(f"{system} did not store the final value")
    writer = csv.writer(sys.stdout, lineterminator="\n")
    for seq, (size, phase, value, start, late) in enumerate(sent):
        times = received.get(value, [])
        writer.writerow([system, trial, size, phase, seq, start - sent[0][3], late,
                         len(times), times[0] - start if times else ""])


if __name__ == "__main__":
    action = sys.argv[1]
    if action == "setup":
        repository.wait(60)
        repository.post_environment(scenario.environment, last=scenario.aimc)
        repository.post_submodel(aimc_1_0(scenario))
    elif action == "registry":
        registry()
    else:
        if action == "nodered":
            deploy_flow()
        measure(action, sys.argv[2], sys.argv[3] == "quick")
