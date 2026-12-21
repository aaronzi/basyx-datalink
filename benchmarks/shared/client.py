# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import json
import socket
import time
from threading import Event
from time import time_ns as now

import paho.mqtt.client as mqtt
import requests

import model
from shared.observe import NS

base = "http://aas-env:8081"
http = requests.Session()


def collect():
    r = http.post(base + "/collect", timeout=30)
    r.raise_for_status()
    writes = r.json() or []
    # The generated flow uses PUT of the entire Property.
    for w in writes:
        if w["Path"] == model.target + model.name(0):
            w["Path"] += "/$value"
    return writes


def emit(kind, **data):
    print(json.dumps(dict(kind=kind, **data)), flush=True)


def pause(deadline):
    time.sleep(max(0, (deadline - now()) / NS))


def path(key):
    return model.target + key + "/$value"


def stored(key):
    r = http.get(base + path(key), timeout=10)
    r.raise_for_status()
    return r.json()


class Publisher:
    def __init__(self):
        self.seen = {}
        self.ready = Event()
        self.lost = Event()
        self.client = mqtt.Client(mqtt.CallbackAPIVersion.VERSION2)
        self.client.max_inflight_messages_set(2000)
        self.client.on_message = self.receive
        self.client.on_subscribe = lambda *_: self.ready.set()
        self.client.on_disconnect = lambda *_: self.lost.set()
        self.client.connect("mosquitto")
        self.client.socket().setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        self.client.loop_start()
        self.client.subscribe(model.topic(0) + "/#", 1)
        if not self.ready.wait(10):
            raise TimeoutError("MQTT reference subscription")

    def receive(self, client, userdata, msg):
        self.seen[(msg.topic, msg.payload)] = now()

    def send(self, topic, payload):
        info = self.client.publish(topic, payload, 1)
        if info.rc:
            raise RuntimeError(info.rc)
        return info

    def close(self):
        self.client.disconnect()
        self.client.loop_stop()
