# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import unittest
from contextlib import redirect_stdout
from io import StringIO
from pathlib import Path
from unittest.mock import patch

from report import latency, limits, report, usage
from scalability.drain import check_quiet, drain
from shared.observe import NS, match, split_responses, summarize
from throughput.sweep import sweep


class ObservationTests(unittest.TestCase):
    def test_published_baseline(self):
        base = Path(__file__).parent / "results" / "0.3.0"
        with redirect_stdout(StringIO()) as rendered:
            report(base)
        self.assertEqual(rendered.getvalue(), (base / "summary.md").read_text())

    @patch("scalability.drain.time.sleep")
    def test_end_of_grace_period(self, _sleep):
        sent = {("A", "1"): 0, ("A", "2"): 1}
        batch = [
            {"Path": "A", "Value": str(i + 1), "At": 5 * NS + i, "Status": 204}
            for i in range(2)
        ]
        window, tail = split_responses(batch, 4 * NS)
        self.assertEqual(window, batch[:1])
        self.assertEqual(summarize(sent, window, 0, 4 * NS)["success"], 1)
        result = drain(sent, window, list, True, tail)
        self.assertEqual((result["extra"], result["missing"]), (1, 0))

    @patch("scalability.drain.time.sleep")
    def test_reject_stale_responses(self, _sleep):
        sent = {("A", "current"): 0}
        for status in (204, 500):
            stale = [{"Path": "A", "Value": "old", "At": 1, "Status": status}]
            self.assertEqual(match(sent, stale, 2)[1]["foreign"], 1)
            batches = iter([stale, []])
            with self.assertRaises(RuntimeError):
                drain(sent, [], batches.__next__, False)
            with self.assertRaises(RuntimeError):
                check_quiet(stale)
        failed = [{"Path": "A", "Value": "current", "At": 1, "Status": 500}]
        stats = match(sent, failed, 2)[1]
        self.assertEqual(
            (stats["errors"], stats["foreign"], stats["success"]), (1, 0, 0)
        )

    def test_exact_value_path_and_first_success(self):
        sent = {("A", "1"): 1, ("A", "2"): 2}

        def write(at, value="1", status=204, path="A"):
            return {"Path": path, "Value": value, "At": at, "Status": status}

        rows = [
            write(3, status=500),
            write(11),
            write(5),
            write(6, path="B"),
            write(12, "2"),
        ]
        first, stats = match(sent, rows, 10)
        self.assertEqual(first, {("A", "1"): 5, ("A", "2"): 12})
        self.assertEqual(
            stats, {"success": 2, "late": 1, "errors": 1, "duplicates": 1, "foreign": 1}
        )
        r = summarize(sent, rows, 0, 10)
        self.assertEqual((r["mid_pending"], r["end_pending"]), (1, 1))

    @patch("scalability.drain.time.sleep")
    def test_stalled_queue_is_not_empty(self, sleep):
        sent = {("A", "1"): 0}
        batches = iter([[], [{"Path": "A", "Value": "1", "Status": 204, "At": 10}], []])
        stats = drain(sent, [], batches.__next__, True)
        self.assertEqual((stats["missing"], stats["extra"]), (0, 1))
        self.assertEqual(sleep.call_count, 3)

    def test_zero_matches(self):
        self.assertEqual(latency([{"start": 10, "ack": ""}]), (0, None, None))
        self.assertEqual(limits([{"valid": False}]), (None, None, None, None))

    def test_growth_gaps_and_invalid_input(self):
        p = {
            "start": 0,
            "end": NS,
            "sent": 1000,
            "success": 1000,
            "late": 0,
            "rate": 1000,
            "valid": True,
            "end_pending": 0,
            "mid_pending": 0,
        }
        self.assertEqual(
            limits([p, dict(p, valid=False, rate=5000)]), (1000, 1000, None, 1000)
        )
        q = dict(p, success=999, mid_pending=1, end_pending=1)
        self.assertEqual(limits([p, q]), (None, 1000, 1000, 1000))
        self.assertEqual(
            limits([dict(q, end_pending=2, late=1)]), (None, None, 1000, 998)
        )

    def test_refine_then_repeat(self):
        rates = []

        def point(work, rate, duration, size, trial):
            rates.append((rate, trial))
            return True, 1 if rate <= 60 else 0.5

        sweep(point, 4)
        self.assertEqual(rates[-2:], [(62, 2), (56, 2)])

    def test_resource_units(self):
        counters = [
            {"at": 0, "cpu": 5, "working": 2**20},
            {"at": NS, "cpu": NS + 5, "working": 3 * 2**20},
        ]
        window = {"start": 0, "end": NS, "success": 11, "late": 1}
        self.assertEqual(usage(counters, window), (2, 3, 100, 100, 100))
        with self.assertRaises(ValueError):
            usage(counters[:1], window)


if __name__ == "__main__":
    unittest.main()
