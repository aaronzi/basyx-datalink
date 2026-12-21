# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

"""Generate equivalent direct mappings from the pinned Aalborg fixture."""

from copy import deepcopy

from adapters.base import Repository, Scenario, b64url

scenario = Scenario.load("aas-property")
repo = Repository("http://aas-env:8081")
target = "/submodels/" + b64url(scenario.target_submodel) + "/submodel-elements/"
prefix = "https://admin-shell.io/idta/AssetInterfacesDescription/"
extension = "https://eclipse.dev/basyx/datalink/"
bindings = {
    "http": ("http://www.w3.org/2011/http", "http://aas-env:8081/", "/reading", {}),
    "modbus": (
        "http://www.w3.org/2011/modbus",
        "modbus+tcp://aas-env:1502/",
        "/1/0",
        {"modv_function": "readHoldingRegisters", "modv_type": "short"},
    ),
    "opcua": (
        "http://opcfoundation.org/UA/WoT-Binding/",
        "opc.tcp://ua:4840/",
        "/?id=ns=2;s=Reading",
        {},
    ),
    "snmp": (prefix + "1/2/SNMP", "snmp://aas-env:1161/", "1.3.6.1.4.1.999.1.0", {}),
    "mtconnect": (
        extension + "mtconnect",
        "http://aas-env:8081",
        "",
        {"mtconnect_dataItemId": "S1"},
    ),
    "iolink": (
        prefix + "1/1/IO-Link",
        "iolink.http://aas-env:8081",
        "/iolink/v1/devices/master1port1",
        {"iolv_type": "Integer16"},
    ),
    "s7": (
        extension + "s7",
        "s7://aas-env:1102",
        "",
        {"s7_area": "DB", "s7_db": "1", "s7_offset": "0", "s7_type": "INT"},
    ),
    "enip": (
        extension + "ethernetip",
        "enip://aas-env:44818",
        "",
        {"enip_tag": "Reading", "enip_type": "DINT"},
    ),
    "bacnet": (
        "http://www.w3.org/2022/bacnet",
        "bacnet://aas-env:47808",
        "/2,1/85",
        {},
    ),
    "can": (
        prefix + "1/2/CAN",
        "can://0x123",
        "can://0x123",
        {"canv_offset": "0", "canv_length": "2"},
    ),
    "sparkplug": (
        "http://www.w3.org/2011/mqtt",
        "mqtt://mosquitto:1883/",
        "spBv1.0/plant/DDATA/edge/boiler",
        {"sparkplug_metric": "T"},
    ),
}


def child(o, key):
    return next(e for e in o["value"] if e.get("idShort") == key)


def prop(name, value):
    return {
        "modelType": "Property",
        "idShort": name,
        "valueType": "xs:string",
        "value": value,
    }


def topic(i):
    return scenario.topic if i == 0 else f"{scenario.topic}/{i}"


def name(i):
    return "Value" if i == 0 else f"Value{i}"


def setup(protocols, count):
    repo.wait(90)
    aid, aimc, sink = scenario.environment["submodels"]
    original = aid["submodelElements"].pop()
    mappings = aimc["submodelElements"][0]["value"]
    mapping = mappings.pop()
    # Go omits the Blob value on the default GET. No transformation is
    # needed when the source ID and sink ID are identical.
    mapping["value"].remove(child(mapping, "Transformation"))
    sink["submodelElements"] = []
    for protocol in protocols:
        interface = deepcopy(original)
        aid["submodelElements"].append(interface)
        endpoint = child(interface, "EndpointMetadata")
        properties = child(child(interface, "InteractionMetadata"), "properties")
        device = properties["value"].pop()
        form = child(device, "forms")
        if protocol != "mqtt":
            binding, base, href, terms = bindings[protocol]
            interface["idShort"] = "interface_" + protocol
            interface["supplementalSemanticIds"][0]["keys"][0]["value"] = binding
            child(endpoint, "base")["value"] = base
            child(endpoint, "security")["value"][0]["value"]["keys"][1]["value"] = (
                interface["idShort"]
            )
            if protocol == "s7":
                endpoint["value"].extend([prop("s7_rack", "0"), prop("s7_slot", "1")])
            if protocol == "sparkplug":
                child(endpoint, "contentType")["value"] = "application/vnd.sparkplug.b"
            device["value"].remove(child(device, "properties"))
            child(device, "type")["value"] = (
                "number" if protocol in ("bacnet", "sparkplug") else "integer"
            )
            form["value"].remove(child(form, "mqv_qos"))
            if href:
                child(form, "href")["value"] = href
            else:
                form["value"].remove(child(form, "href"))
            form["value"].extend(prop(k, v) for k, v in terms.items())
        for i in range(count):
            point = deepcopy(device)
            if i:
                point["idShort"] += str(i)
                child(point, "key")["value"] = point["idShort"]
                child(child(point, "forms"), "href")["value"] = topic(i)
            properties["value"].append(point)
            m = deepcopy(mapping)
            src = child(m, "Sources")["value"][0]
            source = child(src, "Source")["value"]["keys"]
            source[1]["value"] = interface["idShort"]
            source[4]["value"] = point["idShort"]
            if protocol != "mqtt":
                del source[5:]
                if protocol not in ("sparkplug", "can"):
                    interval = prop("PollingInterval", "0.1")
                    interval["semanticId"] = deepcopy(
                        child(src, "SourceId")["semanticId"]
                    )
                    key = interval["semanticId"]["keys"][0]
                    key["value"] = key["value"].replace("/SourceId", "/PollingInterval")
                    src["value"].append(interval)
            key = name(i) if protocol == "mqtt" else protocol
            child(child(m, "Sinks")["value"][0], "Sink")["value"]["keys"][-1][
                "value"
            ] = key
            mappings.append(m)
            sink["submodelElements"].append(
                {
                    "modelType": "Property",
                    "idShort": key,
                    "valueType": "xs:string" if protocol == "mqtt" else "xs:double",
                }
            )
    repo.post_environment(scenario.environment, last=scenario.aimc)
