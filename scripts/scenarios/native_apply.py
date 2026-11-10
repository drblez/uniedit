#!/usr/bin/env python3
"""E0: реальные root/history/Qt примитивы, без заявления о готовности Save/Find."""

import sys
# CLI не добавляет каталог сценариев перед stdlib: json.py — соседний executable.
if __name__ == "__main__" and not __package__:
    sys.path.pop(0)

import argparse
import importlib.util
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
from metrics import RssSampler, environment, sample_tree, ui_summary


def extract(text: str, marker: str) -> dict:
    """Извлекает JSON из marker-строки Qt test stdout.

    Args:
        text: Полный stdout собственного теста.
        marker: Фиксированный префикс требуемой пробы.
    Returns:
        Декодированный dict либо исключение при отсутствии/порче."""
    matches = [line.split(marker, 1)[1] for line in text.splitlines() if marker in line]
    if len(matches) != 1:
        raise ValueError("Нет единственного подтверждённого отчёта компонента")
    value = json.loads(matches[0])
    if not isinstance(value, dict):
        raise ValueError("Некорректный отчёт компонента")
    return value


def terminate(child: subprocess.Popen) -> None:
    """Завершает собственную группу child при отказе harness.

    Args:
        child: Запущенный данным сценарием Popen.
    Returns:
        None; подтверждает wait либо сообщает ошибку, чужие процессы не выбирает."""
    if child.poll() is not None:
        return
    if os.name == "nt":
        subprocess.run(["taskkill", "/PID", str(child.pid), "/T", "/F"], check=True, timeout=5,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    else:
        # Workers имеют собственные process groups; одного killpg GUI недостаточно.
        pids = sample_tree(child.pid)["pids"]
        for pid in reversed(pids):
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
    child.wait(timeout=5)


def main() -> int:
    """Выполняет указанный в argv профиль и сохраняет фактический отчёт.

    Returns:
        Код 0 только при успехе; ошибки/недоступные предпосылки не выдаются за PASS."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--fixtures", type=Path, required=True)
    parser.add_argument("--binary", type=Path, help="Уже собранный актуальный Qt driver")
    args = parser.parse_args()
    build = args.build.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "scope": "E0-components", "environment": environment(), "headless": True,
              "native_input_validated": False, "end_to_end_sc_validated": [], "checks": []}
    try:
        suffix = ".exe" if os.name == "nt" else ""
        worker = build / "bin" / ("uniedit-worker" + suffix)
        required = [build / "lib/libuniedit_ui.a", build / "lib/libuniedit_lex.a", worker]
        if any(not path.is_file() for path in required):
            report.update(status="NOT_RUN", reason="Сначала требуется сборка native bridges и worker")
        else:
            module = importlib.util.spec_from_file_location("uniedit_build", ROOT / "scripts/build.py")
            builder = importlib.util.module_from_spec(module)
            module.loader.exec_module(builder)
            sdk = builder.validate_sdk(ROOT)
            env = os.environ.copy()
            env.update(GOTOOLCHAIN="go1.27.3", CGO_ENABLED="1", UNIEDIT_TEST_WORKER=str(worker),
                       UNIEDIT_MEASURE_NATIVE_APPLY="1",
                       GOPATH=str(ROOT / "build/cache/gopath"), GOMODCACHE=str(ROOT / "build/cache/gomod"),
                       GOCACHE=str(ROOT / "build/cache/gobuild"), STATICCHECK_CACHE=str(ROOT / "build/cache/staticcheck"))
            env["PKG_CONFIG_PATH"] = str(build / "pkgconfig") + os.pathsep + env.get("PKG_CONFIG_PATH", "")
            env.setdefault("CC", shutil.which("clang" if sys.platform == "darwin" else "gcc") or "")
            env.setdefault("CXX", shutil.which("clang++" if sys.platform == "darwin" else "g++") or "")
            prefix = builder.sdk_path(ROOT, sdk["core5compat_prefix"])
            key = "PATH" if os.name == "nt" else "DYLD_LIBRARY_PATH" if sys.platform == "darwin" else "LD_LIBRARY_PATH"
            env[key] = str(prefix / ("bin" if os.name == "nt" else "lib")) + os.pathsep + env.get(key, "")
            go = shutil.which("go")
            if not go or not env["CC"] or not env["CXX"]:
                raise ValueError("Нет согласованного Go/C/C++ toolchain")
            binary = args.binary.resolve() if args.binary else build / "bin" / ("foundation-qt.test" + suffix)
            compile_log = reports / "native-apply-build.log"
            with compile_log.open("w", encoding="utf-8") as log:
                # Внешние static archives не входят в Go cache key.
                if not args.binary:
                    subprocess.run([go, "test", "-a", "-c", "-tags=integration", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, env=env, stdout=log, stderr=log, check=True, timeout=600)
            native_log = reports / "native-apply-cpp-build.log"
            with native_log.open("w", encoding="utf-8") as log:
                subprocess.run([sys.executable, str(ROOT / "scripts/test-native.py"), "--build", str(build),
                                "--suite", "edit_latency", "--headless"], cwd=ROOT, env=env,
                               stdout=log, stderr=log, check=True, timeout=180)
            cpp = json.loads((reports / "native-edit_latency-none.json").read_text())
            if cpp.get("status") != "PASS":
                raise ValueError("Native latency test не пройден")
            native = extract((reports / "edit_latency_test-none.txt").read_text(), "UNIEDIT_NATIVE_METRICS=")
            native_ui = ui_summary(native["samples_ms"])
            if native_ui["p95_ms"] > 100 or native_ui["max_ms"] > 1000:
                raise ValueError("Native latency budget превышен")
            output_path, errors_path = reports / "native-apply-go.txt", reports / "native-apply-go-stderr.log"
            start = time.monotonic()
            with output_path.open("w", encoding="utf-8") as output, errors_path.open("w", encoding="utf-8") as errors:
                child = subprocess.Popen([str(binary), "-test.run=^TestRootNativeApply64MiBAndModeHistory$", "-test.v"],
                                         cwd=ROOT, env=env, stdout=output, stderr=errors)
                sampler = RssSampler(child.pid).start()
                try:
                    code = child.wait(timeout=220)
                finally:
                    if child.poll() is None:
                        terminate(child)
                    rss = sampler.stop()
            if code != 0:
                raise ValueError("Связанный Go/root/Qt сценарий завершился ошибкой")
            measured = extract(output_path.read_text(), "UNIEDIT_GO_QT_METRICS=")
            ui = ui_summary(measured["samples_ms"])
            if (ui["p95_ms"] > 100 or ui["max_ms"] > 1000 or measured["fixture_bytes"] != 64 << 20
                    or measured["ui_max_gap_ms"] > 1000 or measured["ui_heartbeats"] < 1
                    or measured.get("performance_enforced") is not True):
                raise ValueError("Не выполнены условия 64-МиБ E0-профиля")
            if max(len(sample["pids"]) for sample in rss["raw"]) < 5:
                raise ValueError("RSS не подтвердил GUI parent и четыре workers")
            report.update(status="PASS", duration_s=time.monotonic() - start, ui_latency_ms=measured["samples_ms"],
                          ui=ui, rss=rss, native=native, fixture_sha256=measured["fixture_sha256"],
                          cache_state="warm; not evicted", evidence=[str(output_path.relative_to(build)),
                          str((reports / "edit_latency_test-none.txt").relative_to(build))],
                          checks=[{"id": name, "status": "PASS"} for name in
                                  ["root-history-native-100-inputs", "full-windowed-full-logical-state",
                                   "global-root-undo-redo-projection", "native-only-redraw", "rss-process-tree"]])
            report["artifact_sha256"] = {str(path.relative_to(build)): builder.digest(path)
                                         for path in [binary, worker, build / "lib/libuniedit_ui.a",
                                                      build / "lib/libuniedit_lex.a"]}
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        report.update(status="FAIL", reason=type(error).__name__ + ": " + str(error))
    (reports / "native_apply.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps(report, ensure_ascii=False), flush=True)
    return {"PASS": 0, "FAIL": 1, "NOT_RUN": 2}[report["status"]]


if __name__ == "__main__":
    raise SystemExit(main())
