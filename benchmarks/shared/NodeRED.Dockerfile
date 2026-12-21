# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT
FROM nodered/node-red:5.0.8@sha256:b5adb6c9dd29ab80c852d82bc87daed84e729dcff9b00ca1bf958e6de470f2c1
RUN npm install --omit=dev --no-audit --no-fund node-red-contrib-opcua@0.2.355 node-red-contrib-modbus@5.62.1 node-red-node-snmp@2.2.0
