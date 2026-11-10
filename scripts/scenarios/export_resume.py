#!/usr/bin/env python3
"""Приёмка продолжения экспорта: все границы, реальные owners и перезапуск Qt."""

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


def main() -> int:
    """Собирает contract driver и проверяет полные/выбранные экспорты.

    Returns:
        0 после успешных fault matrix и настоящего Qt restart; иначе 1.
        Отчёт export-resume.json содержит RSS дерева и пути исходных протоколов.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--qt-binary", type=Path)
    parser.add_argument("--contract-binary", type=Path)
    args = parser.parse_args()
    build = args.build.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "scope": "T076-export-resume", "environment": environment(), "checks": [],
              "native_target": "current-host", "windows_macos_native": "NOT_RUN"}
    try:
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build))
        contract = args.contract_binary.resolve() if args.contract_binary else build / "bin/search-integration.test"
        qt = args.qt_binary.resolve() if args.qt_binary else build / "bin/search-qt.test"
        for supplied, binary, package, name in [(args.contract_binary, contract, "./integration", "export-resume-contract-build"),
                                                (args.qt_binary, qt, "./integration/qt", "export-resume-qt-build")]:
            if not supplied:
                with (reports / (name + ".log")).open("w") as log:
                    subprocess.run(["go", "test", "-c", "-tags=integration", "-o", str(binary), package],
                                   cwd=ROOT, env=env, stdout=log, stderr=log, check=True, timeout=600)
        # Matrix перечисляет все Write/Sync/manifest/publication события baseline,
        # затем вводит отказ до/после каждого и дважды восстанавливает owner.
        pattern = "^(TestExport.*|TestProductionExportAdapterRestoresAfterClosingOwners|TestRemoteExport.*|TestResultGroupCommitKeepsDurablePrefix|TestRecentPayloadUsesExactImmutableBytes|TestSearchScope.*)$"
        report["checks"].append(run(contract, pattern, env, reports, "export-resume-contract", 600))
        pattern = "^(TestResultExportButtonsAndClipboard|TestResultExportDesktopRestartAfterPanelClose|TestResultNavigationOpensUnopenedUTF16File)$"
        report["checks"].append(run(qt, pattern, env, reports, "export-resume-desktop", 300))
        # Go test -run с отсутствующим именем не считается покрытием restart.
        output = (reports / report["checks"][-1]["output"]).read_text(encoding="utf-8")
        if "TestResultExportDesktopRestartAfterPanelClose" not in output:
            raise ValueError("Qt restart test не был запущен")
        report["status"] = "PASS"
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", error=str(exc))
    (reports / "export-resume.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(report["status"], flush=True)
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
