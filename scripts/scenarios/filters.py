#!/usr/bin/env python3
"""Приёмка US-06: реальные фильтры Qt на 1/4 ГиБ, UI, Cancel и RSS дерева."""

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
from scenarios.search import measurements


def alternating_fixture(path: Path, size: int) -> str:
    """Пишет независимый полный fixture с чередующимися ERROR/INFO строками.

    Args:
        path: Новое локальное имя; существующий файл не перезаписывается.
        size: Число bytes, кратное 1 МиБ; профиль использует 4 ГиБ.
    Returns:
        SHA-256 фактически записанных bytes для независимой проверки неизменности.
    Raises:
        ValueError: Неверный размер либо short write.
        OSError: Не удалось создать/записать весь файл.
    """
    if size <= 0 or size % (1 << 20):
        raise ValueError("Invalid synthetic fixture size")
    lines = []
    for prefix in (b"ERROR disk ", b"INFO       "):
        lines.append(prefix + b"A" * (1023 - len(prefix)) + b"\n")
    block = (lines[0] + lines[1]) * 512
    digest = hashlib.sha256()
    with path.open("xb") as output:
        for _ in range(size // len(block)):
            if output.write(block) != len(block):
                raise ValueError("Incomplete fixture write")
            digest.update(block)
    return digest.hexdigest()


def main() -> int:
    """Измеряет production pipeline и сохраняет filters.json с сырыми отчётами.

    Returns:
        0 только после полного PASS функциональности, порогов UI/Cancel/RSS и SHA;
        иначе 1 с фактическим FAIL и ссылкой на отчёт тестового процесса.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--fixtures", type=Path, required=True)
    parser.add_argument("--binary", type=Path)
    args = parser.parse_args()
    build, fixtures = args.build.resolve(), args.fixtures.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "environment": environment(), "headless": True,
              "cache_state": "fixtures verified/generated before reads; OS cache not evicted",
              "checks": []}
    try:
        binary = args.binary.resolve() if args.binary else build / "bin/filter-qt.test"
        if not args.binary:
            with (reports / "filter-profile-build.log").open("w") as log:
                subprocess.run(["go", "test", "-tags", "integration", "-a", "-c", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, stdout=log, stderr=log, check=True, timeout=600)
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
        manifest = json.loads((fixtures / "manifest.json").read_text())
        with tempfile.TemporaryDirectory(prefix="filter-profile-", dir=build) as temporary:
            for size, alternate, rows in ((1 << 30, False, 1000000), (4 << 30, True, 2097152)):
                path = Path(temporary) / ("alternating-4gib.log" if alternate else "search-1gib.log")
                if alternate:
                    digest = alternating_fixture(path, size)
                    method = "independent-generated-alternating"
                else:
                    original = fixtures / "large/search-1gib.log"
                    entry = next(item for item in manifest["files"] if item["path"] == "large/search-1gib.log")
                    with original.open("rb") as source:
                        digest = hashlib.file_digest(source, "sha256").hexdigest()
                    if original.stat().st_size != size or digest != entry["sha256"]:
                        raise ValueError("Input fixture size/hash mismatch")
                    method = clone_fixture(original, path)
                env.update(UNIEDIT_FILTER_FILE=str(path), UNIEDIT_FILTER_ROWS=str(rows),
                           UNIEDIT_FILTER_ALTERNATE="1" if alternate else "0")
                result = run(binary, "^TestFilterAcceptanceProfile$", env, reports, "filters-" + path.stem, 900)
                probes = measurements(reports / result["output"], "FILTER_MEASUREMENT")
                if len(probes) != 1 or probes[0]["Bytes"] != size or probes[0]["Rows"] != rows:
                    raise ValueError("Missing complete filter measurement")
                probe = probes[0]
                if probe["CancelSeconds"] > 1 or probe["P95MS"] > 100 or probe["MaxGapMS"] > 1000:
                    raise ValueError("Filter UI/Cancel threshold failed")
                if result["rss"]["peak_rss_bytes"] > 512 << 20:
                    raise ValueError("Entire process tree RSS >512 MiB")
                with path.open("rb") as source:
                    after = hashlib.file_digest(source, "sha256").hexdigest()
                if path.stat().st_size != size or after != digest:
                    raise ValueError("Filtering changed source bytes")
                report["checks"].append({"fixture": path.name, "sha256_before": digest,
                                         "sha256_after": after, "copy": method, "measurement": probe, **result})
                path.unlink()
        report["status"] = "PASS"
    except (OSError, ValueError, KeyError, StopIteration, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    (reports / "filters.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "reason": report.get("reason", "")}, ensure_ascii=False))
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
