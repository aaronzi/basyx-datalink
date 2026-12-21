# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

from http.server import BaseHTTPRequestHandler, HTTPServer

from asyncua import ua
from asyncua.sync import Server


class Control(BaseHTTPRequestHandler):
    def do_POST(self):
        value = int(self.path.split("/")[-1])
        reading.write_value(ua.Variant(value, ua.VariantType.Int32))
        self.send_response(204)
        self.end_headers()


server = Server()
server.set_endpoint("opc.tcp://ua:4840/")
server.set_security_policy([ua.SecurityPolicyType.NoSecurity])
ns = server.register_namespace("urn:bench")
reading = server.nodes.objects.add_variable(
    ua.NodeId("Reading", ns), "Reading", 0, ua.VariantType.Int32
)
with server:
    HTTPServer(("", 8081), Control).serve_forever()
