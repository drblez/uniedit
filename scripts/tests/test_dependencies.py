"""Переносимость контроля исходников между Linux и Windows/Wine."""

import hashlib
import importlib.util
from pathlib import Path
import tempfile
import unittest
import subprocess

# Имя prepare-deps содержит дефис; загружаем модуль непосредственно по пути.
SPEC = importlib.util.spec_from_file_location("prepare_deps", Path(__file__).parents[1] / "prepare-deps.py")
DEPENDENCIES = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(DEPENDENCIES)


class DependencyHashTests(unittest.TestCase):
    """Проверяет единый source lock для имён с регистром и вложенными путями."""

    def test_tree_hash_uses_case_sensitive_component_order_on_every_os(self):
        """Фиксированный digest не зависит от сравнения WindowsPath или PosixPath."""
        names = ["Zeta.txt", "alpha.txt", "part/child.txt", "part.txt"]
        expected = hashlib.sha256()
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            for name in reversed(names):
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_bytes(name.encode())
            for name in names:
                expected.update(name.encode() + b"\0" + hashlib.sha256(name.encode()).digest() + b"\0")
            self.assertEqual(DEPENDENCIES.tree_hash(root), expected.hexdigest())

    def test_git_patch_inside_outer_checkout_does_not_silently_skip_source(self):
        """Diff изменяет только staging-файл даже внутри другого Git checkout."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            subprocess.run(["git", "init", "-q", str(root)], check=True)
            source = root / "staging/source"
            source.mkdir(parents=True)
            (root / "code.cpp").write_bytes(b"outer\n")
            (source / "code.cpp").write_bytes(b"// context\nold\n")
            data = (b"diff --git a/code.cpp b/code.cpp\n--- a/code.cpp\n+++ b/code.cpp\n"
                    b"@@ -1,2 +1,2 @@\n // context\n-old\n+new\n")
            DEPENDENCIES._apply_git_patch(data, source)
            self.assertEqual((source / "code.cpp").read_bytes(), b"// context\nnew\n")
            self.assertEqual((root / "code.cpp").read_bytes(), b"outer\n")


if __name__ == "__main__":
    unittest.main()
