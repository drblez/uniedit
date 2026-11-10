#!/usr/bin/env python3
"""SC-011/privacy: реальный seccomp offline и трасса собственных Qt/worker процессов."""
from __future__ import annotations

import sys
if __name__ == "__main__" and not __package__:
    sys.path.pop(0)
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
from metrics import environment


def inspect_trace(path: Path, allowed: set[str]) -> dict:
    """Проверяет kernel trace: только нужные exec, Unix sockets, XXE без file open.

    Args:
        path: Фактический JSONL trace только собственного дерева процессов.
        allowed: Абсолютные имена test drivers и worker.
    Returns:
        Численные счётчики, без содержимого/поисковых строк.
    Raises:
        ValueError: Внешний exec/network либо чтение sentinel worker-ом.
    """
    worker_threads: set[int] = set()
    roots, executions, opens, sockets, exits = set(), 0, 0, 0, 0
    for line in path.read_text().splitlines():
        item = json.loads(line)
        if item["kind"] == "clone":
            if item["parent"] in worker_threads:
                worker_threads.add(item["child"])
            continue
        if item["kind"] == "exit":
            exits += 1
            continue
        if item.get("phase") != "entry":
            continue
        call = item["call"]
        if call in {"execve", "execveat"}:
            name = item.get("path", "")
            if name not in allowed:
                raise ValueError("Непредусмотренный executable в дереве приложения")
            executions += 1
            if Path(name).name == "uniedit-worker":
                worker_threads.add(item["pid"])
                roots.add(item["pid"])
        if call == "socket":
            sockets += 1
            if item["family"] != 1:
                raise ValueError("Приложение пыталось создать внешний сетевой сокет")
        if call in {"open", "openat", "openat2"}:
            opens += 1
            if item["pid"] in worker_threads and "external-sentinel.txt" in item.get("path", ""):
                raise ValueError("XML engine открыл внешний sentinel")
    if executions == 0 or not roots or exits == 0:
        raise ValueError("Неполная трасса процессов/exec/выходов")
    return {"status": "PASS", "worker_roots": len(roots), "worker_threads": len(worker_threads),
            "exec_calls": executions, "file_open_calls": opens, "unix_socket_calls": sockets,
            "external_network_calls": 0, "worker_xxe_file_opens": 0, "exit_events": exits,
            "trace": path.name}


def traced_run(wrapper: Path, binary: Path, pattern: str, env: dict, reports: Path, name: str, timeout: int) -> dict:
    """Запускает настоящий test driver после seccomp с bounded harness сроком.

    Args:
        wrapper: Собранный собственный offline_exec.c с ptrace своих потомков.
        binary: Qt либо integration driver; pattern: Имена тестов.
        env: Изолированное окружение; reports/name: Доказательства.
        timeout: Срок harness, не продуктовое ограничение данных.
    Returns:
        Статус/время/trace counters после подтверждённого exit code 0.
    """
    trace = reports / (name + "-trace.jsonl")
    trace.unlink(missing_ok=True)
    log = reports / (name + ".log")
    started = time.monotonic()
    command = [str(wrapper), "--trace", str(trace), "--", str(binary), "-test.v", "-test.run=" + pattern,
               "-test.timeout=" + str(timeout - 10) + "s"]
    print("Offline/trace: " + name, flush=True)
    with log.open("w") as output:
        subprocess.run(command, cwd=ROOT, env=env, stdout=output, stderr=output, check=True, timeout=timeout)
    if "PASS" not in log.read_text():
        raise ValueError("Нет фактического PASS test driver")
    result = inspect_trace(trace, {str(binary), env["UNIEDIT_TEST_WORKER"]})
    result.update(duration_s=time.monotonic() - started, log=log.name)
    return result


def main() -> int:
    """Сохраняет offline-security.json; неподтверждённая изоляция — FAIL.

    Returns:
        0 только при seccomp probe + trace реального Qt/worker + privacy PASS.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--binary", type=Path)
    parser.add_argument("--integration-binary", type=Path)
    args = parser.parse_args()
    build = args.build.resolve()
    reports = build / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"schema": 1, "environment": environment(), "checks": [], "headless": True,
              "isolation": "Linux seccomp inherited by every child, only AF_UNIX sockets allowed",
              "observability": "ptrace only own descendants; file/network/exec metadata, no read/write payload"}
    try:
        if not sys.platform.startswith("linux"):
            raise ValueError("Этот системный offline harness проверяется на текущем Linux хосте")
        wrapper = build / "bin/offline-exec"
        subprocess.run([os.environ.get("CC", "cc"), "-std=c11", "-O2", "-Wall", "-Wextra", "-o", str(wrapper),
                        str(ROOT / "scripts/native/offline_exec.c")], check=True, timeout=60)
        probe = json.loads(subprocess.check_output([str(wrapper), "--probe"], text=True, timeout=5))
        if probe != {"offline": True, "unix_ipc": True}:
            raise ValueError("Не подтверждены запрет IPv4/IPv6 и доступность IPC")
        report["checks"].append({"id": "seccomp-probe", "status": "PASS", **probe})
        binary = args.binary.resolve() if args.binary else build / "bin/offline-qt.test"
        integration = args.integration_binary.resolve() if args.integration_binary else build / "bin/privacy-integration.test"
        if not args.binary:
            with (reports / "offline-qt-build.log").open("w") as log:
                subprocess.run(["go", "test", "-tags", "integration", "-a", "-c", "-o", str(binary), "./integration/qt"],
                               cwd=ROOT, stdout=log, stderr=log, check=True, timeout=600)
        if not args.integration_binary:
            with (reports / "privacy-build.log").open("w") as log:
                subprocess.run(["go", "test", "-tags", "integration", "-c", "-o", str(integration), "./integration"],
                               cwd=ROOT, stdout=log, stderr=log, check=True, timeout=600)
        env = os.environ.copy()
        env.update(UNIEDIT_TEST_WORKER=str(build / "bin/uniedit-worker"), UNIEDIT_TEST_LOCAL_DIR=str(build),
                   QT_QPA_PLATFORM="offscreen", QT_QPA_PLATFORMTHEME="generic", QT_STYLE_OVERRIDE="Fusion", QT_IM_MODULE="compose")
        with tempfile.TemporaryDirectory(prefix="offline-profile-", dir=build) as temporary:
            profile = Path(temporary)
            env.update(XDG_CONFIG_HOME=str(profile / "config"), XDG_STATE_HOME=str(profile / "state"),
                       XDG_CACHE_HOME=str(profile / "cache"))
            report["checks"].append({"id": "private-state-xxe-diagnostics", **traced_run(wrapper, integration,
                "^TestPrivacyDiagnosticsAndXXE$", env, reports, "offline-privacy", 120)})
            pattern = "^(TestDesktopSearchScopesUseDirtyBuffersAndDiskIndependently|TestDesktopRestoresDirtyRootAndHistoryWithoutOverwritingExternalFile|TestJSONNativeFormatValidateQueryUndo|TestXMLNativeFormatQueryAndUndo|TestXMLNativeUnsafeAndXXE|TestStructureXMLXPathSharedRoot)$"
            report["checks"].append({"id": "offline-open-search-json-xml-recovery", **traced_run(wrapper, binary,
                pattern, env, reports, "offline-desktop", 600)})
        report["artifacts"] = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in [binary, integration, wrapper]}
        report["status"] = "PASS"
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report.update(status="FAIL", reason=str(exc))
    (reports / "offline-security.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({"status": report["status"], "reason": report.get("reason", "")}, ensure_ascii=False))
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
