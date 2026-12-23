# SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
# SPDX-License-Identifier: MIT

import json
import os
import subprocess
import tempfile
import time
import unittest
from pathlib import Path
from unittest import mock

from soak_control import NS, guarded, outages, summarize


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

    def test_crash_keeps_the_evidence(self):
        state = {"Running": False, "ExitCode": 137, "OOMKilled": True}
        container = [{"Image": "sha256:1", "RestartCount": 0, "State": state}]
        run = mock.Mock()
        run.compose.return_value = "id"
        run.monitor.side_effect = KeyError("usage")  # Docker's answer after a crash
        driver = mock.MagicMock()
        process = driver.return_value.__enter__.return_value

        def output():
            yield '{"kind": "start"}'
            for _ in range(500):  # until the monitor has failed
                time.sleep(0.01)
                yield '{"kind": "metrics"}'

        process.stdout = output()
        logs = mock.Mock(stderr="the last words")
        with tempfile.TemporaryDirectory() as d:
            out = Path(d)
            self.addCleanup(os.chdir, os.getcwd())
            os.chdir(d)
            Path("datalink.yaml").write_text("")
            with (
                mock.patch.dict("sys.modules", run=run),
                mock.patch.object(
                    subprocess, "check_output", return_value=json.dumps(container)
                ),
                mock.patch.object(subprocess, "Popen", driver),
                mock.patch.object(subprocess, "run", return_value=logs),
                self.assertRaises(RuntimeError),
            ):
                guarded(out, "steady", 1)
            process.kill.assert_called_once()
            self.assertEqual((out / "datalink.log").read_text(), "the last words")
            summary = json.loads((out / "summary.json").read_text())
            self.assertEqual(summary["result"], "fail")
            self.assertIn("exit code 137, OOM True", summary["error"])

    def test_outages_leave_time_to_recover(self):
        plan = outages(8 * 3600)
        self.assertEqual(plan[:2], [(600, "repository"), (1200, "mosquitto")])
        self.assertLess(plan[-1][0], 8 * 3600 - 600)
        self.assertEqual(outages(480), [(120, "repository"), (240, "mosquitto")])
