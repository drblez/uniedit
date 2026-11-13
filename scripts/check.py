#!/usr/bin/env python3
"""Общий quality gate UniEdit: Go, реальные workers/Qt, fuzz и C++ санитайзеры."""
from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parents[1]


def source_digest() -> str:
    """Вычисляет digest исходников/lock файлов без build, секретов и SDK дерева.

    Returns:
        SHA-256 путей и содержимого собственных исходников и локальных XPath/Lua изменений.
    """
    paths = subprocess.check_output(["rg", "--files", "--no-ignore", "cmd", "internal", "native", "scripts", "packaging", "examples", "third_party/xpath", "third_party/golua"], cwd=ROOT, text=True).splitlines()
    selected = sorted(p for p in paths if Path(p).suffix in {".go", ".cpp", ".h", ".py", ".pro", ".c", ".sh", ".ps1", ".plist", ".qrc", ".lua"})
    selected += ["native/ui/fonts/3270-Regular.ttf", "native/ui/fonts/LICENSE.txt", "native/ui/fonts/SOURCE.json"]
    selected += ["go.mod", "go.sum", "third_party/manifest.json", ".specify/memory/constitution.md"]
    digest = hashlib.sha256()
    for name in selected:
        digest.update(name.encode() + b"\0")
        digest.update((ROOT / name).read_bytes())
    return digest.hexdigest()


def run_step(name: str, command: list[str], env: dict, reports: Path, timeout: int) -> dict:
    """Выполняет один шаг с отдельным логом, без замены ошибки успешным статусом.

    Args:
        name: Безопасное фиксированное имя шага.
        command: Аргументы executable, без shell/пользовательских команд.
        env: Окружение toolchain и синтетических fixtures.
        reports: Каталог фактических доказательств.
        timeout: Ограничение harness в секундах, не лимит документа приложения.
    Returns:
        Статус, код, время и путь лога. Timeout считается FAIL.
    """
    log = reports / ("quality-" + name + ".log")
    started = time.monotonic()
    print("Проверка: " + name, flush=True)
    try:
        with log.open("w", encoding="utf-8") as stream:
            result = subprocess.run(command, cwd=ROOT, env=env, stdout=stream, stderr=stream, timeout=timeout)
        status, code = ("PASS" if result.returncode == 0 else "FAIL"), result.returncode
        reason = ""
    except (OSError, subprocess.SubprocessError) as exc:
        status, code, reason = "FAIL", None, str(exc)
    return {"id": name, "status": status, "exit_code": code, "duration_s": time.monotonic() - started,
            "command": command, "log": log.name, "reason": reason}


def main() -> int:
    """Пишет quality.json после каждого шага; полный PASS требует всех проверок.

    Returns:
        0 только для полного PASS; scoped запуск имеет PARTIAL и возвращает код
        по своим шагам, чтобы он не выдавался за полный quality gate.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--skip-build", action="store_true", help="Проверять уже собранные артефакты; build.json всё равно обязателен")
    parser.add_argument("--only", help="Ограниченный диагностический запуск, через запятую; результат PARTIAL")
    parser.add_argument("--fuzz-seconds", type=int, default=10)
    args = parser.parse_args()
    if not 1 <= args.fuzz_seconds <= 300:
        parser.error("Неверная продолжительность fuzz harness")
    build = args.build.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    env = os.environ.copy()
    env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
               QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
    steps: list[tuple[str, list[str], int]] = []
    if not args.skip_build:
        steps.append(("build", [sys.executable, "scripts/build.py", "--output", str(build), "--jobs", "2"], 1800))
    steps += [
        ("test", ["go", "test", "./..."], 900),
        ("vet", ["go", "vet", "./..."], 600),
        ("staticcheck-version", ["go", "tool", "staticcheck", "-version"], 180),
        ("staticcheck", ["go", "tool", "staticcheck", "./..."], 600),
        ("race", ["go", "test", "-race", "./..."], 1200),
        ("python", [sys.executable, "-m", "unittest", "discover", "-s", "scripts/tests", "-v"], 180),
        ("integration", ["go", "test", "-tags", "integration", "./integration"], 900),
        ("qt", ["go", "test", "-a", "-tags", "integration", "-timeout=18m", "./integration/qt"], 1200),
        ("xpath-upstream", ["go", "test", "github.com/antchfx/xpath"], 180),
    ]
    for name, package, target in [("ipc", "./internal/worker", "FuzzReadFrame"),
                                  ("wal", "./internal/session", "FuzzWALReplayRejectsMalformedFramesWithoutWrites"),
                                  ("index", "./internal/source", "FuzzSparseAnchorStates"),
                                  ("visibility", "./internal/view", "FuzzVisibilityHeaders")]:
        steps.append(("fuzz-" + name, ["go", "test", package, "-run", "^$", "-fuzz", "^" + target + "$",
                                     "-fuzztime=" + str(args.fuzz_seconds) + "s", "-parallel=1"], args.fuzz_seconds + 120))
    for sanitizer in ["none", "address", "undefined"]:
        steps.append(("native-" + sanitizer, [sys.executable, "scripts/test-native.py", "--build", str(build),
                                               "--headless", "--suite", "all", "--sanitizer", sanitizer], 1800))
    wanted = set(args.only.split(",")) if args.only else None
    if wanted and not wanted <= {step[0] for step in steps}:
        parser.error("Неизвестные quality шаги: " + ",".join(sorted(wanted - {step[0] for step in steps})))
    report = {"schema": 1, "status": "RUNNING", "source_sha256": source_digest(), "headless": True,
              "native_input_validated": False, "scoped": bool(wanted), "checks": []}
    target = reports / ("quality-scoped.json" if wanted else "quality.json")
    env["ASAN_OPTIONS"] = "detect_leaks=0"
    env["MAKEFLAGS"] = "--jobserver-style=pipe"
    for name, command, timeout in steps:
        if wanted and name not in wanted:
            continue
        step = run_step(name, command, env, reports, timeout)
        if name == "staticcheck-version" and step["status"] == "PASS":
            if "0.8.2" not in (reports / step["log"]).read_text():
                step.update(status="FAIL", reason="Staticcheck не соответствует закреплённой версии 0.8.2")
        report["checks"].append(step)
        target.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
        if step["status"] != "PASS":
            report["status"] = "FAIL"
            break
    else:
        report["status"] = "PARTIAL" if wanted else "PASS"
    if not wanted and args.skip_build:
        try:
            built = json.loads((reports / "build.json").read_text())
            if built.get("status") != "PASS" or built.get("scope") != "application-build":
                raise ValueError("Нет полной подтверждённой сборки")
            report["build"] = built
        except (OSError, ValueError) as exc:
            report.update(status="FAIL", reason=str(exc))
    report["source_sha256_after"] = source_digest()
    report["source_changed_during_checks"] = report["source_sha256_after"] != report["source_sha256"]
    if report["source_changed_during_checks"]:
        report.update(status="FAIL", reason="Исходники изменились во время quality gate")
    artifacts = list((build / "lib").glob("*.a")) + [build / "bin" / (name + (".exe" if os.name == "nt" else "")) for name in ["uniedit", "uniedit-worker"]]
    report["artifact_sha256"] = {str(p.relative_to(build)): hashlib.sha256(p.read_bytes()).hexdigest() for p in artifacts if p.is_file()}
    target.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "report": str(target)}, ensure_ascii=False))
    return 0 if report["status"] in {"PASS", "PARTIAL"} else 1


if __name__ == "__main__":
    raise SystemExit(main())
