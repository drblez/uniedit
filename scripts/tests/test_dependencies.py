"""Переносимость контроля исходников между Linux и Windows/Wine."""

import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
import subprocess
import tarfile
from unittest.mock import patch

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

    def test_local_patch_checks_source_patch_and_reused_tree(self):
        """Локальное исправление применяется точно; изменение patch/source не принимается."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "source"
            source.mkdir()
            (source / "code.cpp").write_bytes(b"old\n")
            archive = root / "source.tar"
            with tarfile.open(archive, "w") as bundle:
                bundle.add(source, arcname="source")
            diff = root / "fix.diff"
            diff.write_bytes(b"--- a/code.cpp\n+++ b/code.cpp\n@@ -1 +1 @@\n-old\n+new\n")
            local = {"file": "fix.diff", "sha256": DEPENDENCIES.sha256(diff),
                     "source_file": "code.cpp", "original_source_sha256": hashlib.sha256(b"old\n").hexdigest()}
            component = {"name": "fixture", "archive": {"sha256": DEPENDENCIES.sha256(archive)},
                         "source_prefix": "source", "local_patches": [local]}
            destination = root / "prepared"
            with patch.object(DEPENDENCIES, "ROOT", root):
                record = DEPENDENCIES.prepare(component, archive, destination, {}, None)
                self.assertEqual((destination / "code.cpp").read_bytes(), b"new\n")
                self.assertEqual(record["patches"], [{"file": "fix.diff", "sha256": local["sha256"]}])
                self.assertEqual(DEPENDENCIES.prepare(component, archive, destination, {"fixture": record}, None), record)
                local["original_source_sha256"] = "0" * 64
                with self.assertRaisesRegex(ValueError, "Исходник не соответствует"):
                    DEPENDENCIES.prepare(component, archive, root / "rejected", {}, None)
                diff.write_bytes(b"modified\n")
                with self.assertRaisesRegex(ValueError, "Изменено локальное исправление"):
                    DEPENDENCIES.prepare(component, archive, destination, {"fixture": record}, None)

    def test_native_components_do_not_require_qt_archives(self):
        """Подготовка Scintilla и Lexilla работает без архивов Qt и CMake."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            cache = root / "downloads"
            cache.mkdir()
            components = []
            for name, version in [("scintilla", "5.6.9"), ("lexilla", "5.5.5")]:
                source = root / name
                source.mkdir()
                (source / "version.txt").write_text(version.replace(".", ""))
                archive = cache / (name + ".tgz")
                with tarfile.open(archive, "w:gz") as bundle:
                    bundle.add(source, arcname=name)
                components.append({"name": name, "version": version, "source_prefix": name,
                                   "archive": {"filename": archive.name, "sha256": DEPENDENCIES.sha256(archive)}})
            components += [{"name": name} for name in ["qtbase", "qt5compat", "qt5compat-security-patch"]]
            (root / "third_party").mkdir()
            (root / "third_party/manifest.json").write_text(json.dumps({"schema": 1, "components": components}))
            lock = root / "build/deps/source-lock.json"
            with patch.object(DEPENDENCIES, "ROOT", root), patch.object(DEPENDENCIES, "CACHE", cache), \
                 patch.object(DEPENDENCIES, "LOCK", lock), \
                 patch.object(DEPENDENCIES.sys, "argv", ["prepare-deps.py", "--components", "scintilla", "lexilla"]):
                self.assertEqual(DEPENDENCIES.main(), 0)
            self.assertEqual(set(json.loads(lock.read_text())), {"scintilla", "lexilla"})
            self.assertEqual((root / "third_party/scintilla/version.txt").read_text(), "569")
            self.assertFalse((root / "build/deps/sources/qtbase").exists())


if __name__ == "__main__":
    unittest.main()
