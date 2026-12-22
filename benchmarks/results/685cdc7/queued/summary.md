<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# BaSyx Go benchmark results

A dash means no qualifying observation. The patch rows measure the repository container.

## Latency in milliseconds

| Path | Protocol | MQTT bytes | Matched | Median | p95 | Trial medians |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | mqtt | 256 | 90/90 | 5.00 | 10.43 | 5.08, 4.53, 5.32 |
| datalink | mqtt | 16384 | 90/90 | 7.01 | 10.86 | 6.37, 6.91, 7.87 |
| tuned | mqtt | 256 | 90/90 | 7.30 | 10.94 | 6.84, 4.40, 8.17 |
| tuned | mqtt | 16384 | 90/90 | 7.70 | 11.15 | 8.59, 6.53, 7.90 |
| datalink | http | — | 90/90 | 68.36 | 117.26 | 58.10, 76.86, 68.36 |
| datalink | modbus | — | 90/90 | 57.53 | 98.77 | 57.58, 58.04, 55.40 |
| datalink | opcua | — | 90/90 | 58.25 | 99.68 | 55.70, 56.39, 58.72 |
| datalink | snmp | — | 90/90 | 59.98 | 105.18 | 53.09, 69.30, 60.94 |
| datalink | mtconnect | — | 90/90 | 112.92 | 140.06 | 110.52, 113.18, 117.40 |
| datalink | iolink | — | 90/90 | 53.21 | 125.96 | 51.32, 51.51, 64.85 |
| datalink | s7 | — | 90/90 | 103.06 | 133.70 | 98.45, 104.15, 105.85 |
| datalink | enip | — | 90/90 | 78.81 | 113.08 | 72.71, 78.50, 86.09 |
| datalink | bacnet | — | 90/90 | 60.33 | 115.05 | 54.30, 60.14, 66.14 |
| datalink | can | — | 90/90 | 3.35 | 15.51 | 3.88, 3.33, 3.30 |
| datalink | sparkplug | — | 90/90 | 16.55 | 47.04 | 19.26, 14.96, 16.41 |

## One hot mapping in updates per second

| Path | 100% in any valid trial | 100% in all valid trials | ≥99.9% and flat or falling pending count | First gap | Peak confirmed/s | Input-limited trials |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | 62 | 62 | 50 | 68 | 50.25 | 0 |
| tuned | 2000 | 2000 | 1000 | 2500 | 1618.25 | 0 |

## Late arrivals after the observation window

| Path | Mappings | Work | Rate | Trial | Extra distinct | Still missing | HTTP errors through drain |
| --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | hot | 100 | 1 | 149 | 0 | 0 |
| datalink | 1 | hot | 75 | 1 | 49 | 0 | 0 |
| datalink | 1 | hot | 68 | 1 | 21 | 0 | 0 |
| datalink | 1 | hot | 68 | 2 | 21 | 0 | 0 |
| tuned | 1 | hot | 5000 | 1 | 2309 | 10529 | 0 |
| tuned | 1 | hot | 3000 | 1 | 2306 | 1848 | 0 |
| tuned | 1 | hot | 2500 | 1 | 2177 | 0 | 0 |
| tuned | 1 | hot | 2500 | 2 | 2107 | 0 | 0 |
| datalink | 100 | scale | 100 | 1 | 150 | 0 | 0 |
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
| datalink | 1 | 10.83 | 10.91 | 0.00 | 0.00 |
| tuned | 1 | 10.64 | 10.64 | 0.00 | 0.00 |
| datalink | 10 | 10.95 | 10.95 | 0.00 | 0.00 |
| tuned | 10 | 11.02 | 11.16 | 0.00 | 0.00 |
| datalink | 100 | 23.97 | 23.97 | 0.00 | 0.00 |
| tuned | 100 | 21.38 | 21.38 | 0.00 | 0.00 |
| datalink | 1000 | 154.13 | 154.13 | 0.11 | 0.00 |
| tuned | 1000 | 132.43 | 132.72 | 0.18 | 0.00 |

## Memory growth from the smallest to largest configuration

| Container path | Mappings | Warm idle MiB per 1,000 added mappings | Loaded MiB per 1,000 added mappings |
| --- | --- | --- | --- |
| datalink | 1–1000 | 143.44 | 153.43 |
| tuned | 1–1000 | 121.91 | 151.99 |

## One update per second per mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.06 | 11.18 | 0.10 | 0.87 | 1.02 |
| datalink | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.44 | 11.68 | 0.11 | 0.87 | 1.08 |
| tuned | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.08 | 11.39 | 0.12 | 0.81 | 1.19 |
| tuned | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 10.97 | 11.15 | 0.12 | 0.86 | 1.24 |
| datalink | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.75 | 12.21 | 1.11 | 1.77 | 1.11 |
| datalink | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.85 | 12.23 | 1.08 | 2.30 | 1.08 |
| tuned | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.73 | 12.16 | 0.98 | 1.66 | 0.98 |
| tuned | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.89 | 12.05 | 1.17 | 2.75 | 1.17 |
| datalink | 100 | 256 | 100 | 1 | True | False | 250/400 | 50 | 100 → 200 | 50.00 | 27.28 | 28.55 | 4.19 | 8.38 | 0.84 |
| datalink | 100 | 256 | 100 | 2 | True | False | 251/400 | 50 | 99 → 199 | 50.25 | 27.54 | 27.93 | 4.00 | 6.37 | 0.80 |
| tuned | 100 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 22.74 | 23.17 | 4.41 | 8.47 | 0.44 |
| tuned | 100 | 256 | 100 | 2 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 23.09 | 23.66 | 4.21 | 6.01 | 0.42 |
| datalink | 1000 | 256 | 1000 | 1 | True | False | 250/4000 | 50 | 1900 → 3800 | 50.00 | 166.70 | 175.04 | 10.02 | 18.85 | 2.00 |
| datalink | 1000 | 256 | 1000 | 2 | True | False | 250/4000 | 49 | 1899 → 3799 | 50.25 | 162.37 | 162.93 | 8.87 | 12.03 | 1.76 |
| tuned | 1000 | 256 | 1000 | 1 | True | True | 4000/4000 | 0 | 0 → 0 | 1000.00 | 160.19 | 172.14 | 14.27 | 20.02 | 0.14 |
| tuned | 1000 | 256 | 1000 | 2 | True | True | 4000/4000 | 50 | 0 → 50 | 987.50 | 165.54 | 166.13 | 14.25 | 18.49 | 0.14 |

## One hot mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 12.74 | 13.14 | 1.05 | 1.89 | 1.05 |
| datalink | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 13.48 | 14.05 | 3.78 | 5.72 | 0.76 |
| datalink | 1 | 256 | 100 | 1 | True | False | 251/400 | 50 | 99 → 199 | 50.25 | 14.07 | 14.59 | 4.46 | 6.65 | 0.89 |
| datalink | 1 | 256 | 75 | 1 | True | False | 251/300 | 50 | 49 → 99 | 50.25 | 13.81 | 14.35 | 4.28 | 6.38 | 0.85 |
| datalink | 1 | 256 | 62 | 1 | True | True | 248/248 | 47 | 24 → 47 | 50.25 | 13.89 | 14.47 | 4.15 | 6.29 | 0.83 |
| datalink | 1 | 256 | 68 | 1 | True | False | 251/272 | 50 | 35 → 71 | 50.25 | 13.78 | 14.75 | 3.75 | 6.16 | 0.75 |
| datalink | 1 | 256 | 68 | 2 | True | False | 251/272 | 50 | 35 → 71 | 50.25 | 13.70 | 14.52 | 4.10 | 7.25 | 0.81 |
| datalink | 1 | 256 | 62 | 2 | True | True | 248/248 | 48 | 24 → 48 | 50.00 | 14.31 | 15.00 | 3.89 | 5.87 | 0.78 |
| tuned | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 14.24 | 14.56 | 1.06 | 1.63 | 1.06 |
| tuned | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 14.82 | 15.35 | 3.55 | 5.18 | 0.71 |
| tuned | 1 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 14.62 | 15.14 | 4.62 | 6.57 | 0.46 |
| tuned | 1 | 256 | 500 | 1 | True | True | 2000/2000 | 0 | 0 → 0 | 500.00 | 15.59 | 16.28 | 9.51 | 12.33 | 0.19 |
| tuned | 1 | 256 | 1000 | 1 | True | True | 4000/4000 | 0 | 0 → 0 | 1000.00 | 15.77 | 16.58 | 12.80 | 15.51 | 0.13 |
| tuned | 1 | 256 | 5000 | 1 | True | False | 7162/20000 | 1786 | 7268 → 14624 | 1344.00 | 18.18 | 19.53 | 38.55 | 43.69 | 0.29 |
| tuned | 1 | 256 | 3000 | 1 | True | False | 7846/12000 | 1790 | 2895 → 5944 | 1514.00 | 20.25 | 21.59 | 27.90 | 30.36 | 0.18 |
| tuned | 1 | 256 | 2000 | 1 | True | True | 8000/8000 | 1655 | 832 → 1655 | 1586.25 | 17.46 | 19.74 | 22.93 | 24.17 | 0.14 |
| tuned | 1 | 256 | 2500 | 1 | True | False | 7823/10000 | 1849 | 2072 → 4026 | 1493.50 | 18.04 | 19.49 | 26.39 | 27.93 | 0.18 |
| tuned | 1 | 256 | 2500 | 2 | True | False | 7893/10000 | 1732 | 1804 → 3839 | 1540.25 | 17.90 | 19.47 | 25.79 | 27.06 | 0.17 |
| tuned | 1 | 256 | 2000 | 2 | True | True | 8000/8000 | 1527 | 812 → 1527 | 1618.25 | 17.34 | 18.44 | 23.09 | 23.91 | 0.14 |

## MQTT at ten updates per second

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.35 | 11.73 | 0.90 | 1.92 | 0.90 |
| datalink | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.32 | 13.11 | 1.65 | 2.93 | 1.65 |
| datalink | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.91 | 12.53 | 0.89 | 1.82 | 0.89 |
| datalink | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.53 | 13.54 | 1.93 | 3.78 | 1.93 |
| datalink | 1 | 256 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.59 | 12.91 | 0.95 | 1.78 | 0.95 |
| datalink | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 13.17 | 13.92 | 2.06 | 4.25 | 2.06 |
| tuned | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.53 | 12.16 | 1.13 | 1.76 | 1.13 |
| tuned | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.04 | 12.43 | 2.02 | 4.28 | 2.02 |
| tuned | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.64 | 12.46 | 0.91 | 1.58 | 0.91 |
| tuned | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.74 | 14.31 | 1.84 | 4.27 | 1.84 |
| tuned | 1 | 256 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 13.80 | 14.10 | 1.15 | 2.03 | 1.15 |
| tuned | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 14.51 | 15.36 | 2.12 | 3.72 | 2.12 |
