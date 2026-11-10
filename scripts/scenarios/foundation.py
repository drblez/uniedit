#!/usr/bin/env python3
"""Воспроизводимая E0-проверка компонентов; SC-002–SC-005 end-to-end не заявляются."""

import sys
# CLI не добавляет каталог сценариев перед stdlib: json.py — соседний executable.
if __name__ == "__main__" and not __package__:
    sys.path.pop(0)

import argparse
import importlib.util
import json
import os
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
from fixture_data import verify
from metrics import environment
from scenarios.native_apply import extract


def go_checks(command: list[str], env: dict, log: Path, required: set[str]) -> list[dict]:
    """Проверяет Go-профиль и наличие всех обязательных имён тестов.

    Args:
        command: Список аргументов go test -json.
        env: Окружение выбранного toolchain.
        log: Путь фактического stdout/stderr.
        required: Обязательные pass события тестов.
    Returns:
        Результат проверки; отсутствие теста/FAIL/skip не превращается в PASS."""
    with log.open("w", encoding="utf-8") as output:
        result = subprocess.run(command, cwd=ROOT, env=env, stdout=output, stderr=output, timeout=180)
    passed, skipped = set(), set()
    for line in log.read_text().splitlines():
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        if event.get("Action") == "pass" and event.get("Test"):
            passed.add(event["Test"])
        if event.get("Action") == "skip":
            skipped.add(event.get("Test", "package"))
    if result.returncode != 0 or skipped or not required <= passed:
        raise ValueError("Не пройдены обязательные Go-проверки: " + ", ".join(sorted(required - passed | skipped)))
    return [{"id": name, "status": "PASS"} for name in sorted(required)]


def main() -> int:
    """Выполняет указанный в argv профиль и сохраняет фактический отчёт.

    Returns:
        Код 0 только при успехе; ошибки/недоступные предпосылки не выдаются за PASS."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--fixtures", type=Path, required=True)
    args = parser.parse_args()
    build, fixtures = args.build.resolve(), args.fixtures.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "scope": "E0-components", "environment": environment(), "headless": True,
              "native_input_validated": False, "end_to_end_sc_validated": [], "checks": []}
    try:
        worker = build / "bin" / ("uniedit-worker.exe" if os.name == "nt" else "uniedit-worker")
        if not worker.is_file():
            report.update(status="NOT_RUN", reason="Нет собранного worker")
        else:
            report["fixture_verification"] = verify(fixtures)
            if report["fixture_verification"]["profile"] != "acceptance":
                raise ValueError("Требуется полный контрольный профиль fixtures")
            manifest = json.loads((fixtures / "manifest.json").read_text())
            report["fixture_hashes"] = {item["path"]: item["sha256"] for item in manifest["files"]}
            module = importlib.util.spec_from_file_location("uniedit_build", ROOT / "scripts/build.py")
            builder = importlib.util.module_from_spec(module)
            module.loader.exec_module(builder)
            sdk = builder.validate_sdk(ROOT)
            env = os.environ.copy()
            env.update(GOTOOLCHAIN="go1.27.3", CGO_ENABLED="1", UNIEDIT_TEST_WORKER=str(worker),
                       UNIEDIT_TEST_FIXTURES=str(fixtures), GOPATH=str(ROOT / "build/cache/gopath"),
                       GOMODCACHE=str(ROOT / "build/cache/gomod"), GOCACHE=str(ROOT / "build/cache/gobuild"))
            env["PKG_CONFIG_PATH"] = str(build / "pkgconfig") + os.pathsep + env.get("PKG_CONFIG_PATH", "")
            prefix = builder.sdk_path(ROOT, sdk["core5compat_prefix"])
            key = "PATH" if os.name == "nt" else "DYLD_LIBRARY_PATH" if sys.platform == "darwin" else "LD_LIBRARY_PATH"
            env[key] = str(prefix / ("bin" if os.name == "nt" else "lib")) + os.pathsep + env.get(key, "")
            primitives = {"TestWindowMapRejectsStaleAndSyntheticInput", "TestNativeDeltaCannotDeleteAcrossSyntheticFragment",
                          "TestProjectionRetainsLogicalSelectionBeyondCurrentWindow", "TestViewportMapsLegacyAndUTF16WithoutRawUTF8Assumption",
                          "TestQtUTF16RejectsHalfSurrogateAndSyntheticMap", "TestViewportStopsAtWorkingBudgetWithoutPretendingEOF",
                          "TestReadProjectionLongLineIsPartialWithoutInventedLines", "TestMalformedIncompleteAndStaleManifestsAreRejected",
                          "TestDisabledGenerationCannotRetryImplicitly", "TestReadProjectionUTF16AddStoreHasNoRepeatedBOM",
                          "TestPieceDecoderCheckpointPreservesUTF16WithoutFileBOM"}
            report["checks"] += go_checks(["go", "test", "-json", "-count=1", "./internal/document", "./internal/view",
                "./internal/highlight", "./internal/source", "-run", "^(" + "|".join(sorted(primitives)) + ")$"], env,
                reports / "foundation-primitives.jsonl", primitives)
            integration = {"TestRootAndHistoryUseRealStateWorkerBackend", "TestFoundationLargeFixtureFragments",
                           "TestLexillaRunsInRealBulkWorkerAndSealsDurableCache"}
            integration_log = reports / "foundation-integration.jsonl"
            report["checks"] += go_checks(["go", "test", "-json", "-count=1", "-tags=integration", "./integration",
                "-run", "^(" + "|".join(sorted(integration)) + ")$"], env, integration_log, integration)
            output = "".join(json.loads(line).get("Output", "") for line in integration_log.read_text().splitlines()
                             if line.startswith("{"))
            report["fragments"] = extract(output, "UNIEDIT_FOUNDATION_FRAGMENTS=")
            # Не используем прежний PASS: каждый запуск пересобирает/перезапускает наборы.
            with (reports / "foundation-native-build.log").open("w", encoding="utf-8") as log:
                subprocess.run([sys.executable, str(ROOT / "scripts/test-native.py"), "--build", str(build),
                                "--suite", "all", "--headless"], cwd=ROOT, env=env, stdout=log, stderr=log,
                               check=True, timeout=600)
            native = json.loads((reports / "native-all-none.json").read_text())
            required = {"lex_equivalence_test", "big_file_view_test", "projection_test"}
            if native.get("status") != "PASS" or not required <= {test["name"] for test in native["tests"] if test["status"] == "PASS"}:
                raise ValueError("Не пройдены Native Lexilla/Browse/projection компоненты")
            report["checks"] += [{"id": name, "status": "PASS"} for name in sorted(required)]
            with (reports / "foundation-native-apply.log").open("w", encoding="utf-8") as log:
                subprocess.run([sys.executable, str(ROOT / "scripts/scenarios/native_apply.py"), "--build", str(build),
                                "--fixtures", str(fixtures)], cwd=ROOT, env=env, stdout=log, stderr=log,
                               check=True, timeout=900)
            apply = json.loads((reports / "native_apply.json").read_text())
            if apply.get("status") != "PASS":
                raise ValueError("Не пройден связанный root/history/Qt сценарий")
            report.update(status="PASS", native=native, apply=apply, ui_latency_ms=apply["ui_latency_ms"],
                          ui=apply["ui"], rss=apply["rss"], cache_state="warm; not evicted",
                          artifact_sha256=apply["artifact_sha256"])
            report["checks"] += apply["checks"]
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        report.update(status="FAIL", reason=type(error).__name__ + ": " + str(error))
    (reports / "foundation.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps(report, ensure_ascii=False), flush=True)
    return {"PASS": 0, "FAIL": 1, "NOT_RUN": 2}[report["status"]]


if __name__ == "__main__":
    raise SystemExit(main())
