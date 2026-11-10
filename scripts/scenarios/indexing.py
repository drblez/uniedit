#!/usr/bin/env python3
"""SC-014: пять counterbalanced A/B пар полного открытия/первого/повторного поиска."""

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
    """Измеряет production GUI/индекс и проверяет решение production IndexPolicy.

    Returns:
        0 после ≥5 полных пар и применения правила ≤5%/отключения, иначе 1.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--fixtures", type=Path, required=True)
    parser.add_argument("--binary", type=Path, required=True)
    args = parser.parse_args()
    build, fixtures, binary = args.build.resolve(), args.fixtures.resolve(), args.binary.resolve()
    reports = build / "reports"
    report = {"schema": 1, "environment": environment(), "pairs": [], "checks": [],
              "cache_state": "OS cache warm, not evicted; fresh application first search / repeated search separate",
              "candidate": "explicit idle indexing, one <=64 KiB turn; yields to queued UI and complete foreground search"}
    try:
        original = fixtures / "large/search-1gib.log"
        manifest = json.loads((fixtures / "manifest.json").read_text())
        entry = next(item for item in manifest["files"] if item["path"] == "large/search-1gib.log")
        with original.open("rb") as data:
            digest = hashlib.file_digest(data, "sha256").hexdigest()
        if digest != entry["sha256"] or original.stat().st_size != 1 << 30:
            raise ValueError("1 GiB fixture mismatch")
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
        with tempfile.TemporaryDirectory(prefix="index-ab-", dir=build) as temporary:
            path = Path(temporary) / "source.log"
            report["fixture"] = {"sha256": digest, "copy": clone_fixture(original, path)}
            env["UNIEDIT_INDEX_FILE"] = str(path)
            for pair in range(5):
                probes = {}
                order = (False, True) if pair % 2 == 0 else (True, False)
                for indexed in order:
                    env["UNIEDIT_INDEX_WITH"] = "1" if indexed else "0"
                    name = "index-pair-" + str(pair + 1) + ("-with" if indexed else "-without")
                    result = run(binary, "^TestPairedIndexAcceptanceProfile$", env, reports, name, 100)
                    values = measurements(reports / result["output"], "INDEX_MEASUREMENT")
                    if len(values) != 1 or values[0]["WithIndex"] != indexed:
                        raise ValueError("Missing actual paired measurement")
                    if result["rss"]["peak_rss_bytes"] > 512 << 20:
                        raise ValueError("Paired process tree RSS >512 MiB")
                    probes["with" if indexed else "without"] = values[0]
                    report["checks"].append({"pair": pair + 1, "indexed": indexed, **result})
                report["pairs"].append(probes)
                # Preserve completed actual pairs even if a subsequent run fails.
                (reports / "indexing-pairs.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
            env["UNIEDIT_INDEX_POLICY_REPORT"] = str(reports / "indexing-pairs.json")
            result = run(binary, "^TestMeasuredIndexPolicyProfile$", env, reports, "index-policy", 20)
            decisions = measurements(reports / result["output"], "INDEX_POLICY_MEASUREMENT")
            if len(decisions) != 1 or decisions[0]["Policy"]["Pairs"] < 5:
                raise ValueError("No measured production policy decision")
            decision = decisions[0]["Policy"]
            if decision["MedianRatio"] > 1.05 and decision["Allowed"]:
                raise ValueError("Regressing automatic background remains enabled")
            report["decision"] = decisions[0]
            report["status"] = "PASS"
    except (OSError, ValueError, KeyError, StopIteration, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    (reports / "indexing.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "reason": report.get("reason", ""), "pairs": len(report["pairs"])}, ensure_ascii=False))
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
