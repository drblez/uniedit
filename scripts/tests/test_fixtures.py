"""Проверки воспроизводимости, отказов и координат контрольных данных."""

import io
import json
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))

from fixture_data import generate, verify, write_repeated


class FixtureTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def test_repeated_generation_has_identical_manifest(self):
        first = generate(self.root / "one", "small")
        second = generate(self.root / "two", "small")
        self.assertEqual(first, second)
        self.assertEqual(verify(self.root / "one")["status"], "PASS")

    def test_jsonl_error_uses_original_third_line(self):
        generate(self.root, "small")
        lines = (self.root / "structured/invalid-record.jsonl").read_bytes().splitlines()
        self.assertEqual(lines[:2], [b"", b""])
        with self.assertRaises(json.JSONDecodeError):
            json.loads(lines[2])

    def test_changed_file_is_rejected(self):
        generate(self.root, "small")
        (self.root / "small/mixed-eol.txt").write_bytes(b"incorrect")
        with self.assertRaises(ValueError):
            verify(self.root)

    def test_symlink_does_not_escape_fixture_directory(self):
        generate(self.root, "small")
        target = self.root / "small/mixed-eol.txt"
        target.unlink()
        try:
            target.symlink_to(self.root / "small/empty.txt")
        except OSError as exc:
            self.skipTest(f"Создание ссылок недоступно: {exc}")
        with self.assertRaises(ValueError):
            verify(self.root)

    def test_existing_output_is_never_overwritten(self):
        sentinel = self.root / "user.txt"
        sentinel.write_bytes(b"keep")
        with self.assertRaises(FileExistsError):
            generate(self.root, "small")
        self.assertEqual(sentinel.read_bytes(), b"keep")

    def test_short_write_is_reported(self):
        import hashlib

        class ShortWriter(io.BytesIO):
            def write(self, data):
                return super().write(data[:-1])

        with self.assertRaises(OSError):
            write_repeated(ShortWriter(), hashlib.sha256(), b"example", 1)

    def test_empty_manifest_cannot_report_success(self):
        (self.root / "manifest.json").write_text(
            json.dumps({"schema": 1, "profile": "acceptance", "files": []}), encoding="utf-8"
        )
        with self.assertRaises(ValueError):
            verify(self.root)

    def test_duplicate_manifest_entry_is_rejected(self):
        manifest = generate(self.root, "small")
        manifest["files"].append(manifest["files"][0])
        (self.root / "manifest.json").write_text(json.dumps(manifest), encoding="utf-8")
        with self.assertRaises(ValueError):
            verify(self.root)


if __name__ == "__main__":
    unittest.main()
