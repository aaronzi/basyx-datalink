# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import unittest

from soak_control import NS, outages, summarize


class Soak(unittest.TestCase):
    def report(self, heap=100, goroutines=50, working=100, correct=1000):
        """Eight hours, with the given values in the last two."""
        rows = [{"kind": "start", "at": 0}]
        samples, workers = [], []
        for minute in range(480):
            late, at = minute >= 360, minute * 60 * NS
            warm = minute < 120  # must not count
            rows.append(
                {
                    "kind": "metrics",
                    "at": at,
                    "go_memstats_next_gc_bytes": 1 if warm else heap if late else 100,
                    "go_goroutines": goroutines if late else 50,
                    "process_resident_memory_bytes": 100,
                }
            )
            samples.append({"at": at, "working": working if late else 100})
            workers.append({"at": at, "count": 0, "resident": 0})
        rows.append({"kind": "end", "at": 480 * 60 * NS, "correct": correct})
        return summarize(rows, samples, workers, 0)

    def test_growth(self):
        self.assertEqual(self.report(heap=105)["result"], "pass")
        self.assertEqual(self.report(heap=106)["first_unmet"], "live heap")
        self.assertEqual(self.report(goroutines=53)["first_unmet"], "goroutines")
        self.assertEqual(self.report(correct=999)["first_unmet"], "final values")
        grown = self.report(working=120)
        self.assertEqual((grown["result"], grown["investigate"]), ("pass", ["working"]))

    def test_outages_leave_time_to_recover(self):
        plan = outages(8 * 3600)
        self.assertEqual(plan[:2], [(600, "repository"), (1200, "mosquitto")])
        self.assertLess(plan[-1][0], 8 * 3600 - 600)
        self.assertEqual(outages(480), [(120, "repository"), (240, "mosquitto")])
