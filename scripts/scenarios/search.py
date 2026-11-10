#!/usr/bin/env python3
"""Приёмка US-02: полный production поиск/Qt/store, миллион строк и весь child RSS."""

import sys
# CLI не добавляет каталог сценариев перед stdlib: json.py — соседний executable.
if __name__ == "__main__" and not __package__:
    sys.path.pop(0)

import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
from metrics import environment
from scenarios.editor import clone_fixture, run


def measurements(log: Path, marker: str) -> list[dict]:
    """Извлекает фактические JSON пробы из stdout test driver.

    Args:
        log: Сохранённый UTF-8 stdout завершённого теста.
        marker: Фиксированное имя типа измерения без содержимого документов.
    Returns:
        Список численных проб в исходном порядке; отсутствие не заменяется PASS.
    Raises:
        ValueError: Повреждён JSON измерения.
        OSError: Отчёт недоступен.
    """
    result = []
    for line in log.read_text(encoding="utf-8").splitlines():
        if marker + " " in line:
            result.append(json.loads(line.split(marker + " ", 1)[1]))
    return result


def main() -> int:
    """Запускает профиль на текущем хосте и сохраняет search.json.

    Returns:
        0 только после всех проверок SC-004–006 и RSS ≤512 МиБ; иначе 1.
        FAIL сохраняет измеренные данные и причину, без успешного усечения.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--fixtures", type=Path, required=True)
    parser.add_argument("--binary", type=Path)
    parser.add_argument("--native", action="store_true", help="Видимое Qt окно текущего хоста")
    args = parser.parse_args()
    build, fixtures = args.build.resolve(), args.fixtures.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "scope": "US02-SC004-005-006", "environment": environment(),
              "headless": not args.native, "cache_state": "warm; not evicted", "checks": []}
    try:
        original = fixtures / "large/search-1gib.log"
        manifest = json.loads((fixtures / "manifest.json").read_text())
        entry = next(item for item in manifest["files"] if item["path"] == "large/search-1gib.log")
        with original.open("rb") as source:
            digest = hashlib.file_digest(source, "sha256").hexdigest()
        if original.stat().st_size != 1 << 30 or digest != entry["sha256"]:
            raise ValueError("Контрольный файл 1 ГиБ не соответствует manifest")
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   UNIEDIT_SEARCH_EXPECTED_ROWS="1000000", UNIEDIT_SEARCH_SETS="3",
                   UNIEDIT_SEARCH_NAVIGATE="1", UNIEDIT_SEARCH_EXPORT="1", UNIEDIT_SEARCH_CANCEL="1",
                   UNIEDIT_SEARCH_UI_PROBES="1")
        if args.native:
            env["UNIEDIT_QT_NATIVE"] = "1"
            if env.get("QT_QPA_PLATFORM") in {"offscreen", "minimal"}:
                env.pop("QT_QPA_PLATFORM")
        binary = args.binary.resolve() if args.binary else build / "bin/search-qt.test"
        if not args.binary:
            with (reports / "search-driver-build.log").open("w") as output:
                subprocess.run(["go", "test", "-c", "-tags=integration", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, env=env, stdout=output, stderr=output, check=True, timeout=600)
        with tempfile.TemporaryDirectory(prefix="search-acceptance-", dir=build) as temporary:
            corpus = Path(temporary) / "corpus"
            corpus.mkdir()
            report["fixture"] = {"bytes": 1 << 30, "sha256": digest,
                                 "copy": clone_fixture(original, corpus / "source.log")}
            env["UNIEDIT_SEARCH_CORPUS_DIR"] = str(corpus)
            check = run(binary, "^TestSearchSC004MeasuredStoreAndUI$", env, reports, "search-acceptance", 1200)
            report["checks"].append(check)
        log = reports / check["output"]
        report["search"] = measurements(log, "SEARCH_MEASUREMENT")
        report["ui"] = measurements(log, "UI_MEASUREMENT")
        report["navigation"] = measurements(log, "NAVIGATION_MEASUREMENT")
        report["export"] = measurements(log, "EXPORT_MEASUREMENT")
        report["cancel"] = measurements(log, "CANCEL_MEASUREMENT")
        if len(report["search"]) != 3 or any(m["Rows"] != 1000000 or m["Matches"] != 1000000 or
                m["Status"] != "Completed" or m["Seconds"] > 30 or m["MaxGUIGapMS"] > 1000 for m in report["search"]):
            raise ValueError("Не выполнен полный профиль SC-004/GUI block")
        if len(report["ui"]) != 3 or any(len(m["RawMS"]) != 100 or m["P95MS"] > 100 for m in report["ui"]):
            raise ValueError("Не выполнены 100 UI проб SC-005 для каждого поиска")
        if len(report["navigation"]) != 1 or report["navigation"][0]["correct"] != 100:
            raise ValueError("Нет 100 точных переходов SC-006")
        if len(report["export"]) != 1 or report["export"][0]["rows"] != 1000000:
            raise ValueError("Нет полного проверенного экспорта")
        if len(report["cancel"]) != 1 or report["cancel"][0]["status"] != "Cancelled" or report["cancel"][0]["seconds"] > 1:
            raise ValueError("Не подтверждена отмена SC-005")
        if check["rss"]["peak_rss_bytes"] > 512 << 20:
            raise ValueError("Весь child RSS превысил 512 МиБ")
        report["status"] = "PASS"
    except (OSError, ValueError, StopIteration, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", error=str(exc))
    (reports / "search.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(report["status"], flush=True)
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
