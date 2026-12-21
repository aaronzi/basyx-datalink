# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import unittest

from report import summarize


def samples():
    return [dict(system=system, trial=1, bytes=256, seq=i,
                 elapsed_ns=i * 100_000_000, phase="warmup" if i < 10 else "measure",
                 events=1, latency_ns=(i + 1) * 1_000_000, late_ns=0)
            for system in ("datalink", "camel", "nodered", "patch") for i in range(30)]


class TestReport(unittest.TestCase):
    def test_warmup_and_nearest_rank(self):
        result = list(summarize(samples(), quick=True))
        self.assertEqual(result[0], ["datalink", 256, 20, 20, 0, "20.50", "29.00", "0.00", "20.50"])

    def test_missing_and_repeated_events(self):
        rows = samples()
        rows[10].update(events=0, latency_ns="")
        rows[11].update(events=2)
        result = list(summarize(rows, quick=True))
        self.assertEqual(result[0][2:7], [20, 19, 1, "21.00", "30.00"])

    def test_no_matches_keeps_other_systems(self):
        rows = samples()
        for row in rows[10:30]:
            row.update(events=0, latency_ns="")
        result = list(summarize(rows, quick=True))
        self.assertEqual(result[0][2:], [20, 0, 0, "-", "-", "0.00", "-"])
        self.assertEqual([r[3] for r in result[1:]], [20, 20, 20])

    def test_back_to_back_sizes(self):
        rows = samples()
        rows[0].update(seq=149, phase="measure")
        rows[1].update(seq=150, bytes=16384)
        with self.assertRaisesRegex(ValueError, "send interval"):
            list(summarize(rows[:2]))

    def test_partial_or_duplicate_input(self):
        rows = samples()
        for invalid in [rows[:-1], rows + rows[:1]]:
            with self.assertRaises(ValueError):
                list(summarize(invalid, quick=True))


if __name__ == "__main__":
    unittest.main()
