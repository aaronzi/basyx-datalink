# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import unittest

from hot import COUNT, COUNTERS, NS, PERIOD, match, parse_metrics, summarize


class Ordered(unittest.TestCase):
    def setUp(self):
        sent = [1 + i * PERIOD for i in range(COUNT)]
        self.inp = {
            "kind": "inputs",
            "start": 1,
            "sent": sent,
            "arrivals": sent.copy(),
            "errors": 0,
            "lost": False,
        }
        self.writes = [[i, t + PERIOD, 204] for i, t in enumerate(sent)]
        self.state = dict.fromkeys(COUNTERS, 0)
        self.state.update(
            kind="metrics",
            queue_pending=0,
            writes_pending=0,
            queue_oldest_seconds=0,
            writes_oldest_seconds=0,
        )
        self.rows = [
            self.inp,
            self.state.copy(),
            self.state,
            {"kind": "responses", "writes": self.writes},
            {"kind": "final", "correct": True},
        ]

    def result(self):
        data = [{"at": t, "cpu": t, "working": 42} for t in (1, NS)]
        return summarize(self.rows, data, 0, "queued")

    def test_parallel_responses(self):
        self.rows[3]["peak_in_flight"] = 6
        self.rows.append({"kind": "responses", "writes": [], "peak_in_flight": 0})
        self.writes[:2] = self.writes[1::-1]
        data = [{"at": t, "cpu": t, "working": 42} for t in (1, NS)]
        rows = [r for r in self.rows if r["kind"] != "metrics"]
        result = summarize(rows, data, 0, "nodered")
        self.assertEqual(result["peak_in_flight"], 6)
        self.assertEqual(result["first_unmet"], "order")
        self.assertTrue(result["final"])

    def test_deadlines(self):
        self.writes[-1][1] += NS
        r = self.result()
        self.assertEqual(
            (r["at_end"], r["in_grace"], r["drain_ns"], r["result"]),
            (COUNT - 1, 1, NS, "pass"),
        )
        self.writes[-1][1] += 1
        self.assertEqual(self.result()["first_unmet"], "delivery")
        self.inp["arrivals"][0] = 0
        self.assertEqual(self.result()["result"], "inconclusive")

    def test_order_and_accounting(self):
        self.writes[:2] = self.writes[1::-1]
        self.writes.append(self.writes[1])
        self.writes.append([-1, 1, 204])
        self.writes.append([1, 1, 500])
        self.state["queue_overflows_total"] = 2
        r = self.result()
        self.assertEqual(
            (r["foreign"], r["failed"], r["inversions"], r["repeated"]), (1, 1, 1, 1)
        )
        self.assertEqual(r["counters"]["queue_overflows_total"], 2)

    def test_backlog(self):
        for w in self.writes[40000:]:
            w[1] += 11 * PERIOD
        self.assertEqual(self.result()["first_unmet"], "backlog growth")
        self.state["source_replaced_total"] = 1
        self.assertEqual(self.result()["first_unmet"], "replacement")

    def test_tail_latency(self):
        # Exactly 5% at 50 ms still puts nearest-rank p95 below the limit.
        for w in self.writes:
            w[1] += 48 * PERIOD
        for w in self.writes[-3000:]:
            w[1] += PERIOD
        self.assertEqual(self.result()["result"], "pass")
        self.writes[-3001][1] += PERIOD
        self.assertEqual(self.result()["first_unmet"], "p95 latency")

    def test_p99_including_grace(self):
        for w in self.writes[-600:]:
            w[1] += 99 * PERIOD
        self.assertEqual(self.result()["result"], "pass")
        self.writes[-601][1] += 99 * PERIOD
        self.assertEqual(self.result()["first_unmet"], "p99 latency")

    def test_patch_only(self):
        target = "/x/$value"
        w = {"Value": "a", "Method": "PUT", "Path": target}
        self.assertEqual(match(w, target, {"a": 0}), -1)
        w["Method"] = "PATCH"
        self.assertEqual(match(w, target, {"a": 0}), 0)
        w["Path"] = "/x"
        self.assertEqual(match(w, target, {"a": 0}), -1)

    def test_writer_failure(self):
        metrics = "".join(
            f"datalink_{k} 0\n"
            for k in self.state
            if k != "kind" and k not in ("writes_failed", "writes_refused")
        )
        self.assertEqual(parse_metrics(metrics)["writes_failed"], 0)
        for label in ("failed", "refused"):
            self.state.update(
                parse_metrics(metrics + f'datalink_writes_total{{result="{label}"}} 1')
            )
            self.assertEqual(self.result()["first_unmet"], "writer failure")
