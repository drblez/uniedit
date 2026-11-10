#!/usr/bin/env python3
"""SC-015: общие стили и девять исходов slow/error/memory трёх native режимов."""

import sys
# CLI не добавляет каталог сценариев перед stdlib: json.py — соседний executable.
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
from scenarios.search import measurements


def main() -> int:
    """Проверяет настоящие GUI/worker регрессии и сохраняет color-fallback.json.

    Returns:
        0 только после всех девяти сценариев, общих production styles и RSS; иначе 1.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--binary", type=Path, required=True)
    args = parser.parse_args()
    build, binary = args.build.resolve(), args.binary.resolve()
    reports = build / "reports"
    report = {"schema": 1, "environment": environment(), "headless": True,
              "injection": "controlled lex call backend: delay until 100 UI probes, then deadline/error/allocation failure; production snapshots/cache/native",
              "checks": []}
    try:
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
        pattern = "^(TestColorFallbackAllModesFaultMatrix|TestBrowseSharedStylesAndMemoryFallback|TestSharedLexillaStylesReachEditorWithoutChangingText|TestDamagedStyleCacheDisablesColorAndKeepsEditing|TestOneLexillaBaselineIsSharedAcrossFullAndWindowed)$"
        result = run(binary, pattern, env, reports, "color-fallback", 300)
        values = measurements(reports / result["output"], "COLOR_MEASUREMENT")
        expected = {(mode, fault) for mode in ("Browse", "EditFull", "EditWindowed") for fault in ("slow", "error", "memory")}
        if {(v["mode"], v["fault"]) for v in values} != expected or any(v["ui_samples"] != 100 or v["lex_calls"] != 1 or v["max_gui_gap_ms"] > 1000 for v in values):
            raise ValueError("Fault matrix incomplete or no-retry/UI condition failed")
        report["checks"].append(result)
        report.update(status="PASS", measurements=values)
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    (reports / "color-fallback.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "reason": report.get("reason", "")}, ensure_ascii=False))
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
