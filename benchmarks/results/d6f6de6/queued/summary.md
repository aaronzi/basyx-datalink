<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# BaSyx Go benchmark results

A dash means no qualifying observation. The patch rows measure the repository container.

## Latency in milliseconds

| Path | Protocol | MQTT bytes | Matched | Median | p95 | Trial medians |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | mqtt | 256 | 90/90 | 3.57 | 9.73 | 4.10, 3.39, 3.75 |
| datalink | mqtt | 16384 | 90/90 | 7.07 | 12.12 | 6.10, 5.89, 8.83 |
| tuned | mqtt | 256 | 90/90 | 4.57 | 10.37 | 3.25, 3.60, 5.47 |
| tuned | mqtt | 16384 | 90/90 | 4.67 | 12.08 | 3.77, 4.93, 6.48 |
| datalink | http | — | 90/90 | 52.08 | 99.55 | 52.08, 52.39, 50.97 |
| datalink | modbus | — | 90/90 | 55.38 | 102.46 | 53.35, 57.22, 55.19 |
| datalink | opcua | — | 90/90 | 62.80 | 106.11 | 62.15, 62.80, 61.36 |
| datalink | snmp | — | 90/90 | 58.84 | 102.65 | 60.80, 58.91, 55.31 |
| datalink | mtconnect | — | 90/90 | 78.82 | 128.65 | 78.82, 79.13, 78.77 |
| datalink | iolink | — | 90/90 | 87.24 | 125.43 | 88.23, 88.32, 79.56 |
| datalink | s7 | — | 90/90 | 73.36 | 123.34 | 72.54, 73.28, 75.24 |
| datalink | enip | — | 90/90 | 84.12 | 127.20 | 83.34, 90.00, 75.71 |
| datalink | bacnet | — | 90/90 | 73.73 | 111.09 | 72.60, 75.66, 72.94 |
| datalink | can | — | 90/90 | 4.26 | 20.86 | 4.17, 4.49, 4.13 |
| datalink | sparkplug | — | 90/90 | 15.37 | 45.94 | 16.38, 20.44, 10.25 |

## One hot mapping in updates per second

| Path | 100% in any valid trial | 100% in all valid trials | ≥99.9% and flat or falling pending count | First gap | Peak confirmed/s | Input-limited trials |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | 62 | 62 | 50 | 68 | 50.25 | 0 |
| tuned | 1500 | 1500 | 1500 | 2000 | 1500.00 | 0 |

## Late arrivals after the observation window

| Path | Mappings | Work | Rate | Trial | Extra distinct | Still missing | HTTP errors through drain |
| --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | hot | 100 | 1 | 150 | 0 | 0 |
| datalink | 1 | hot | 75 | 1 | 50 | 0 | 0 |
| datalink | 1 | hot | 68 | 1 | 21 | 0 | 0 |
| datalink | 1 | hot | 68 | 2 | 22 | 0 | 0 |
| tuned | 1 | hot | 5000 | 1 | 2264 | 10210 | 0 |
| tuned | 1 | hot | 3000 | 1 | 2527 | 2068 | 0 |
| tuned | 1 | hot | 2000 | 1 | 363 | 0 | 0 |
| tuned | 1 | hot | 2000 | 2 | 369 | 0 | 0 |
| datalink | 100 | scale | 100 | 1 | 151 | 0 | 0 |
| datalink | 100 | scale | 100 | 2 | 149 | 0 | 0 |
| datalink | 1000 | scale | 1000 | 1 | 3750 | 0 | 0 |
| datalink | 1000 | scale | 1000 | 2 | 3750 | 0 | 0 |

## Device writes including repeated polls

| Path | Protocol | Distinct | Duplicate writes | Other values | HTTP errors | Final checks passed |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | http | 90 | 0 | 0 | 0 | True |
| datalink | modbus | 90 | 0 | 0 | 0 | True |
| datalink | opcua | 90 | 0 | 0 | 0 | True |
| datalink | snmp | 90 | 0 | 0 | 0 | True |
| datalink | mtconnect | 90 | 0 | 0 | 0 | True |
| datalink | iolink | 90 | 0 | 0 | 0 | True |
| datalink | s7 | 90 | 0 | 0 | 0 | True |
| datalink | enip | 90 | 0 | 0 | 0 | True |
| datalink | bacnet | 90 | 0 | 0 | 0 | True |
| datalink | can | 90 | 0 | 0 | 0 | True |
| datalink | sparkplug | 90 | 0 | 0 | 0 | True |

## Warm idle resources

| Container path | Mappings | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % |
| --- | --- | --- | --- | --- | --- |
| datalink | 1 | 8.93 | 9.31 | 0.01 | 0.00 |
| tuned | 1 | 10.96 | 11.03 | 0.00 | 0.00 |
| datalink | 10 | 10.81 | 10.81 | 0.01 | 0.00 |
| tuned | 10 | 11.15 | 11.40 | 0.00 | 0.00 |
| datalink | 100 | 21.50 | 21.88 | 0.00 | 0.00 |
| tuned | 100 | 21.34 | 21.34 | 0.06 | 0.00 |
| datalink | 1000 | 158.40 | 158.97 | 0.00 | 0.00 |
| tuned | 1000 | 128.59 | 128.79 | 0.00 | 0.00 |

## Memory growth from the smallest to largest configuration

| Container path | Mappings | Warm idle MiB per 1,000 added mappings | Loaded MiB per 1,000 added mappings |
| --- | --- | --- | --- |
| datalink | 1–1000 | 149.62 | 153.85 |
| tuned | 1–1000 | 117.76 | 151.70 |

## One update per second per mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 9.10 | 9.13 | 0.09 | 0.59 | 0.95 |
| datalink | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 9.20 | 9.39 | 0.07 | 0.50 | 0.66 |
| tuned | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.18 | 11.46 | 0.10 | 0.59 | 0.95 |
| tuned | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.11 | 11.44 | 0.11 | 0.90 | 1.10 |
| datalink | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.86 | 12.31 | 0.92 | 2.56 | 0.92 |
| datalink | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.79 | 12.48 | 0.79 | 1.62 | 0.79 |
| tuned | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.67 | 12.13 | 0.67 | 1.15 | 0.67 |
| tuned | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.49 | 11.96 | 0.73 | 1.11 | 0.73 |
| datalink | 100 | 256 | 100 | 1 | True | False | 249/400 | 49 | 100 → 200 | 50.00 | 24.81 | 26.20 | 4.56 | 6.44 | 0.91 |
| datalink | 100 | 256 | 100 | 2 | True | False | 251/400 | 50 | 99 → 199 | 50.25 | 25.10 | 26.04 | 4.33 | 7.35 | 0.86 |
| tuned | 100 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 25.70 | 27.38 | 4.12 | 6.62 | 0.41 |
| tuned | 100 | 256 | 100 | 2 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 26.93 | 27.57 | 4.23 | 8.03 | 0.42 |
| datalink | 1000 | 256 | 1000 | 1 | True | False | 250/4000 | 50 | 1900 → 3800 | 50.00 | 165.89 | 167.59 | 10.81 | 17.13 | 2.16 |
| datalink | 1000 | 256 | 1000 | 2 | True | False | 250/4000 | 50 | 1900 → 3800 | 50.00 | 159.80 | 160.48 | 10.48 | 24.04 | 2.10 |
| tuned | 1000 | 256 | 1000 | 1 | True | True | 4000/4000 | 0 | 1 → 0 | 1000.00 | 155.92 | 176.36 | 15.19 | 23.58 | 0.15 |
| tuned | 1000 | 256 | 1000 | 2 | True | True | 4000/4000 | 1 | 1 → 1 | 999.75 | 169.47 | 176.19 | 14.73 | 21.04 | 0.15 |

## One hot mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.91 | 12.10 | 0.82 | 1.52 | 0.82 |
| datalink | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 12.58 | 13.14 | 3.19 | 7.90 | 0.64 |
| datalink | 1 | 256 | 100 | 1 | True | False | 250/400 | 50 | 100 → 200 | 50.00 | 12.77 | 13.91 | 4.21 | 6.99 | 0.84 |
| datalink | 1 | 256 | 75 | 1 | True | False | 250/300 | 50 | 50 → 100 | 50.00 | 13.14 | 14.32 | 3.69 | 5.31 | 0.74 |
| datalink | 1 | 256 | 62 | 1 | True | True | 248/248 | 49 | 23 → 49 | 49.75 | 13.24 | 13.86 | 3.65 | 5.56 | 0.73 |
| datalink | 1 | 256 | 68 | 1 | True | False | 251/272 | 50 | 35 → 71 | 50.25 | 12.90 | 13.40 | 3.59 | 5.86 | 0.71 |
| datalink | 1 | 256 | 68 | 2 | True | False | 250/272 | 50 | 36 → 72 | 50.00 | 12.91 | 13.63 | 3.46 | 7.08 | 0.69 |
| datalink | 1 | 256 | 62 | 2 | True | True | 248/248 | 48 | 24 → 48 | 50.00 | 13.38 | 14.05 | 3.67 | 8.00 | 0.73 |
| tuned | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 12.50 | 12.91 | 0.94 | 2.23 | 0.94 |
| tuned | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 13.14 | 13.88 | 2.74 | 4.18 | 0.55 |
| tuned | 1 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 12.97 | 13.48 | 4.71 | 6.59 | 0.47 |
| tuned | 1 | 256 | 500 | 1 | True | True | 2000/2000 | 0 | 0 → 0 | 500.00 | 13.60 | 14.36 | 9.21 | 11.37 | 0.18 |
| tuned | 1 | 256 | 1000 | 1 | True | True | 4000/4000 | 0 | 0 → 0 | 1000.00 | 14.17 | 14.66 | 13.40 | 16.59 | 0.13 |
| tuned | 1 | 256 | 5000 | 1 | True | False | 7526/20000 | 1832 | 7198 → 14306 | 1423.50 | 18.09 | 19.41 | 37.80 | 41.20 | 0.27 |
| tuned | 1 | 256 | 3000 | 1 | True | False | 7405/12000 | 1569 | 3159 → 6164 | 1459.00 | 20.06 | 21.79 | 29.03 | 31.89 | 0.20 |
| tuned | 1 | 256 | 2000 | 1 | True | False | 7637/8000 | 1806 | 1246 → 2169 | 1457.75 | 17.29 | 19.23 | 24.03 | 26.48 | 0.16 |
| tuned | 1 | 256 | 1500 | 1 | True | True | 6000/6000 | 0 | 1 → 0 | 1500.00 | 16.47 | 17.34 | 19.54 | 22.07 | 0.13 |
| tuned | 1 | 256 | 2000 | 2 | True | False | 7631/8000 | 1743 | 975 → 2112 | 1472.00 | 17.13 | 18.05 | 24.54 | 28.10 | 0.17 |
| tuned | 1 | 256 | 1500 | 2 | True | True | 6000/6000 | 59 | 97 → 59 | 1485.25 | 16.54 | 17.45 | 21.14 | 23.90 | 0.14 |

## MQTT at ten updates per second

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 9.53 | 10.17 | 0.73 | 1.60 | 0.73 |
| datalink | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.53 | 13.01 | 1.72 | 5.03 | 1.72 |
| datalink | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.94 | 12.24 | 0.59 | 0.99 | 0.59 |
| datalink | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.11 | 12.47 | 1.72 | 4.08 | 1.72 |
| datalink | 1 | 256 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.81 | 12.29 | 0.69 | 1.32 | 0.69 |
| datalink | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.10 | 12.52 | 1.79 | 4.10 | 1.79 |
| tuned | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.37 | 12.24 | 0.71 | 1.32 | 0.71 |
| tuned | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.37 | 12.88 | 1.47 | 3.56 | 1.47 |
| tuned | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.32 | 12.59 | 0.73 | 1.35 | 0.73 |
| tuned | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.54 | 13.11 | 1.59 | 3.10 | 1.59 |
| tuned | 1 | 256 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.49 | 12.85 | 0.79 | 1.35 | 0.79 |
| tuned | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.92 | 13.35 | 1.43 | 2.23 | 1.43 |
