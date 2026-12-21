# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Explicit Node-RED flows. One input per mapping, one shared HTTP writer."""

import socket
import time

import requests

import model


def deploy(protocols, count):
    nodes = [
        {"id": "bench", "type": "tab", "label": "Benchmark"},
        {
            "id": "out",
            "z": "bench",
            "type": "http request",
            "method": "PATCH",
            "ret": "txt",
            "persist": True,
            "wires": [[]],
        },
    ]

    def node(key, kind, dest, **config):
        nodes.append(
            dict(id=key, z="bench", type=kind, wires=[[dest]] if dest else [], **config)
        )

    def write(key, value):
        url = "http://aas-env:8081" + model.target + key + "/$value"
        node(
            key,
            "function",
            "out",
            func=f"""
            msg.url = '{url}';
            msg.headers = {{'Content-Type':'application/json'}};
            msg.payload = JSON.stringify({value});
            return msg;""",
        )

    def tick(key, topic=""):
        node(
            "tick" + key,
            "inject",
            key,
            repeat="0.1",
            topic=topic,
            props=[{"p": "topic", "vt": "str"}],
        )

    if protocols == ["mqtt"]:
        node(
            "mqserver",
            "mqtt-broker",
            None,
            broker="mosquitto",
            port="1883",
            cleansession=True,
        )
        for i in range(count):
            key = model.name(i)
            node(
                "in" + key,
                "mqtt in",
                key,
                topic=model.topic(i),
                broker="mqserver",
                qos="1",
                datatype="json",
            )
            write(key, "msg.payload.value")
    else:
        tick("get")
        node(
            "get",
            "http request",
            "http",
            method="GET",
            url="http://aas-env:8081/reading",
            ret="obj",
            persist=True,
        )
        write("http", "Number(msg.payload)")
        node(
            "mbserver",
            "modbus-client",
            None,
            clienttype="tcp",
            tcpHost="aas-env",
            tcpPort="1502",
            unit_id=1,
            timeout=1000,
            reconnectTimeout=1000,
        )
        node(
            "mbread",
            "modbus-read",
            "modbus",
            server="mbserver",
            unitid="1",
            dataType="HoldingRegister",
            adr="0",
            quantity="1",
            rate="100",
            rateUnit="ms",
            delayOnStart=False,
        )
        write("modbus", "msg.payload[0]")
        tick("ua", "ns=2;s=Reading")
        node(
            "uaserver",
            "OpcUa-Endpoint",
            None,
            endpoint="opc.tcp://ua:4840",
            securityMode="None",
            securityPolicy="None",
            login=False,
            none=True,
        )
        node(
            "ua",
            "OpcUa-Client",
            "opcua",
            endpoint="uaserver",
            action="read",
            time=100,
            timeUnit="ms",
        )
        write("opcua", "msg.payload")
        tick("oid")
        node(
            "oid",
            "snmp",
            "snmp",
            host=socket.gethostbyname("aas-env") + ":1161",
            version="2c",
            oids="1.3.6.1.4.1.999.1.0",
            community="public",
        )
        write("snmp", "msg.payload[0].value")
    install(nodes)


def generated(nodes):
    from adapters.nodered_dmp import FUNCTIONS

    (function,) = [node for node in nodes if node["type"] == "function"]
    function["func"] = FUNCTIONS["aas-property"]
    for node in nodes:
        for rule in node.get("rules", []):
            if rule.get("p") == "url":
                rule["to"] = rule["to"].replace(
                    "=/submodel-elements/", "/submodel-elements/"
                )
    install(nodes)


def install(nodes):
    for _ in range(90):
        try:
            r = requests.post("http://nodered:1880/flows", json=nodes, timeout=30)
        except requests.ConnectionError:
            time.sleep(1)
            continue
        r.raise_for_status()
        return
    raise TimeoutError("Node-RED did not start")
