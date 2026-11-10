#!/usr/bin/env python3
"""Запустить приёмочный сценарий и сохранить фактические результаты либо NOT_RUN."""

import argparse
import json
import math
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import tempfile
import time

from fixture_data import verify
from metrics import environment, ui_summary

ROOT = Path(__file__).resolve().parents[1]


def execute(script: Path, build: Path, fixtures: Path, timeout: float) -> dict:
    """Выполняет драйвер старого JSON-stdout протокола приёмки.

    Args:
        script: Собственный driver, принимающий --build и --fixtures.
        build: Каталог собранных артефактов.
        fixtures: Проверенные синтетические данные.
        timeout: Срок harness в секундах.
    Returns:
        Проверенный dict PASS/FAIL/NOT_RUN; новые прямые CLI сценарии имеют свой протокол."""
    with tempfile.TemporaryFile() as output, tempfile.TemporaryFile() as errors:
        command = [sys.executable, str(script), "--build", str(build), "--fixtures", str(fixtures)]
        child = subprocess.Popen(command, stdout=output, stderr=errors, start_new_session=os.name != "nt")
        start = time.monotonic()
        reason = None
        try:
            while child.poll() is None:
                if time.monotonic() - start > timeout or output.tell() + errors.tell() > 4 * (1 << 20):
                    reason = "Превышен срок сценария или объём его отчёта"
                    if os.name == "nt":
                        subprocess.run(["taskkill", "/PID", str(child.pid), "/T", "/F"], check=True, timeout=5,
                                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                    else:
                        os.killpg(child.pid, signal.SIGKILL)
                    break
                time.sleep(0.02)
            code = child.wait(timeout=5)
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=5)
        if reason:
            return {"status": "FAIL", "reason": reason}
        output.seek(0)
        payload = json.loads(output.read(4 * (1 << 20)))
        if not isinstance(payload, dict) or payload.get("status") not in {"PASS", "FAIL", "NOT_RUN"}:
            raise ValueError("Сценарий не предоставил допустимый статус")
        if payload["status"] == "PASS":
            checks = payload.get("checks")
            if code != 0 or not isinstance(checks, list) or not checks:
                raise ValueError("Успех не подтверждён кодом выхода и проверками")
            if any(not isinstance(c, dict) or c.get("status") != "PASS" or not c.get("id") for c in checks):
                raise ValueError("В успешном сценарии есть непройденные проверки")
        if code != 0 and payload["status"] != "NOT_RUN":
            payload["status"] = "FAIL"
        payload.pop("ui", None)
        if "ui_latency_ms" in payload:
            payload["ui"] = ui_summary(payload.pop("ui_latency_ms"))
        return payload


def main() -> int:
    """Запускает совместимый JSON-stdout сценарий из argv и пишет отчёт.

    Returns:
        Код по фактическому исходу; NOT_RUN не является приёмкой."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--fixtures", type=Path, required=True)
    parser.add_argument("--suite", required=True)
    parser.add_argument("--report", type=Path, required=True)
    parser.add_argument("--cache-state", choices=["cold", "warm", "unverified"], default="unverified")
    parser.add_argument("--timeout", type=float, default=3600)
    args = parser.parse_args()
    if not re.fullmatch(r"[a-z][a-z0-9_]*", args.suite) or not math.isfinite(args.timeout) or args.timeout <= 0:
        parser.error("Недопустимый набор сценариев или срок")
    report = {"schema": 1, "suite": args.suite, "environment": environment(), "cache_state": args.cache_state}
    script = ROOT / "scripts/scenarios" / (args.suite + ".py")
    try:
        if not script.is_file():
            report.update(status="NOT_RUN", reason="Приёмочный сценарий ещё не реализован")
        elif not (args.build / "bin/uniedit").is_file() and not (args.build / "bin/uniedit.exe").is_file():
            report.update(status="NOT_RUN", reason="Нет собранного приложения")
        else:
            report["fixture_verification"] = verify(args.fixtures)
            manifest = json.loads((args.fixtures / "manifest.json").read_text(encoding="utf-8"))
            report["fixture_hashes"] = {f["path"]: f["sha256"] for f in manifest["files"]}
            result = execute(script, args.build.resolve(), args.fixtures.resolve(), args.timeout)
            report["scenario"] = result
            report["status"] = result["status"]
            for key in ["ui", "rss"]:
                if key in result:
                    report[key] = result[key]
            if args.suite == "performance" and report.get("status") == "PASS":
                if args.cache_state == "unverified" or "ui" not in report or "rss" not in report:
                    report.update(status="NOT_RUN", reason="Не подтверждены кэш, UI-пробы или измерения RSS")
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=type(exc).__name__ + ": " + str(exc))
    args.report.parent.mkdir(parents=True, exist_ok=True)
    temporary = args.report.with_suffix(args.report.suffix + ".tmp")
    temporary.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    temporary.replace(args.report)
    print(json.dumps({"suite": args.suite, "status": report["status"]}, ensure_ascii=False))
    return {"PASS": 0, "FAIL": 1, "NOT_RUN": 2}[report["status"]]


if __name__ == "__main__":
    raise SystemExit(main())
