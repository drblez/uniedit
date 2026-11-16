"""Проверяет gate установщика и неизменяемость опубликованных release assets."""

import hashlib
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch
from unittest.mock import Mock

# CLI-файлы содержат дефис; импортируем без запуска их main.
SCRIPTS = Path(__file__).parents[1]
sys.path.insert(0, str(SCRIPTS))


def _module(name: str):
    """Загружает CLI-модуль для проверки его gate без запуска Windows-инструментов."""
    spec = importlib.util.spec_from_file_location(name, SCRIPTS / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


INSTALLER = _module("build-windows-installer")
PUBLISH = _module("publish-windows-release")
import windows_typing


class InstalledSaveTests(unittest.TestCase):
    """Проверяет ожидание замены сохранённого файла в Windows."""

    def test_access_denied_during_replace_does_not_abort_wait(self):
        """Временный отказ чтения допускается до появления точных байтов."""
        path = Mock()
        path.read_bytes.side_effect = [PermissionError("замена файла"), b"text"]
        with patch.object(windows_typing.time, "sleep"):
            windows_typing._wait_saved(path, b"text")
        self.assertEqual(path.read_bytes.call_count, 2)

    def test_persistent_access_denied_still_fails(self):
        """Постоянный отказ доступа не превращается в успешную проверку."""
        path = Mock()
        path.read_bytes.side_effect = PermissionError("нет доступа")
        with patch.object(windows_typing.time, "monotonic", side_effect=[0, 0, 11]), \
                patch.object(windows_typing.time, "sleep"):
            with self.assertRaisesRegex(ValueError, "Ctrl\\+S"):
                windows_typing._wait_saved(path, b"text")


class InstallerGateTests(unittest.TestCase):
    """Проверяет, что упаковка требует native PASS Go/race/vet и GUI ввода."""

    def test_failed_or_missing_native_check_blocks_installer(self):
        """Неполные/проваленные результаты и чужая версия не допускаются к ISCC."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / "reports").mkdir()
            version = "0.1.0-preview.1"
            compiled = {"status": "PASS", "scope": "application-build", "version": version}
            tests = {"status": "PASS", "scope": "windows-ci", "native_windows": True, "runtime": "PASS",
                     "checks": [{"id": name, "status": "PASS"} for name in ["go-test", "go-race", "go-vet", "qt-typing"]]}
            for name in ["uniedit.exe", "uniedit-worker.exe", "Qt6Core.dll", "Qt6Core5Compat.dll", "platforms/qwindows.dll", "licenses/qt-build.json"]:
                file = root / "bin" / name
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_bytes(b"explicit unit fixture")
            (root / "reports/build.json").write_text(json.dumps(compiled))
            report = root / "reports/windows-ci.json"
            report.write_text(json.dumps(tests))
            INSTALLER._validate_build(root, version)
            for mutation in [dict(status="FAIL"), dict(native_windows=False), dict(checks=tests["checks"][:3])]:
                report.write_text(json.dumps({**tests, **mutation}))
                with self.assertRaises(ValueError):
                    INSTALLER._validate_build(root, version)
            report.write_text(json.dumps(tests))
            with self.assertRaises(ValueError):
                INSTALLER._validate_build(root, "0.1.1")

    def test_semver_cannot_inject_linker_or_filename_options(self):
        """Linker/ISCC получают только числовую версию и безопасный prerelease suffix."""
        for value in ["0.1.0-preview.1", "1.2.3"]:
            self.assertEqual(INSTALLER.builder.validate_version(value), value)
        for value in ["v1.2.3", "1.2", "01.2.3", "1.2.3 -X other=value", "65536.0.0", "1.2.3/../x"]:
            with self.assertRaises(ValueError):
                INSTALLER.builder.validate_version(value)


class ReleaseGateTests(unittest.TestCase):
    """Проверяет соответствие asset digest и запрет перезаписи готового выпуска."""

    def _installer(self, root):
        """Создаёт установщик и отчёт успешных испытаний одного коммита."""
        version = "0.1.0-preview.7.28"
        file = root / ("UniEdit-" + version + "-windows-amd64-setup.exe")
        file.write_bytes(b"explicit installer unit fixture")
        digest = hashlib.sha256(file.read_bytes()).hexdigest()
        file.with_suffix(".exe.sha256").write_text(digest + "  " + file.name + "\n")
        (root / "installer.json").write_text(json.dumps({"status": "PASS", "scope": "windows-installer",
            "install_uninstall": "PASS", "installed_input": "PASS", "installed_open": "PASS",
            "version": version, "installer": file.name, "commit": "abc", "sha256": digest}))
        (root / "RELEASE-NOTES.md").write_text("Описание выпуска", encoding="utf-8")
        return file

    def test_automatic_release_creates_tag_at_tested_commit(self):
        """Выпуск получает версию установщика и точный коммит успешной сборки."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            file = self._installer(root)
            files = [file, file.with_suffix(".exe.sha256")]
            tag = "v0.1.0-preview.7.28"
            uploaded = {"id": 12, "assets": [{"name": p.name, "digest": "sha256:" + PUBLISH.builder.digest(p)} for p in files]}
            with patch.object(sys, "argv", ["publish", "--repo", "owner/repo", "--tag", tag,
                                           "--commit", "abc", "--directory", str(root)]), \
                 patch.object(PUBLISH, "_api", side_effect=[{"sha": "abc"}, None, None,
                     {"id": 12}, uploaded, {"html_url": "https://example.test/release"}]) as api, \
                 patch.object(PUBLISH.subprocess, "run") as upload:
                self.assertEqual(PUBLISH.main(), 0)
                created = api.call_args_list[3]
                self.assertEqual(created.args[1]["tag_name"], tag)
                self.assertEqual(created.args[1]["target_commitish"], "abc")
                self.assertTrue(created.args[1]["draft"])
                self.assertTrue(created.args[1]["prerelease"])
                self.assertFalse(api.call_args_list[-1].args[1]["draft"])
                upload.assert_called_once()

    def test_automatic_release_rejects_tag_for_another_commit(self):
        """Занятый тег не позволяет опубликовать установщик другого коммита."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            self._installer(root)
            with patch.object(sys, "argv", ["publish", "--repo", "owner/repo", "--tag", "v0.1.0-preview.7.28",
                                           "--commit", "abc", "--directory", str(root)]), \
                 patch.object(PUBLISH, "_api", side_effect=[{"sha": "abc"}, {}, {"sha": "other"}]) as api, \
                 patch.object(PUBLISH.subprocess, "run") as upload:
                self.assertEqual(PUBLISH.main(), 1)
                upload.assert_not_called()
                self.assertEqual(api.call_count, 3)

    def test_success_is_checked_in_run_metadata(self):
        """Queued/FAIL/другой SHA не проходят gate, даже если поиск API их вернул."""
        passed = {"id": 1, "head_sha": "abc", "status": "completed", "conclusion": "success", "event": "push"}
        for mutation in [{"head_sha": "other"}, {"status": "in_progress"}, {"conclusion": "failure"}, {"event": "pull_request"}]:
            self.assertIsNone(PUBLISH._successful_run([{**passed, **mutation}], "abc"))
        self.assertEqual(PUBLISH._successful_run([{**passed, "conclusion": "failure"}, passed], "abc"), passed)

    def test_published_asset_mismatch_does_not_upload(self):
        """Отличающиеся опубликованные байты запрещают вызов gh release upload."""
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            version = "0.1.0-preview.1"
            file = root / ("UniEdit-" + version + "-windows-amd64-setup.exe")
            file.write_bytes(b"explicit installer unit fixture")
            digest = hashlib.sha256(file.read_bytes()).hexdigest()
            file.with_suffix(".exe.sha256").write_text(digest + "  " + file.name + "\n")
            (root / "installer.json").write_text(json.dumps({"status": "PASS", "scope": "windows-installer", "install_uninstall": "PASS", "installed_input": "PASS", "installed_open": "PASS",
                "version": version, "installer": file.name, "commit": "abc", "sha256": digest}))
            published = {"draft": False, "assets": [{"name": file.name, "digest": "sha256:other"}]}
            with patch.object(sys, "argv", ["publish", "--repo", "owner/repo", "--tag", "v" + version, "--directory", str(root)]), \
                 patch.object(PUBLISH, "_api", side_effect=[{"sha": "abc"}, {}, published]), \
                 patch.object(PUBLISH.subprocess, "run") as upload:
                self.assertEqual(PUBLISH.main(), 1)
                upload.assert_not_called()


if __name__ == "__main__":
    unittest.main()
