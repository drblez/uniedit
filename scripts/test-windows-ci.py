#!/usr/bin/env python3
"""Проверяет Windows build на runner и сохраняет результаты без скрытых отказов."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys

import build as builder
import package as packager
from windows_runtime import check_runtime

# Checkout и результат CI разделены, чтобы проверки не затрагивали файлы пользователя.
ROOT = Path(__file__).resolve().parents[1]


def _logged_check(name: str, command: list[str], env: dict, reports: Path) -> dict:
    """Выполняет одну проверку, сохраняя её код и JSON test failures в отдельном логе."""
    log = reports / (name + ".log")
    with log.open("wb") as stream:
        result = subprocess.run(command, cwd=ROOT, env=env, stdout=stream, stderr=subprocess.STDOUT)
    item = {"id": name, "status": "PASS" if result.returncode == 0 else "FAIL",
            "exit_code": result.returncode, "log": log.name}
    if "-json" in command:
        failures = []
        for line in log.read_text(encoding="utf-8", errors="replace").splitlines():
            try:
                event = json.loads(line)
            except ValueError:
                continue
            if event.get("Action") == "fail":
                failures.append({"package": event.get("Package"), "test": event.get("Test")})
        item["failures"] = failures
    print(json.dumps(item, ensure_ascii=False), flush=True)
    return item


def _checks(build: Path, reports: Path) -> list[dict]:
    """Выполняет Go тесты, race и vet независимо, записывая каждый код и лог."""
    commands = [("go-test", ["go", "test", "-count=1", "-json", "-timeout=20m", "./..."]),
                ("go-race", ["go", "test", "-count=1", "-race", "-json", "-timeout=20m", "./..."]),
                ("go-vet", ["go", "vet", "./..."]),
                ("qt-typing", ["go", "test", "-tags", "integration", "-count=1", "-json", "-failfast", "-timeout=5m",
                               "-run", "^(TestDesktop(ExternalLaunch|FilesystemReadOnly|OpensCLIAndDropWithRealWorkersAndKeepsTabsAfterFileErrors|TypingKeepsNativeDocument|IMEBurst|ContinuousTypingPaint|CopyRightBackspace|WindowedTypingKeepsPage|ShutdownDuringSaveAsPrompt|QueuedActionsPreserveInputOrder|ClosedTabStaysClosed|PanelVisibilityPersists|WrapPersistsPerTab|LayoutAndPositionPersist|SearchSettingsPersist|BrowseSettingsPersist|ReadOnlyFormatPersists|LegacyDuplicateSession)|TestLuaNative(Base64SelectionAndUndo|FileRunAndUndo|WindowedWholeRoot)|TestJSONNativeFormatValidateQueryUndo|TestXMLNativeFormatQueryAndUndo|TestXMLNativeUnsafeAndXXE|TestStructureJSONLazyPathsNavigationAndStale|TestStructureXMLXPathSharedRoot|TestLanguageSelectionStylesAndRestores|TestLanguageChangeSurvivesPreviousLexerFailure|TestDevelopmentSettingsPersistAndFit)$", "./integration/qt"])]
    env = os.environ.copy()
    env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker.exe"),
               UNIEDIT_TEST_LOCAL_DIR=str(build), QT_QPA_PLATFORM="offscreen",
               QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
    checks = []
    for name, command in commands:
        print("Windows check: " + name, flush=True)
        command_env = env.copy()
        if name == "qt-typing":
            command_env.update(QT_QPA_PLATFORM="windows", UNIEDIT_QT_NATIVE="1")
            for key in ["QT_IM_MODULE", "QT_STYLE_OVERRIDE", "QT_QPA_PLATFORMTHEME"]:
                command_env.pop(key, None)
        item = _logged_check(name, command, command_env, reports)
        if name == "qt-typing":
            profiles = []
            for style in ["windows11", "Fusion"]:
                for percent in [100, 125, 150]:
                    profile_env = command_env.copy()
                    profile_env.update(UNIEDIT_TEST_QT_STYLE=style, QT_SCALE_FACTOR=str(percent / 100))
                    profile_command = command.copy()
                    profile_command[profile_command.index("-run") + 1] = "^TestDesktopTypingKeepsTextOrigin$"
                    profile = _logged_check(f"qt-origin-{style}-{percent}", profile_command, profile_env, reports)
                    profiles.append(profile)
                    if profile["status"] != "PASS":
                        item.update(status="FAIL", exit_code=profile["exit_code"])
            item["origin_profiles"] = profiles
            settings = _logged_check("qt-settings-native", [sys.executable, "scripts/test-native.py", "--build", str(build), "--suite", "settings_audit"], command_env, reports)
            lua = _logged_check("qt-lua-native", [sys.executable, "scripts/test-native.py", "--build", str(build), "--suite", "lua_menu"], command_env, reports)
            item["lua_native"] = lua
            if lua["status"] != "PASS":
                item.update(status="FAIL", exit_code=lua["exit_code"])
            item["settings_native"] = settings
            if settings["status"] != "PASS":
                item.update(status="FAIL", exit_code=settings["exit_code"])
            item["editor_native"] = []
            for suite in ["interface_fonts", "language_menu", "buffer_dpi"]:
                editor = _logged_check("qt-" + suite + "-native", [sys.executable, "scripts/test-native.py", "--build", str(build), "--suite", suite], command_env, reports)
                item["editor_native"].append(editor)
                if editor["status"] != "PASS":
                    item.update(status="FAIL", exit_code=editor["exit_code"])
        checks.append(item)
    return checks


def main() -> int:
    """Запускает проверки и дополняет raw build лицензиями и фактическим отчётом.

    Args:
        Нет; --build задаёт результат scripts/build.py.
    Returns:
        0 при успешном runtime/Go/race/vet; 1 при любом отказе.
        Результат не подменяет полный quality gate scripts/check.py.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    args = parser.parse_args()
    build = args.build.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"status": "FAIL", "scope": "windows-ci", "native_windows": platform.system() == "Windows" and "WINEPREFIX" not in os.environ}
    try:
        if platform.system() != "Windows":
            raise ValueError("Нужен Windows runner")
        sdk = builder.validate_sdk(ROOT)
        runtime = check_runtime(build / "bin", reports)
        report["runtime"] = "PASS" if runtime else "FAIL"
        report["checks"] = _checks(build, reports)
        target = build / "bin/licenses"
        if target.exists():
            shutil.rmtree(target)
        packager.licenses(build / "bin", [])
        kit = builder.sdk_path(ROOT, sdk["base_prefix"]).parents[2] / "tools/Tools/mingw1510_64/licenses"
        shutil.copytree(kit, target / "MinGW", dirs_exist_ok=True)
        report["status"] = "PASS" if runtime and all(c["status"] == "PASS" for c in report["checks"]) else "FAIL"
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        report["reason"] = str(exc)
    data = json.dumps(report, ensure_ascii=False, indent=2) + "\n"
    (reports / "windows-ci.json").write_text(data, encoding="utf-8")
    if (build / "bin").is_dir():
        (build / "bin/CI-TESTS.json").write_text(data, encoding="utf-8")
    print(data, flush=True)
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
