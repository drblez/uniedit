"""Проверяет отказ при повреждении кэша Windows SDK до запуска установщиков."""

import hashlib
import importlib.util
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

# Установщик импортирует общий build.py так же, как при запуске CLI.
sys.path.insert(0, str(Path(__file__).parents[1]))
SPEC = importlib.util.spec_from_file_location("setup_windows", Path(__file__).parents[1] / "setup-windows.py")
SETUP = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(SETUP)


class WindowsCacheTests(unittest.TestCase):
    """Проверяет целостность повторно используемых SDK-архивов."""

    def test_corrupted_cache_is_rejected_without_running_or_downloading(self):
        """Изменённый архив вызывает ValueError, а не сетевую подмену результата."""
        with tempfile.TemporaryDirectory() as temporary:
            cache = Path(temporary)
            path = cache / "kit.zip"
            path.write_bytes(b"original")
            record = {"filename": path.name, "url": "https://example.invalid/kit.zip",
                      "sha256": hashlib.sha256(b"original").hexdigest()}
            with patch.object(SETUP.urllib.request, "urlopen") as network:
                self.assertEqual(SETUP._download(record, cache), path)
                path.write_bytes(b"changed")
                with self.assertRaisesRegex(ValueError, "Повреждённый кэш"):
                    SETUP._download(record, cache)
                network.assert_not_called()


if __name__ == "__main__":
    unittest.main()
