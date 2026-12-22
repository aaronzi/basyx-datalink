<!--
SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
SPDX-License-Identifier: MIT
-->

# BaSyx Go benchmark results

A dash means no qualifying observation. The patch rows measure the repository container.

## Latency in milliseconds

| Path | Protocol | MQTT bytes | Matched | Median | p95 | Trial medians |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | mqtt | 256 | 90/90 | 4.46 | 8.94 | 4.19, 4.69, 4.39 |
| datalink | mqtt | 16384 | 90/90 | 5.13 | 10.12 | 5.89, 5.60, 4.52 |
| tuned | mqtt | 256 | 90/90 | 3.63 | 9.45 | 2.84, 4.63, 3.55 |
| tuned | mqtt | 16384 | 90/90 | 8.12 | 11.58 | 6.31, 8.66, 7.27 |
| datalink | http | — | 90/90 | 82.45 | 118.82 | 86.23, 77.28, 79.91 |
| datalink | modbus | — | 90/90 | 74.48 | 118.48 | 78.46, 73.56, 67.61 |
| datalink | opcua | — | 90/90 | 64.40 | 116.21 | 76.43, 56.09, 62.77 |
| datalink | snmp | — | 90/90 | 79.42 | 140.09 | 92.77, 79.42, 70.33 |
| datalink | mtconnect | — | 90/90 | 103.04 | 122.95 | 105.01, 100.78, 106.02 |
| datalink | iolink | — | 90/90 | 83.71 | 104.87 | 85.53, 81.80, 85.79 |
| datalink | s7 | — | 90/90 | 54.83 | 120.23 | 57.25, 51.46, 55.51 |
| datalink | enip | — | 90/90 | 64.65 | 114.82 | 63.77, 65.27, 63.83 |
| datalink | bacnet | — | 90/90 | 114.47 | 131.39 | 119.50, 113.32, 113.29 |
| datalink | can | — | 90/90 | 3.50 | 9.75 | 3.11, 3.74, 3.57 |
| datalink | sparkplug | — | 90/90 | 18.01 | 32.05 | 18.01, 19.88, 15.41 |

## One hot mapping in updates per second

| Path | 100% in any valid trial | 100% in all valid trials | ≥99.9% and flat or falling pending count | First gap | Peak confirmed/s | Input-limited trials |
| --- | --- | --- | --- | --- | --- | --- |
| datalink | 62 | 62 | 50 | 68 | 50.25 | 0 |
| tuned | 2000 | 2000 | 1000 | 2500 | 1610.25 | 0 |

## Late arrivals after the observation window

| Path | Mappings | Work | Rate | Trial | Extra distinct | Still missing | HTTP errors through drain |
| --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | hot | 100 | 1 | 149 | 0 | 0 |
| datalink | 1 | hot | 75 | 1 | 49 | 0 | 0 |
| datalink | 1 | hot | 68 | 1 | 22 | 0 | 0 |
| datalink | 1 | hot | 68 | 2 | 22 | 0 | 0 |
| tuned | 1 | hot | 5000 | 1 | 2511 | 10450 | 0 |
| tuned | 1 | hot | 3000 | 1 | 2289 | 1839 | 0 |
| tuned | 1 | hot | 2500 | 1 | 2338 | 0 | 0 |
| tuned | 1 | hot | 2500 | 2 | 2321 | 159 | 0 |
| datalink | 100 | scale | 100 | 1 | 150 | 0 | 0 |
| datalink | 100 | scale | 100 | 2 | 151 | 0 | 0 |
| datalink | 1000 | scale | 1000 | 1 | 3750 | 0 | 0 |
| datalink | 1000 | scale | 1000 | 2 | 3749 | 0 | 0 |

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
| datalink | 1 | 10.65 | 10.65 | 0.00 | 0.00 |
| tuned | 1 | 10.82 | 10.92 | 0.02 | 0.00 |
| datalink | 10 | 10.82 | 10.82 | 0.00 | 0.00 |
| tuned | 10 | 8.83 | 8.83 | 0.00 | 0.00 |
| datalink | 100 | 21.35 | 21.35 | 0.03 | 0.00 |
| tuned | 100 | 23.60 | 23.80 | 0.00 | 0.00 |
| datalink | 1000 | 142.19 | 142.20 | 0.00 | 0.00 |
| tuned | 1000 | 132.33 | 132.34 | 0.13 | 0.00 |

## Memory growth from the smallest to largest configuration

| Container path | Mappings | Warm idle MiB per 1,000 added mappings | Loaded MiB per 1,000 added mappings |
| --- | --- | --- | --- |
| datalink | 1–1000 | 131.67 | 130.93 |
| tuned | 1–1000 | 121.63 | 122.21 |

## One update per second per mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.10 | 11.16 | 0.11 | 0.36 | 1.09 |
| datalink | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.10 | 11.39 | 0.07 | 0.39 | 0.70 |
| tuned | 1 | 256 | 1 | 1 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.02 | 11.19 | 0.07 | 0.61 | 0.72 |
| tuned | 1 | 256 | 1 | 2 | True | True | 4/4 | 0 | 0 → 0 | 1.00 | 11.15 | 11.44 | 0.10 | 0.94 | 0.97 |
| datalink | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.86 | 12.34 | 0.91 | 2.54 | 0.91 |
| datalink | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.69 | 12.22 | 0.88 | 2.18 | 0.88 |
| tuned | 10 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 9.60 | 10.12 | 0.98 | 3.50 | 0.98 |
| tuned | 10 | 256 | 10 | 2 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 9.67 | 10.25 | 1.08 | 1.68 | 1.08 |
| datalink | 100 | 256 | 100 | 1 | True | False | 250/400 | 49 | 100 → 199 | 50.25 | 23.27 | 23.88 | 4.55 | 7.83 | 0.91 |
| datalink | 100 | 256 | 100 | 2 | True | False | 249/400 | 48 | 99 → 199 | 50.25 | 22.87 | 23.45 | 3.79 | 8.32 | 0.75 |
| tuned | 100 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 26.34 | 27.65 | 4.52 | 5.55 | 0.45 |
| tuned | 100 | 256 | 100 | 2 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 27.01 | 27.46 | 4.01 | 5.93 | 0.40 |
| datalink | 1000 | 256 | 1000 | 1 | True | False | 250/4000 | 50 | 1900 → 3800 | 50.00 | 144.10 | 144.96 | 11.11 | 19.94 | 2.22 |
| datalink | 1000 | 256 | 1000 | 2 | True | False | 251/4000 | 50 | 1899 → 3799 | 50.25 | 139.69 | 140.45 | 10.20 | 17.95 | 2.03 |
| tuned | 1000 | 256 | 1000 | 1 | True | True | 4000/4000 | 0 | 0 → 0 | 1000.00 | 133.43 | 134.75 | 14.96 | 21.24 | 0.15 |
| tuned | 1000 | 256 | 1000 | 2 | True | True | 4000/4000 | 21 | 1 → 21 | 994.75 | 132.92 | 133.37 | 14.28 | 19.46 | 0.14 |

## One hot mapping

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 11.82 | 12.10 | 0.83 | 1.62 | 0.83 |
| datalink | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 12.15 | 12.67 | 3.11 | 5.12 | 0.62 |
| datalink | 1 | 256 | 100 | 1 | True | False | 251/400 | 50 | 99 → 199 | 50.25 | 12.98 | 13.43 | 3.49 | 6.39 | 0.69 |
| datalink | 1 | 256 | 75 | 1 | True | False | 251/300 | 50 | 49 → 99 | 50.25 | 13.00 | 13.73 | 4.11 | 7.52 | 0.82 |
| datalink | 1 | 256 | 62 | 1 | True | True | 248/248 | 47 | 23 → 47 | 50.25 | 13.12 | 14.05 | 3.50 | 6.22 | 0.70 |
| datalink | 1 | 256 | 68 | 1 | True | False | 250/272 | 50 | 36 → 72 | 50.00 | 13.01 | 13.72 | 3.84 | 5.05 | 0.77 |
| datalink | 1 | 256 | 68 | 2 | True | False | 250/272 | 50 | 36 → 72 | 50.00 | 12.93 | 13.78 | 4.13 | 7.17 | 0.83 |
| datalink | 1 | 256 | 62 | 2 | True | True | 248/248 | 47 | 23 → 47 | 50.25 | 12.92 | 13.80 | 3.63 | 6.37 | 0.72 |
| tuned | 1 | 256 | 10 | 1 | True | True | 40/40 | 0 | 0 → 0 | 10.00 | 12.09 | 12.33 | 0.79 | 1.24 | 0.79 |
| tuned | 1 | 256 | 50 | 1 | True | True | 200/200 | 0 | 0 → 0 | 50.00 | 12.42 | 12.85 | 3.18 | 4.91 | 0.64 |
| tuned | 1 | 256 | 100 | 1 | True | True | 400/400 | 0 | 0 → 0 | 100.00 | 13.06 | 13.49 | 4.09 | 7.14 | 0.41 |
| tuned | 1 | 256 | 500 | 1 | True | True | 2000/2000 | 0 | 0 → 0 | 500.00 | 13.34 | 14.06 | 9.71 | 11.57 | 0.19 |
| tuned | 1 | 256 | 1000 | 1 | True | True | 4000/4000 | 0 | 12 → 0 | 1000.00 | 13.86 | 14.51 | 13.30 | 16.54 | 0.13 |
| tuned | 1 | 256 | 5000 | 1 | True | False | 7039/20000 | 1585 | 7298 → 14546 | 1363.50 | 17.62 | 19.04 | 38.88 | 44.16 | 0.29 |
| tuned | 1 | 256 | 3000 | 1 | True | False | 7872/12000 | 1807 | 2971 → 5935 | 1516.25 | 19.35 | 20.83 | 28.91 | 31.16 | 0.19 |
| tuned | 1 | 256 | 2000 | 1 | True | True | 8000/8000 | 1559 | 785 → 1559 | 1610.25 | 16.47 | 17.40 | 23.82 | 24.69 | 0.15 |
| tuned | 1 | 256 | 2500 | 1 | True | False | 7662/10000 | 1579 | 2039 → 3917 | 1520.75 | 17.20 | 18.75 | 27.46 | 30.12 | 0.18 |
| tuned | 1 | 256 | 2500 | 2 | True | False | 7520/10000 | 1775 | 1964 → 4255 | 1436.25 | 15.38 | 16.77 | 27.41 | 30.71 | 0.19 |
| tuned | 1 | 256 | 2000 | 2 | True | True | 8000/8000 | 1609 | 801 → 1609 | 1597.75 | 14.79 | 15.76 | 24.39 | 25.93 | 0.15 |

## MQTT at ten updates per second

| Path | Mappings | Bytes | Rate | Trial | Input OK | Final GET matches | Distinct | Late | Mid → end pending | Confirmed/s | Mean MiB | Peak MiB | Mean CPU % | p95 CPU % | CPU ms/write |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| datalink | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.55 | 12.15 | 0.69 | 1.42 | 0.69 |
| datalink | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.06 | 12.55 | 1.76 | 3.34 | 1.76 |
| datalink | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.88 | 12.00 | 0.82 | 1.44 | 0.82 |
| datalink | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.90 | 12.26 | 1.72 | 3.38 | 1.72 |
| datalink | 1 | 256 | 10 | 3 | False | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.79 | 12.08 | 0.76 | 1.21 | 0.76 |
| datalink | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.88 | 12.16 | 1.24 | 2.79 | 1.24 |
| tuned | 1 | 256 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.41 | 11.70 | 0.50 | 0.88 | 0.50 |
| tuned | 1 | 16384 | 10 | 1 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.40 | 12.83 | 1.67 | 4.18 | 1.67 |
| tuned | 1 | 256 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 11.74 | 12.01 | 0.83 | 1.14 | 0.83 |
| tuned | 1 | 16384 | 10 | 2 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.32 | 12.73 | 2.46 | 11.71 | 2.46 |
| tuned | 1 | 256 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.23 | 12.52 | 0.73 | 1.74 | 0.73 |
| tuned | 1 | 16384 | 10 | 3 | True | True | 30/30 | 0 | 0 → 0 | 10.00 | 12.25 | 12.57 | 1.65 | 3.53 | 1.65 |
