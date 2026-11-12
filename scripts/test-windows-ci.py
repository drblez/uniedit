#!/usr/bin/env python3
"""Проверяет Windows build на runner и сохраняет результаты без скрытых отказов."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import platform
import shutil
import struct
import subprocess
import sys

import build as builder
import package as packager

# Checkout и результат CI разделены, чтобы проверки не затрагивали файлы пользователя.
ROOT = Path(__file__).resolve().parents[1]


def _runtime(binary: Path, reports: Path) -> bool:
    """Проверяет bundled Qt и Hello трёх worker-ролей без PATH установленного SDK."""
    env = os.environ.copy()
    system = Path(os.environ.get("SystemRoot", r"C:\Windows"))
    env["PATH"] = os.pathsep.join(str(p) for p in [binary, system / "System32", system])
    env["QT_QPA_PLATFORM"] = "windows"
    for key in ["QT_PLUGIN_PATH", "QT_QPA_PLATFORM_PLUGIN_PATH", "WINEPATH"]:
        env.pop(key, None)
    results = []
    commands = [[str(binary / "uniedit.exe"), "--check-runtime"]]
    commands += [[str(binary / "uniedit-worker.exe"), "--role", role] for role in ["Bulk", "Viewport", "State"]]
    for command in commands:
        result = subprocess.run(command, input=b"", capture_output=True, env=env, timeout=120)
        item = {"command": command, "exit_code": result.returncode,
                "stderr": result.stderr.decode("utf-8", errors="replace"), "status": "FAIL"}
        valid = result.returncode == 0
        if len(command) == 3:
            data = result.stdout
            if len(data) < 20 or data[:4] != b"UEIP":
                valid = False
            else:
                header_size, payload_size = struct.unpack_from("<II", data, 8)
                header = json.loads(data[20:20 + header_size])
                item["hello"] = header
                valid = valid and len(data) == 20 + header_size + payload_size
                valid = valid and header.get("kind") == "Hello" and header.get("role") == command[-1]
        item["status"] = "PASS" if valid else "FAIL"
        results.append(item)
    (reports / "runtime.json").write_text(json.dumps(results, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return all(r["status"] == "PASS" for r in results)


def _checks(build: Path, reports: Path) -> list[dict]:
    """Выполняет Go тесты, race и vet независимо, записывая каждый код и лог."""
    commands = [("go-test", ["go", "test", "-count=1", "-json", "-timeout=20m", "./..."]),
                ("go-race", ["go", "test", "-count=1", "-race", "-json", "-timeout=20m", "./..."]),
                ("go-vet", ["go", "vet", "./..."])]
    env = os.environ.copy()
    env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker.exe"),
               UNIEDIT_TEST_LOCAL_DIR=str(build), QT_QPA_PLATFORM="offscreen",
               QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
    checks = []
    for name, command in commands:
        print("Windows check: " + name, flush=True)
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
        runtime = _runtime(build / "bin", reports)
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
