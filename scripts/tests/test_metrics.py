"""Проверяем состав дерева RSS и запрет ложных результатов приёмки."""

import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from metrics import descendants, linux_snapshot, ui_summary


class MetricsTests(unittest.TestCase):
    def test_parent_children_and_grandchildren_are_counted(self):
        self.assertEqual(descendants(10, {1: 0, 10: 1, 11: 10, 12: 11, 20: 1}), {10, 11, 12})

    def test_missing_parent_is_not_zero_rss_success(self):
        with self.assertRaises(ProcessLookupError):
            descendants(99, {10: 1})

    def test_linux_rss_is_sum_not_only_gui(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            for pid, parent, rss in [(10, 1, 100), (11, 10, 200), (12, 11, 300), (20, 1, 999)]:
                directory = root / str(pid)
                directory.mkdir()
                (directory / "stat").write_text(f"{pid} (name with ) and spaces) S {parent} 0 0")
                (directory / "status").write_text(f"VmRSS:\t{rss} kB\n")
            sample = linux_snapshot(10, root)
            self.assertEqual(sample["rss_bytes"], 600 * 1024)
            self.assertEqual(sample["pids"], [10, 11, 12])

    def test_p95_uses_at_least_one_hundred_raw_samples(self):
        result = ui_summary([1.0] * 95 + [200.0] * 5)
        self.assertEqual(result["p95_ms"], 1.0)
        self.assertEqual(result["max_ms"], 200.0)
        with self.assertRaises(ValueError):
            ui_summary([1.0] * 99)
        with self.assertRaises(ValueError):
            ui_summary([float("nan")] * 100)

    def test_unimplemented_suite_is_not_pass(self):
        with tempfile.TemporaryDirectory() as temp:
            report = Path(temp) / "result.json"
            result = subprocess.run([sys.executable, str(Path(__file__).parents[1] / "acceptance.py"),
                                     "--build", temp, "--fixtures", temp, "--suite", "missing_fixture_suite",
                                     "--report", str(report)], capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 2)
            self.assertEqual(json.loads(report.read_text())["status"], "NOT_RUN")


if __name__ == "__main__":
    unittest.main()
