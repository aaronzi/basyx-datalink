<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# BaSyx Go benchmark results

A dash means no qualifying observation. The patch rows measure the repository container.

## Latency in milliseconds

| Path | Protocol | MQTT bytes | Matched | Median | p95 | Trial medians |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | mqtt | 256 | 90/90 | 5.02 | 9.09 | 5.55, 5.71, 3.54 |
| datalink | mqtt | 16384 | 90/90 | 8.20 | 11.59 | 9.58, 8.10, 7.52 |
| tuned | mqtt | 256 | 90/90 | 6.43 | 9.46 | 6.53, 6.47, 6.01 |
| tuned | mqtt | 16384 | 90/90 | 6.35 | 11.25 | 8.14, 6.32, 5.55 |
| datalink | http | — | 90/90 | 60.77 | 115.42 | 49.13, 64.62, 64.47 |
| datalink | modbus | — | 90/90 | 68.25 | 118.81 | 64.27, 84.50, 65.78 |
| datalink | opcua | — | 90/90 | 63.68 | 108.30 | 65.17, 63.62, 63.34 |
| datalink | snmp | — | 90/90 | 87.69 | 138.66 | 93.02, 86.62, 86.93 |
| datalink | mtconnect | — | 90/90 | 88.18 | 121.18 | 88.85, 89.42, 84.27 |
| datalink | iolink | — | 90/90 | 72.29 | 113.24 | 68.19, 70.08, 75.30 |
| datalink | s7 | — | 90/90 | 74.57 | 122.96 | 81.34, 81.59, 65.71 |
| datalink | enip | — | 90/90 | 79.95 | 121.93 | 78.97, 79.71, 82.02 |
| datalink | bacnet | — | 90/90 | 71.30 | 126.42 | 70.13, 75.63, 72.73 |
| datalink | can | — | 90/90 | 3.76 | 11.06 | 3.29, 4.63, 3.26 |
| datalink | sparkplug | — | 90/90 | 15.28 | 35.90 | 15.28, 18.88, 13.73 |

## One hot mapping in updates per second

| Path | 100% in any valid trial | 100% in all valid trials | ≥99.9% and flat or falling pending count | First gap | Peak confirmed/s | Input-limited trials |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | 62 | 62 | 50 | 68 | 50.25 | 0 |
| tuned | 2000 | 2000 | 500 | 2500 | 1624.00 | 0 |

## Late arrivals after the observation window

| Path | Mappings | Work | Rate | Trial | Extra distinct | Still missing | HTTP errors through drain |
| --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | hot | 100 | 1 | 149 | 0 | 0 |
| datalink | 1 | hot | 75 | 1 | 50 | 0 | 0 |
| datalink | 1 | hot | 68 | 1 | 22 | 0 | 0 |
| datalink | 1 | hot | 68 | 2 | 22 | 0 | 0 |
| tuned | 1 | hot | 5000 | 1 | 2309 | 9998 | 0 |
| tuned | 1 | hot | 3000 | 1 | 2233 | 2276 | 0 |
| tuned | 1 | hot | 2500 | 1 | 1615 | 0 | 0 |
| tuned | 1 | hot | 2500 | 2 | 2286 | 3 | 0 |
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
| datalink | 1 | 10.66 | 10.66 | 0.00 | 0.00 |
| tuned | 1 | 10.72 | 10.88 | 0.00 | 0.00 |
| datalink | 10 | 10.88 | 10.88 | 0.02 | 0.00 |
| tuned | 10 | 10.89 | 10.89 | 0.00 | 0.00 |
| datalink | 100 | 21.65 | 21.84 | 0.03 | 0.00 |
| tuned | 100 | 21.97 | 22.05 | 0.00 | 0.00 |
| datalink | 1000 | 147.38 | 147.39 | 0.00 | 0.00 |
| tuned | 1000 | 135.27 | 135.42 | 0.00 | 0.00 |

## Memory growth from the smallest to largest configuration

| Container path | Mappings | Warm idle MiB per 1,000 added mappings | Loaded MiB per 1,000 added mappings |
| --- | --- | --- | --- |
| datalink | 1–1000 | 136.86 | 130.58 |
| tuned | 1–1000 | 124.67 | 136.42 |

## One update per second per mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.10 | 11.35 | 0.04 | 0.23 | 0.44 |
| datalink | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.18 | 11.36 | 0.11 | 0.68 | 1.09 |
| tuned | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.11 | 11.40 | 0.10 | 0.63 | 1.04 |
| tuned | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.41 | 11.66 | 0.09 | 0.55 | 0.86 |
| datalink | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.66 | 12.15 | 0.97 | 2.04 | 0.97 |
| datalink | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.84 | 12.71 | 1.09 | 3.80 | 1.09 |
| tuned | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.77 | 12.39 | 0.80 | 1.48 | 0.80 |
| tuned | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.90 | 12.68 | 1.14 | 1.78 | 1.14 |
| datalink | 100 | 256 | 100 | 1 | True | False | 250/400 | 50 | 100 → 200 | 50.00 | 23.48 | 24.32 | 4.91 | 9.22 | 0.98 |
| datalink | 100 | 256 | 100 | 2 | True | False | 251/400 | 50 | 99 → 199 | 50.25 | 23.35 | 24.00 | 4.64 | 7.77 | 0.92 |
| tuned | 100 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 25.87 | 27.33 | 4.43 | 6.33 | 0.44 |
| tuned | 100 | 256 | 100 | 2 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 27.40 | 27.98 | 4.55 | 7.06 | 0.45 |
| datalink | 1000 | 256 | 1000 | 1 | True | False | 250/4000 | 50 | 1900 → 3800 | 50.00 | 148.99 | 150.91 | 11.89 | 23.51 | 2.38 |
| datalink | 1000 | 256 | 1000 | 2 | True | False | 250/4000 | 50 | 1900 → 3800 | 50.00 | 134.19 | 134.56 | 9.22 | 12.31 | 1.84 |
| tuned | 1000 | 256 | 1000 | 1 | True | True | 4000/4000 | 0 | 0 → 0 | 1000.00 | 161.53 | 172.43 | 15.20 | 22.75 | 0.15 |
| tuned | 1000 | 256 | 1000 | 2 | True | True | 4000/4000 | 0 | 0 → 0 | 1000.00 | 133.55 | 165.91 | 14.47 | 24.58 | 0.14 |

## One hot mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 13.99 | 14.32 | 1.04 | 1.98 | 1.04 |
| datalink | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 14.84 | 15.50 | 3.50 | 4.83 | 0.70 |
| datalink | 1 | 256 | 100 | 1 | True | False | 251/400 | 50 | 99 → 199 | 50.25 | 15.22 | 15.86 | 3.09 | 5.42 | 0.61 |
| datalink | 1 | 256 | 75 | 1 | True | False | 250/300 | 50 | 50 → 100 | 50.00 | 14.79 | 15.64 | 3.84 | 5.33 | 0.77 |
| datalink | 1 | 256 | 62 | 1 | True | True | 248/248 | 48 | 24 → 48 | 50.00 | 14.96 | 15.65 | 3.95 | 5.39 | 0.79 |
| datalink | 1 | 256 | 68 | 1 | True | False | 250/272 | 50 | 36 → 72 | 50.00 | 14.88 | 15.43 | 3.87 | 5.43 | 0.77 |
| datalink | 1 | 256 | 68 | 2 | True | False | 250/272 | 50 | 36 → 72 | 50.00 | 14.77 | 15.18 | 3.73 | 5.23 | 0.75 |
| datalink | 1 | 256 | 62 | 2 | True | True | 248/248 | 48 | 24 → 48 | 50.00 | 14.79 | 15.68 | 3.71 | 6.95 | 0.74 |
| tuned | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 13.87 | 14.18 | 1.11 | 1.88 | 1.11 |
| tuned | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 14.45 | 14.93 | 3.23 | 6.07 | 0.65 |
| tuned | 1 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 14.92 | 15.54 | 4.44 | 5.69 | 0.44 |
| tuned | 1 | 256 | 500 | 1 | True | True | 2000/2000 | 0 | 0 → 0 | 500.00 | 15.90 | 16.51 | 8.68 | 10.10 | 0.17 |
| tuned | 1 | 256 | 1000 | 1 | True | True | 4000/4000 | 1 | 0 → 1 | 999.75 | 16.01 | 16.71 | 13.14 | 15.14 | 0.13 |
| tuned | 1 | 256 | 5000 | 1 | True | False | 7693/20000 | 1787 | 7066 → 14094 | 1476.50 | 17.77 | 18.96 | 36.98 | 39.48 | 0.25 |
| tuned | 1 | 256 | 3000 | 1 | True | False | 7491/12000 | 1863 | 3109 → 6372 | 1407.00 | 19.64 | 21.41 | 29.15 | 32.13 | 0.21 |
| tuned | 1 | 256 | 2000 | 1 | True | True | 8000/8000 | 1529 | 784 → 1529 | 1617.75 | 18.94 | 20.45 | 22.74 | 24.07 | 0.14 |
| tuned | 1 | 256 | 2500 | 1 | True | False | 8385/10000 | 1889 | 1767 → 3504 | 1624.00 | 19.27 | 20.54 | 25.77 | 27.07 | 0.16 |
| tuned | 1 | 256 | 2500 | 2 | True | False | 7711/10000 | 1809 | 2260 → 4098 | 1475.50 | 19.32 | 20.86 | 26.42 | 29.01 | 0.18 |
| tuned | 1 | 256 | 2000 | 2 | True | True | 8000/8000 | 1536 | 808 → 1536 | 1616.00 | 18.40 | 19.45 | 23.97 | 24.69 | 0.15 |

## MQTT at ten updates per second

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.51 | 11.90 | 0.88 | 1.32 | 0.88 |
| datalink | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.05 | 12.61 | 1.89 | 3.25 | 1.89 |
| datalink | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.11 | 12.49 | 0.93 | 1.58 | 0.93 |
| datalink | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.94 | 12.18 | 1.87 | 3.60 | 1.87 |
| datalink | 1 | 256 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.66 | 12.00 | 0.73 | 1.84 | 0.73 |
| datalink | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.98 | 14.38 | 1.94 | 4.18 | 1.94 |
| tuned | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.31 | 11.46 | 0.94 | 1.36 | 0.94 |
| tuned | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 13.24 | 14.46 | 1.91 | 4.92 | 1.91 |
| tuned | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 13.73 | 14.02 | 0.91 | 1.48 | 0.91 |
| tuned | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 13.90 | 14.65 | 1.66 | 3.31 | 1.66 |
| tuned | 1 | 256 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 14.19 | 14.54 | 1.01 | 1.45 | 1.01 |
| tuned | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 14.41 | 15.25 | 1.76 | 3.90 | 1.76 |
