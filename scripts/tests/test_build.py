"""Контракт сборки: отклонение неверного SDK/kit и безопасное окружение."""

import hashlib
import importlib.util
import json
from pathlib import Path
import platform
import shlex
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

module_spec = importlib.util.spec_from_file_location("uniedit_build", Path(__file__).parents[1] / "build.py")
build = importlib.util.module_from_spec(module_spec)
module_spec.loader.exec_module(build)


class KitTests(unittest.TestCase):
    def test_msvc_qt_cannot_be_mixed_with_mingw(self):
        with self.assertRaises(ValueError):
            build.validate_kit("win32-msvc", "x86_64-w64-mingw32", "x86_64-w64-mingw32", "13.1.0", "Windows")

    def test_wrong_mingw_version_and_targets_are_rejected(self):
        with self.assertRaises(ValueError):
            build.validate_kit("win32-g++", "x86_64-w64-mingw32", "x86_64-w64-mingw32", "14.2.0", "Windows")
        with self.assertRaises(ValueError):
            build.validate_kit("linux-g++", "aarch64-linux-gnu", "x86_64-linux-gnu", "13.3.0", "Linux")

    def test_supported_kit_is_accepted(self):
        build.validate_kit("win32-g++", "x86_64-w64-mingw32", "x86_64-w64-mingw32", "13.1.0", "Windows")
        build.validate_kit("linux-g++", "x86_64-linux-gnu", "x86_64-linux-gnu", "13.3.0", "Linux")
        build.validate_kit("macx-clang", "arm64-apple-darwin24", "arm64-apple-darwin24", "16.0.0", "Darwin")

    def test_new_windows_sdk_requires_its_own_compiler(self):
        """Новый SDK принимает свой GCC; смешение со старым kit вызывает отказ."""
        build.validate_kit("win32-g++", "x86_64-w64-mingw32", "x86_64-w64-mingw32", "15.1.0", "Windows", "15.1.0")
        with self.assertRaises(ValueError):
            build.validate_kit("win32-g++", "x86_64-w64-mingw32", "x86_64-w64-mingw32", "13.1.0", "Windows", "15.1.0")
        with self.assertRaises(ValueError):
            build.validate_kit("win32-g++", "x86_64-w64-mingw32", "x86_64-w64-mingw32", "15.1.0", "Windows")


class SDKTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        (self.root / "third_party").mkdir()
        components = [{"name": "qtbase", "version": "6.12.0"},
                      {"name": "qt5compat", "archive": {"sha256": "a" * 64}},
                      {"name": "qt5compat-security-patch", "archive": {"sha256": "b" * 64},
                       "apply_order": ["one", "two", "three", "four"]}]
        (self.root / "third_party/manifest.json").write_text(json.dumps({"schema": 1, "components": components}))
        libraries = []
        for module in ["Core", "Gui", "Widgets", "Core5Compat"]:
            path = self.root / (module + ".fixture")
            path.write_bytes(module.encode())
            libraries.append({"module": module, "path": path.name, "sha256": build.digest(path)})
        qmake = self.root / "qmake.fixture"
        qmake.write_bytes(b"SDK test double")
        self.sdk = {"schema": 1, "qt_version": "6.12.0", "host_os": platform.system(),
                    "host_arch": platform.machine(), "libraries": libraries,
                    "qmake": {"path": qmake.name, "sha256": build.digest(qmake)},
                    "manifest_sha256": build.digest(self.root / "third_party/manifest.json"),
                    "source": {"archive_sha256": "a" * 64, "patch_sha256": "b" * 64,
                               "context_sha256": hashlib.sha256(b"{}").hexdigest(),
                               "patches": [{"file": n} for n in components[2]["apply_order"]]}}

    def validate(self):
        (self.root / "third_party/qt-build.json").write_text(json.dumps(self.sdk))
        return build.validate_sdk(self.root)

    def test_complete_sdk_is_accepted(self):
        self.assertEqual(self.validate()["qt_version"], "6.12.0")

    def test_alternative_sdk_does_not_replace_default_inventory(self):
        """Выбор inventory сохраняет основной файл и проверяет хеши библиотек."""
        self.validate()
        alternate = self.root / "wine-sdk.json"
        alternate.write_text(json.dumps(self.sdk))
        original = self.root / "third_party/qt-build.json"
        before = original.read_bytes()
        with patch.dict(build.os.environ, {"UNIEDIT_QT_SDK": str(alternate)}):
            self.assertEqual(build.validate_sdk(self.root), self.sdk)
            (self.root / "Core.fixture").write_bytes(b"wrong library")
            with self.assertRaises(ValueError):
                build.validate_sdk(self.root)
        self.assertEqual(original.read_bytes(), before)

    def test_modified_library_is_rejected(self):
        (self.root / "Core5Compat.fixture").write_bytes(b"unpatched replacement")
        with self.assertRaises(ValueError):
            self.validate()

    def test_missing_patch_cannot_be_hidden_by_qmake_version(self):
        self.sdk["source"]["patches"].pop()
        with self.assertRaises(ValueError):
            self.validate()

    def test_wrong_qt_version_is_rejected(self):
        self.sdk["qt_version"] = "6.11.0"
        with self.assertRaises(ValueError):
            self.validate()

    def test_changed_manifest_requires_new_sdk_provenance(self):
        with (self.root / "third_party/manifest.json").open("a") as stream:
            stream.write("\n")
        with self.assertRaises(ValueError):
            self.validate()


class EnvironmentTests(unittest.TestCase):
    def test_shell_does_not_execute_paths_as_code(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            sentinel = root / "should-not-exist"
            value = "space ' quote $(touch " + str(sentinel) + ") `false` $HOME\nline"
            script = root / "env.sh"
            script.write_text(build.shell_environment({"UNIEDIT_TEST_VALUE": value}, "sh"))
            result = subprocess.run(["bash", "-c", '. "$1"; printf %s "$UNIEDIT_TEST_VALUE"', "test", str(script)],
                                    capture_output=True, text=True, check=True, timeout=5)
            self.assertEqual(result.stdout, value)
            self.assertFalse(sentinel.exists())

    def test_powershell_keeps_single_quote_inside_literal(self):
        script = build.shell_environment({"GOCACHE": "C:\\Folder's cache\\go"}, "powershell")
        self.assertIn("'C:\\Folder''s cache\\go'", script)

    def test_shell_preserves_existing_search_path(self):
        with tempfile.TemporaryDirectory() as temp:
            script = Path(temp) / "env.sh"
            script.write_text(build.shell_environment({"PKG_CONFIG_PATH": "/new path"}, "sh"))
            result = subprocess.run(["bash", "-c", '. "$1"; printf %s "$PKG_CONFIG_PATH"', "test", str(script)],
                                    env={"PKG_CONFIG_PATH": "/existing"}, capture_output=True, text=True, check=True, timeout=5)
            self.assertEqual(result.stdout, "/new path:/existing")

    def test_macos_frameworks_preserve_existing_search_path(self):
        with tempfile.TemporaryDirectory() as temp:
            script = Path(temp) / "env.sh"
            script.write_text(build.shell_environment({"DYLD_FRAMEWORK_PATH": "/new Qt"}, "sh"))
            result = subprocess.run(["bash", "-c", 'export DYLD_FRAMEWORK_PATH=/existing\n. "$1"\nprintf %s "$DYLD_FRAMEWORK_PATH"', "test", str(script)],
                                    capture_output=True,
                                    text=True, check=True, timeout=5)
            self.assertEqual(result.stdout, "/new Qt:/existing")


class MacOSFrameworkTests(unittest.TestCase):
    @unittest.skipUnless(shutil.which("pkg-config"), "Нужен pkg-config")
    def test_framework_flags_keep_paths_with_spaces(self):
        with tempfile.TemporaryDirectory(prefix="uniedit Qt ") as temp:
            output = Path(temp)
            frameworks = output / "Qt libraries"
            sdk = {"core5compat_prefix": str(output / "Qt"), "qt_version": "6.7.3",
                   "frameworks": str(frameworks)}
            build.pkg_config_files(output, sdk)
            result = subprocess.run(["pkg-config", "--cflags", "--libs", "Qt6Widgets", "Qt6Core5Compat", "Qt6Test"],
                                    env={**build.os.environ, "PKG_CONFIG_LIBDIR": str(output / "pkgconfig"),
                                         "PKG_CONFIG_PATH": str(output / "pkgconfig")},
                                    capture_output=True, text=True, check=True, timeout=5)
            flags = shlex.split(result.stdout)
            self.assertIn("-F" + str(frameworks), flags)
            self.assertIn("-I" + str(frameworks / "QtWidgets.framework/Headers"), flags)
            self.assertIn("QtCore5Compat", flags)
            self.assertIn("QtTest", flags)


if __name__ == "__main__":
    unittest.main()
