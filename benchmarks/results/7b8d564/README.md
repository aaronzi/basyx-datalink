<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# DataLink 7b8d564 on BaSyx Go

[Comparison](../comparison.md) · [Manifest](run.json) ·
[Latest and controls](latest/summary.md) · [Queued](queued/summary.md)

[Reproduce both runs](../fixture/README.md). Each mode ran the full
MQTT sweeps at 50/s and 10,000/s and the simulated device profiles.
The latest run also includes the other mappers and direct PATCH.
The configuration files are grouped by content in the manifest.

## Before the allocation changes

The three preliminary [#71](https://github.com/eclipse-basyx/basyx-datalink/issues/71)
observations below used one Property, 1,000 messages/s for four seconds,
256 B messages and an additional second of grace. All three inputs were
valid. The sweep counts distinct responses and does not check ordering.

| Path | By 4 s | In grace | Missing after drain | HTTP errors |
| --- | ---: | ---: | ---: | ---: |
| Latest at 10,000/s | 3,945 | 1 | 54 | 0 |
| Camel 1 | 3,861 | 139 | 0 | 0 |
| Camel 2 | 4,000 | 0 | 0 | 0 |

See [trial counts](latest/points.csv) and [drain checks](latest/drain.csv).
