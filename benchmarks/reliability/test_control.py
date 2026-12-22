# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import unittest

from control import NS, summarize


class Reporting(unittest.TestCase):
    def test_windows_and_thresholds(self):
        rows = [
            {
                "kind": "trial",
                "start": 0,
                "end": 3600 * NS,
                "scheduled": 3600000,
                "success": 3596400,
                "valid": True,
                "foreign": 0,
            },
            {"kind": "final", "correct": 1000, "recovery_ns": None},
        ]
        for at, pending in [(1, 0), (3001, 1)]:
            rows.append(
                {
                    "kind": "metrics",
                    "at": at * NS,
                    "writes_pending": pending,
                    "queue_pending": 0,
                    "queue_oldest_seconds": 0,
                    "writes_oldest_seconds": at,
                    "queue_overflows_total": 0,
                }
            )
        data = [
            {"at": i * NS, "cpu": i * NS // 2, "working": 100 if i < 600 else 111}
            for i in [1, 2, 3001, 3002]
        ]

        def report():
            return summarize(rows, data, 0, "hour", True, 10000)

        self.assertEqual(report()["result"], "pass")
        self.assertEqual(report()["investigate"], ["working", "pending"])
        self.assertEqual(report()["windows"][1]["cpu"], 0.5)
        self.assertEqual(report()["windows"][1]["writer_age_s"], 3001)
        rows[0]["success"] -= 1
        self.assertEqual(report()["first_unmet"], "delivery")
        rows[0]["valid"] = False
        self.assertEqual(report()["result"], "inconclusive")

    def test_outage(self):
        rows = [
            {"kind": "trial", "valid": True, "foreign": 0},
            {"kind": "final", "correct": 1000, "recovery_ns": 60 * NS},
            {"kind": "metrics", "queue_pending": 8000, "queue_overflows_total": 10},
        ]

        def report():
            return summarize(rows, [], 0, "repository", True, 10000)

        self.assertEqual(report()["result"], "pass")
        rows[1]["recovery_ns"] += 1
        self.assertEqual(report()["first_unmet"], "recovery")
        rows[2]["queue_pending"] += 1
        self.assertEqual(report()["first_unmet"], "queue bound")
