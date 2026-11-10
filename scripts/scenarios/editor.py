#!/usr/bin/env python3
"""Приёмка фазы 3: реальные Qt/controller/workers, форматы и полный root больше ОЗУ."""

import sys
# CLI не добавляет каталог сценариев перед stdlib: json.py — соседний executable.
if __name__ == "__main__" and not __package__:
    sys.path.pop(0)

import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
from metrics import RssSampler, environment
from scenarios.native_apply import extract, terminate


def clone_fixture(source: Path, destination: Path) -> str:
    """Создаёт независимый writable файл без hardlink.

    Args:
        source: Неизменяемый fixture, который нельзя менять во время сценария.
        destination: Новое имя локальной рабочей копии.
    Returns:
        Метод копирования: Linux reflink или независимая потоковая копия.
    Raises:
        OSError: Копию создать не удалось; исходный файл не изменяется.
    """
    if sys.platform.startswith("linux"):
        import fcntl
        try:
            with source.open("rb") as original, destination.open("xb") as target:
                fcntl.ioctl(target.fileno(), 0x40049409, original.fileno())
            return "independent-reflink"
        except OSError:
            destination.unlink(missing_ok=True)
    shutil.copyfile(source, destination)
    return "independent-copy"


def run(binary: Path, pattern: str, env: dict, reports: Path, name: str, timeout: int) -> dict:
    """Запускает отдельный Qt process и сохраняет фактические stdout/stderr/RSS.

    Args:
        binary: Собранный исполняемый Qt test driver.
        pattern: Полное регулярное выражение имён запускаемых Go tests.
        env: Изолированное окружение toolchain/worker/fixtures.
        reports: Каталог артефактов текущей сборки.
        name: Безопасное локальное имя отчёта, задаваемое сценарием.
        timeout: Срок выполнения дочернего процесса в секундах.
    Returns:
        Словарь PASS, длительности, RSS дерева и имён файлов доказательств.
    Raises:
        ValueError: Ошибка теста или неполное измерение; успех не синтезируется.
        subprocess.SubprocessError: Истёк срок запуска/ожидания процесса.
    """
    output_path, errors_path = reports / (name + ".txt"), reports / (name + "-stderr.log")
    started = time.monotonic()
    print("Запуск: " + name, flush=True)
    with output_path.open("w", encoding="utf-8") as output, errors_path.open("w", encoding="utf-8") as errors:
        child = subprocess.Popen([str(binary), "-test.run=" + pattern, "-test.v", "-test.timeout=" + str(timeout) + "s"],
                                 cwd=ROOT, env=env, stdout=output, stderr=errors)
        sampler = RssSampler(child.pid).start()
        try:
            code = child.wait(timeout=timeout + 10)
        finally:
            if child.poll() is None:
                terminate(child)
            rss = sampler.stop()
    # RSS нужен и для FAIL: итоговый код теста не должен уничтожать измерение.
    (reports / (name + "-rss.json")).write_text(json.dumps(rss, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if code != 0:
        raise ValueError("Сценарий " + name + " завершился ошибкой; см. " + str(output_path))
    print("PASS: " + name + " (" + str(round(time.monotonic()-started, 2)) + " с)", flush=True)
    return {"status": "PASS", "duration_s": time.monotonic() - started, "rss": rss,
            "output": output_path.name, "diagnostics": errors_path.name}


def main() -> int:
    """Читает CLI args, проверяет артефакты и записывает editor.json.

    Returns:
        0 только после функциональной проверки и обоих полных Save, иначе 1.
        Ошибка/неполный запуск сохраняются в отчёте как FAIL.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--fixtures", type=Path, required=True)
    parser.add_argument("--native-smoke", action="store_true", help="Дополнительно проверить видимые окна текущего desktop")
    parser.add_argument("--binary", type=Path, help="Уже пересобранный test binary; по умолчанию сборка с -a")
    args = parser.parse_args()
    build, fixtures = args.build.resolve(), args.fixtures.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "scope": "phase3-US01-SC016-P1", "environment": environment(), "checks": [],
              "headless": True, "system_ime_daemon_validated": False, "gpu_validated": False,
              "native_platforms": {"linux": "current-host", "windows": "NOT_RUN", "macos": "NOT_RUN"},
              "cache_state": "warm; not evicted"}
    try:
        module = importlib.util.spec_from_file_location("uniedit_build", ROOT / "scripts/build.py")
        builder = importlib.util.module_from_spec(module)
        module.loader.exec_module(builder)
        sdk = builder.validate_sdk(ROOT)
        env = os.environ.copy()
        suffix = ".exe" if os.name == "nt" else ""
        worker = build / "bin" / ("uniedit-worker" + suffix)
        env.update(GOTOOLCHAIN="go1.27.3", CGO_ENABLED="1", UNIEDIT_TEST_WORKER=str(worker),
                   UNIEDIT_TEST_LOCAL_DIR=str(build), UNIEDIT_TEST_FIXTURES=str(fixtures),
                   GOPATH=str(build / "cache/gopath"), GOMODCACHE=str(build / "cache/gomod"),
                   GOCACHE=str(build / "cache/gobuild"))
        env["PKG_CONFIG_PATH"] = str(build / "pkgconfig") + os.pathsep + env.get("PKG_CONFIG_PATH", "")
        prefix = builder.sdk_path(ROOT, sdk["core5compat_prefix"])
        key = "PATH" if os.name == "nt" else "DYLD_LIBRARY_PATH" if sys.platform == "darwin" else "LD_LIBRARY_PATH"
        env[key] = str(prefix / ("bin" if os.name == "nt" else "lib")) + os.pathsep + env.get(key, "")
        binary = args.binary.resolve() if args.binary else build / "bin" / ("editor-qt.test" + suffix)
        if not args.binary:
            with (reports / "editor-build.log").open("w", encoding="utf-8") as log:
                subprocess.run(["go", "test", "-a", "-c", "-tags=integration", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, env=env, stdout=log, stderr=log, check=True, timeout=600)
        required = [binary, worker, build / "lib/libuniedit_ui.a", build / "lib/libuniedit_lex.a"]
        if any(not path.is_file() for path in required):
            raise ValueError("Нет необходимых артефактов сборки")
        # Этот набор выбирает конечный controller, а не только тесты доменной модели.
        pattern = "^(TestDesktop(EncodingBOMAndMixedEOLRoundTrip|EditsWholeRootAndSavesTwice|FullWindowedFullKeepsGlobalSelectionAndHistory|OpensCLIAndDropWithRealWorkersAndKeepsTabsAfterFileErrors|RestoresDirtyRootAndHistoryWithoutOverwritingExternalFile|CloseCancelDiscardSave|ModalIMEProtectsWithinFiveSeconds|EscAbortsStreamedPasteWithoutPartialRoot|ShutdownDuringDerivedStylingRestoresDirtyRoot|ProjectionRefusalKeepsBrowseAndRetries|CloseCancelsPreparingBase)|TestProjectionBudgetChangePreservesLogicalState|TestFindCurrentDirtyRootNoWrapAndReplaceOneUndo|TestSharedLexillaStylesReachEditorWithoutChangingText|TestDamagedStyleCacheDisablesColorAndKeepsEditing|TestOneLexillaBaselineIsSharedAcrossFullAndWindowed|TestClipboardResourceRefusalExportsWholeSelectionWithoutCut)$"
        if args.native_smoke:
            native_env = env | {"UNIEDIT_QT_NATIVE": "1"}
            if native_env.get("QT_QPA_PLATFORM") in {"offscreen", "minimal"}:
                native_env.pop("QT_QPA_PLATFORM")
            smoke = "^TestDesktop(CloseCancelDiscardSave|ModalIMEProtectsWithinFiveSeconds|EditsWholeRootAndSavesTwice)$"
            report["checks"].append({"id": "native-desktop-smoke", **run(binary, smoke, native_env, reports, "editor-native-desktop", 180)})
            report["native_desktop_smoke"] = "PASS"
        report["checks"].append({"id": "desktop-functional", **run(binary, pattern, env, reports, "editor-functional", 600)})
        manifest = json.loads((fixtures / "manifest.json").read_text())
        memory = manifest["memory_bytes"]
        if sys.platform.startswith("linux"):
            memory = int(next(line.split()[1] for line in Path("/proc/meminfo").read_text().splitlines()
                              if line.startswith("MemTotal:"))) * 1024
        report["physical_memory_bytes"] = memory
        for name, fixture in [("64mib", "large/edit-64mib.txt"), ("larger-than-memory", "large/larger-than-memory.log")]:
            original = fixtures / fixture
            size = original.stat().st_size
            if name == "64mib" and size != 64 << 20 or name == "larger-than-memory" and size <= memory:
                raise ValueError("Размер контрольного fixture не соответствует профилю")
            # Private work directory остаётся на том же локальном томе, что safe-publish.
            with tempfile.TemporaryDirectory(prefix="editor-" + name + "-", dir=build) as temporary:
                target = Path(temporary) / "input.txt"
                # Независимый oracle читается до запуска GUI watchdog: он проверяет
                # весь fixture, не использует hash, сообщённый приложением.
                expected = hashlib.sha256(b"X")
                original_hash = hashlib.sha256()
                with original.open("rb") as source:
                    while chunk := source.read(256 << 10):
                        expected.update(chunk)
                        original_hash.update(chunk)
                fixture_info = next(item for item in manifest["files"] if item["path"] == fixture)
                if original_hash.hexdigest() != fixture_info["sha256"]:
                    raise ValueError("Контрольный fixture изменён: " + fixture)
                expected_sha = expected.hexdigest()
                copy_method = clone_fixture(original, target)
                local = env | {"UNIEDIT_EDITOR_INPUT": str(target), "UNIEDIT_EDITOR_ORIGINAL": str(original), "UNIEDIT_EDITOR_EXPECTED_SHA256": expected_sha}
                result = run(binary, "^TestDesktopLargeRootAcceptance$", local, reports, "editor-" + name, 3600)
                measured = extract((reports / result["output"]).read_text(), "UNIEDIT_EDITOR_METRICS=")
                if measured["fixture_bytes"] != size or measured["saved_bytes"] != size + 1:
                    raise ValueError("Не подтверждён полный Save")
                result.update(id=name, fixture=fixture, fixture_bytes=size, copy_method=copy_method, expected_sha256=expected_sha, metrics=measured)
                report["checks"].append(result)
        report["artifact_sha256"] = {str(path.relative_to(build)): builder.digest(path) for path in required}
        report["status"] = "PASS"
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        report.update(status="FAIL", reason=type(error).__name__ + ": " + str(error))
    (reports / "editor.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    # Полные RSS пробы остаются в артефакте; stdout содержит компактное состояние.
    print(json.dumps({"status": report["status"], "report": str(reports / "editor.json"),
                      "checks": [{"id": x["id"], "status": x["status"]} for x in report["checks"]],
                      "reason": report.get("reason")}, ensure_ascii=False), flush=True)
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
