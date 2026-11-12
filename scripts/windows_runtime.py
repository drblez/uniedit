"""Общая проверка Windows runtime для build tree и установленного приложения."""

from __future__ import annotations

import json
import os
from pathlib import Path
import struct
import subprocess


def check_runtime(binary: Path, reports: Path, expected_version: str | None = None) -> bool:
    """Проверяет приложение и три worker-ролей без DLL из PATH SDK.

    Args:
        binary: Каталог обоих exe, DLL и Qt plugins.
        reports: Каталог для runtime.json.
        expected_version: Необязательная точная версия из uniedit --version.
    Returns:
        True только при кодах 0 и корректном IPC Hello каждой роли.
        Ошибки запуска/таймаута/формата передаются вызывающему.
    """
    reports.mkdir(parents=True, exist_ok=True)
    env = os.environ.copy()
    system = Path(os.environ.get("SystemRoot", r"C:\Windows"))
    env["PATH"] = os.pathsep.join(str(p) for p in [binary, system / "System32", system])
    env["QT_QPA_PLATFORM"] = "windows"
    for key in ["QT_PLUGIN_PATH", "QT_QPA_PLATFORM_PLUGIN_PATH", "WINEPATH"]:
        env.pop(key, None)
    results = []
    commands = [[str(binary / "uniedit.exe"), "--check-runtime"]]
    if expected_version is not None:
        commands.append([str(binary / "uniedit.exe"), "--version"])
    commands += [[str(binary / "uniedit-worker.exe"), "--role", role] for role in ["Bulk", "Viewport", "State"]]
    for command in commands:
        result = subprocess.run(command, input=b"", capture_output=True, env=env, timeout=120)
        item = {"command": command, "exit_code": result.returncode,
                "stderr": result.stderr.decode("utf-8", errors="replace"), "status": "FAIL"}
        valid = result.returncode == 0
        if command[-1] == "--version":
            item["version"] = result.stdout.decode("utf-8").strip()
            valid = valid and item["version"] == "UniEdit " + expected_version
        elif len(command) == 3:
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
