#!/usr/bin/env python3
"""Собрать и запустить Qt Test; headless не подтверждает нативный ввод."""

import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("uniedit_build", ROOT / "scripts/build.py")
build_tool = importlib.util.module_from_spec(spec)
spec.loader.exec_module(build_tool)


def main() -> int:
    """Выполняет указанный в argv профиль и сохраняет фактический отчёт.

    Returns:
        Код 0 только при успехе; ошибки/недоступные предпосылки не выдаются за PASS."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--suite", default="all")
    parser.add_argument("--sanitizer", choices=["none", "address", "undefined"], default="none")
    parser.add_argument("--headless", action="store_true")
    parser.add_argument("--qt-prefix", type=Path, help="Установленный Qt для проверки сборки разработки на macOS")
    args = parser.parse_args()
    if args.suite != "all" and not re.fullmatch(r"[a-z][a-z0-9_]*", args.suite):
        parser.error("Некорректное имя набора тестов")
    output = args.build.resolve()
    report_dir = output / "reports"
    report_dir.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "suite": args.suite, "sanitizer": args.sanitizer,
              "headless": args.headless, "native_input_validated": False, "tests": []}
    try:
        sdk = build_tool.macos_sdk(args.qt_prefix) if args.qt_prefix else build_tool.validate_sdk(ROOT)
        candidates = sorted((ROOT / "native/tests").glob("*_test.cpp"))
        sources = candidates if args.suite == "all" else [p for p in candidates if p.stem == args.suite + "_test"]
        if not sources:
            report.update(status="NOT_RUN", reason="Нет исходников выбранного набора тестов")
        else:
            environment = os.environ.copy()
            patched = build_tool.sdk_path(ROOT, sdk["core5compat_prefix"])
            key = "PATH" if os.name == "nt" else "DYLD_LIBRARY_PATH" if sys.platform == "darwin" else "LD_LIBRARY_PATH"
            directory = patched / ("bin" if os.name == "nt" else "lib")
            environment[key] = str(directory) + os.pathsep + environment.get(key, "")
            if "frameworks" in sdk:
                environment["DYLD_FRAMEWORK_PATH"] = sdk["frameworks"] + os.pathsep + environment.get("DYLD_FRAMEWORK_PATH", "")
            if args.headless:
                environment["QT_QPA_PLATFORM"] = "offscreen"
                environment["QT_QPA_PLATFORMTHEME"] = "generic"
                environment["QT_STYLE_OVERRIDE"] = "Fusion"
                environment["XDG_CURRENT_DESKTOP"] = ""
                # Искусственный ввод не обращается к IM daemon рабочего стола.
                environment["QT_IM_MODULE"] = "compose"
                report["headless_input_context"] = "compose"
            report["headless"] = args.headless or environment.get("QT_QPA_PLATFORM") in {"offscreen", "minimal"}
            make = shutil.which("mingw32-make" if os.name == "nt" else "make")
            if not make:
                raise ValueError("Не найден make выбранного kit")
            for source in sources:
                work = output / "native-tests" / args.sanitizer / source.stem
                work.mkdir(parents=True, exist_ok=True)
                command = [str(build_tool.sdk_path(ROOT, sdk["qmake"]["path"])), str(ROOT / "native/tests/tests.pro"),
                           "UNIEDIT_TEST_SOURCE=" + str(source),
                           "UNIEDIT_LIB_DIR=" + str(output / "lib"), "CONFIG+=debug", "CONFIG-=release",
                           "DESTDIR=" + str(work)]
                if args.sanitizer != "none":
                    command.append("UNIEDIT_SANITIZER=" + args.sanitizer)
                    # Общие инструментированные bridge objects имеют одинаковые
                    # флаги во всех suites. Повторно используем их, сохраняя отдельный
                    # test object/binary и отчёт для каждого набора.
                    common = output / "native-tests" / args.sanitizer / "shared-objects"
                    common.mkdir(parents=True, exist_ok=True)
                    command.append("OBJECTS_DIR=" + str(common))
                subprocess.run(command, cwd=work, check=True, timeout=60)
                subprocess.run([make, "-s", "-j2"], cwd=work, check=True, timeout=600)
                binary = work / ("uniedit-native-test.exe" if os.name == "nt" else "uniedit-native-test")
                result_file = report_dir / (source.stem + "-" + args.sanitizer + ".txt")
                diagnostics = report_dir / (source.stem + "-" + args.sanitizer + "-stderr.log")
                result_file.unlink(missing_ok=True)
                with tempfile.TemporaryDirectory(prefix="profile-", dir=work) as profile:
                    environment["XDG_CONFIG_HOME"] = str(Path(profile) / "config")
                    environment["XDG_CACHE_HOME"] = str(Path(profile) / "cache")
                    environment["XDG_STATE_HOME"] = str(Path(profile) / "state")
                    with diagnostics.open("w", encoding="utf-8") as log:
                        result = subprocess.run([str(binary), "-o", str(result_file) + ",txt"],
                                                env=environment, stderr=log, check=False, timeout=120)
                if not result_file.is_file():
                    raise ValueError("Qt Test не создал отчёт")
                text = result_file.read_text(encoding="utf-8")
                counts = re.search(r"Totals: (\d+) passed, (\d+) failed, (\d+) skipped", text)
                passed = counts is not None and result.returncode == 0 and int(counts[2]) == 0 and int(counts[3]) == 0
                report["tests"].append({"name": source.stem, "status": "PASS" if passed else "FAIL",
                                        "exit_code": result.returncode,
                                        "counts": list(map(int, counts.groups())) if counts else None,
                                        "report": str(result_file.relative_to(output)),
                                        "diagnostics": str(diagnostics.relative_to(output))})
                if not passed:
                    break
            report["status"] = "PASS" if report["tests"] and all(t["status"] == "PASS" for t in report["tests"]) else "FAIL"
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    path = report_dir / ("native-" + args.suite + "-" + args.sanitizer + ".json")
    path.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(report, ensure_ascii=False), flush=True)
    return {"PASS": 0, "FAIL": 1, "NOT_RUN": 2}[report["status"]]


if __name__ == "__main__":
    raise SystemExit(main())
