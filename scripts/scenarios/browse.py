#!/usr/bin/env python3
"""Профиль Browse: полный 1/4 ГиБ поиск, первый экран, UI, Cancel и child RSS."""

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


def main() -> int:
    """Выполняет профили на независимых fixtures и сохраняет browse.json.

    Returns:
        0 только после реальных численных PASS всех проб; иначе 1 с FAIL отчётом.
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
              "cache_state": "first/repeated reads observed; OS cache not evicted", "checks": []}
    try:
        binary = args.binary.resolve() if args.binary else build / "bin/browse-qt.test"
        if not args.binary:
            with (reports / "browse-driver-build.log").open("w") as log:
                subprocess.run(["go", "test", "-tags", "integration", "-a", "-c", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, stdout=log, stderr=log, check=True, timeout=600)
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
        manifest = json.loads((fixtures / "manifest.json").read_text())
        with tempfile.TemporaryDirectory(prefix="browse-profile-", dir=build) as temporary:
            for name, size, rows in (("search-1gib.log", 1 << 30, 1000000), ("browse-4gib.log", 4 << 30, 0)):
                original = fixtures / "large" / name
                entry = next(item for item in manifest["files"] if item["path"] == "large/" + name)
                with original.open("rb") as data:
                    digest = hashlib.file_digest(data, "sha256").hexdigest()
                if original.stat().st_size != size or digest != entry["sha256"]:
                    raise ValueError("Fixture size/hash mismatch: " + name)
                path = Path(temporary) / name
                method = clone_fixture(original, path)
                env.update(UNIEDIT_BROWSE_FILE=str(path), UNIEDIT_BROWSE_ROWS=str(rows))
                result = run(binary, "^TestBrowseAcceptanceProfile$", env, reports, "browse-" + name, 240)
                probes = measurements(reports / result["output"], "BROWSE_MEASUREMENT")
                if len(probes) != 1 or probes[0]["Bytes"] != size or probes[0]["Rows"] != rows:
                    raise ValueError("No complete measured profile")
                probe = probes[0]
                if probe["OpenSeconds"] > 2 or probe["CancelSeconds"] > 1 or probe["P95MS"] > 100 or probe["MaxGapMS"] > 1000:
                    raise ValueError("Browse/UI/Cancel threshold failed")
                if size == 1 << 30 and probe["SearchSeconds"] > 30:
                    raise ValueError("1 GiB complete search >30s")
                if result["rss"]["peak_rss_bytes"] > 512 << 20:
                    raise ValueError("Entire process tree RSS >512 MiB")
                report["checks"].append({"fixture": name, "sha256": digest, "copy": method, "measurement": probe, **result})
                path.unlink()
            original = fixtures / "large/line-100mib.txt"
            entry = next(item for item in manifest["files"] if item["path"] == "large/line-100mib.txt")
            with original.open("rb") as source:
                digest = hashlib.file_digest(source, "sha256").hexdigest()
            if digest != entry["sha256"] or original.stat().st_size != 100 << 20:
                raise ValueError("100 MiB line fixture mismatch")
            path = Path(temporary) / "long-line.txt"
            method = clone_fixture(original, path)
            with path.open("r+b") as target:
                target.seek(-5, os.SEEK_END)
                target.write(b"ERROR")
            env["UNIEDIT_BROWSE_LONG_LINE"] = str(path)
            result = run(binary, "^TestBrowseHundredMiBLineFarHit$", env, reports, "browse-long-line", 180)
            probes = measurements(reports / result["output"], "LONG_LINE_MEASUREMENT")
            if len(probes) != 1 or probes[0]["bytes"] != 100 << 20 or probes[0]["match_start"] != (100 << 20) - 5:
                raise ValueError("Long line search/navigation incomplete")
            if result["rss"]["peak_rss_bytes"] > 512 << 20:
                raise ValueError("Long line process tree RSS >512 MiB")
            report["checks"].append({"fixture": "line-100mib.txt + final ERROR", "base_sha256": digest,
                                     "copy": method, "measurement": probes[0], **result})
        report["status"] = "PASS"
    except (OSError, ValueError, KeyError, StopIteration, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    (reports / "browse.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "reason": report.get("reason", "")}, ensure_ascii=False))
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
