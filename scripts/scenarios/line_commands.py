#!/usr/bin/env python3
"""Приёмка US-05/SC-016: глобальные строковые команды, видимость и общая история."""
import sys
# Имя соседнего сценария json.py не должно затенять стандартный модуль json.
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
    """Запускает actual Qt сценарий и race, сохраняет line-commands.json.

    Returns:
        0 только после PASS форм/отказов/Undo/исходных номеров; неполный запуск
        записывается как FAIL, аппаратный ввод offscreen прогоном не подтверждается.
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
        binary = args.binary.resolve() if args.binary else build / "bin/line-qt.test"
        if not args.binary:
            with (reports / "line-commands-qt-build.log").open("w") as log:
                subprocess.run(["go", "test", "-tags", "integration", "-a", "-c", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, stdout=log, stderr=log, check=True, timeout=600)
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
        report["checks"].append(run(binary, "^(TestLineGutter.*|TestCommandBar.*|TestFilterVisibleEditRebuildsManualExclusions)$",
                                    env, reports, "line-commands-actual-qt", 300))
        command = ["go", "test", "-race", "./internal/command", "./internal/app", "./internal/view", "-run", "Test(Line|ManualVisibilityRebase)"]
        with (reports / "line-commands-domain-race.log").open("w") as log:
            subprocess.run(command, env=env, cwd=ROOT, stdout=log, stderr=log, check=True, timeout=180)
        report["checks"].append({"status": "PASS", "command": command, "output": "line-commands-domain-race.log"})
        report["status"] = "PASS"
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    (reports / "line-commands.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "reason": report.get("reason", "")}, ensure_ascii=False))
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
