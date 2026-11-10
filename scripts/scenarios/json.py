#!/usr/bin/env python3
"""Приёмка US-07/SC-012: actual Qt/root/Undo/JSONL и потоковый большой draft."""
import sys
# Прямой запуск json.py не должен затенять стандартный модуль json.
if __name__ == "__main__" and not __package__:
    sys.path.pop(0)
import argparse
import json
import os
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
from metrics import environment
from scenarios.editor import run


def main() -> int:
    """Пишет json.json только с фактически выполненными проверками.

    Returns:
        0 после PASS Qt действий, стилей/fallback, domain и большого дискового
        результата; неполный прогон записывается как FAIL с именами сырых логов.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--binary", type=Path)
    args = parser.parse_args()
    build = args.build.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "environment": environment(), "headless": True,
              "native_input_validated": False, "checks": []}
    try:
        binary = args.binary.resolve() if args.binary else build / "bin/json-qt.test"
        if not args.binary:
            with (reports / "json-qt-build.log").open("w") as log:
                subprocess.run(["go", "test", "-tags", "integration", "-a", "-c", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, stdout=log, stderr=log, check=True, timeout=600)
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
        report["checks"].append(run(binary, "^(TestJSON.*|TestFilterStylesFollowOriginalSpans|TestColorFallbackAllModesFaultMatrix)$",
                                    env, reports, "json-actual-qt", 240))
        for name, command, timeout in (
                ("json-domain-race", ["go", "test", "-race", "./internal/structured", "./internal/app", "./internal/source", "-run", "Test(JSON|RootUTF8)"], 180),
                ("json-large", ["go", "test", "./internal/structured", "-run", "^TestJSONDiskBeyond256MiB$", "-count=1", "-v"], 180)):
            local_env = env.copy()
            if name == "json-large":
                local_env["UNIEDIT_STRUCTURED_LARGE_DIR"] = str(build)
            with (reports / (name + ".log")).open("w") as log:
                subprocess.run(command, env=local_env, cwd=ROOT, stdout=log, stderr=log, check=True, timeout=timeout)
            report["checks"].append({"status": "PASS", "command": command, "output": name + ".log"})
        report["status"] = "PASS"
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    (reports / "json.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "reason": report.get("reason", "")}, ensure_ascii=False))
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
