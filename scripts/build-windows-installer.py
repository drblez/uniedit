#!/usr/bin/env python3
"""Собирает Inno Setup installer только из прошедшей Windows CI сборки."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request

import build as builder
from windows_runtime import check_runtime
from windows_typing import check_typing
from windows_open import check_open

# Конфигурация установщика и pinned compiler находятся в checkout.
ROOT = Path(__file__).resolve().parents[1]


def _validate_build(build: Path, version: str) -> None:
    """Отклоняет чужую версию, неполную сборку или неуспешный Windows CI."""
    builder.validate_version(version)
    compiled = json.loads((build / "reports/build.json").read_text(encoding="utf-8"))
    tests = json.loads((build / "reports/windows-ci.json").read_text(encoding="utf-8"))
    if compiled.get("status") != "PASS" or compiled.get("scope") != "application-build" or compiled.get("version") != version:
        raise ValueError("Нет подтверждённой сборки указанной версии")
    required = {"go-test", "go-race", "go-vet", "qt-typing"}
    checks = tests.get("checks", [])
    if (tests.get("status") != "PASS" or tests.get("scope") != "windows-ci" or tests.get("native_windows") is not True
            or tests.get("runtime") != "PASS" or {c.get("id") for c in checks} != required
            or any(c.get("status") != "PASS" for c in checks)):
        raise ValueError("Для installer нужны PASS нативных Windows runtime/Go/race/vet и GUI ввода")
    for name in ["uniedit.exe", "uniedit-worker.exe", "Qt6Core.dll", "Qt6Core5Compat.dll", "platforms/qwindows.dll", "licenses/qt-build.json"]:
        if not (build / "bin" / name).is_file():
            raise ValueError("Отсутствует runtime installer: " + name)


def _compiler(output: Path) -> Path:
    """Загружает проверенный Inno Setup 6 и устанавливает его в каталог tools."""
    record = json.loads((ROOT / "packaging/windows/installer-toolchain.json").read_text(encoding="utf-8"))
    cache = output / "downloads"
    cache.mkdir(parents=True, exist_ok=True)
    archive = cache / record["filename"]
    if not archive.exists():
        if not record["url"].startswith("https://"):
            raise ValueError("Inno Setup требует HTTPS")
        temporary = archive.with_suffix(".download")
        try:
            with urllib.request.urlopen(record["url"], timeout=180) as response, temporary.open("wb") as stream:
                shutil.copyfileobj(response, stream)
            if builder.digest(temporary) != record["sha256"]:
                raise ValueError("Неверный SHA-256 Inno Setup")
            temporary.replace(archive)
        finally:
            temporary.unlink(missing_ok=True)
    if archive.is_symlink() or builder.digest(archive) != record["sha256"]:
        raise ValueError("Повреждённый кэш Inno Setup")
    tools = output / "tools/inno"
    builder.run([str(archive), "/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/SP-", "/DIR=" + str(tools)])
    compiler = tools / "ISCC.exe"
    if not compiler.is_file():
        raise ValueError("Inno Setup не установил ISCC.exe")
    return compiler


def _smoke(installer: Path, build: Path, output: Path, version: str) -> None:
    """Проверяет silent install, файлы, runtime и uninstall с сохранением личного файла."""
    reports = output / "reports"
    with tempfile.TemporaryDirectory(prefix="uniedit-install-", dir=output) as temporary:
        target = Path(temporary) / "UniEdit проверка установки"
        # Прямой запуск exe позволяет subprocess дождаться реального Setup,
        # /VERYSILENT исключает postinstall запуск редактора.
        builder.run([str(installer), "/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART", "/SP-",
                     "/DIR=" + str(target), "/LOG=" + str(reports / "install.log")])
        for original in (build / "bin").rglob("*"):
            if original.is_file():
                installed = target / original.relative_to(build / "bin")
                if not installed.is_file() or builder.digest(installed) != builder.digest(original):
                    raise ValueError("Установленный файл отличается: " + str(original.relative_to(build / "bin")))
        personal = target / "user-document.txt"
        personal.write_text("Личный файл пользователя\n", encoding="utf-8")
        try:
            if not check_runtime(target, reports / "installed-runtime", version):
                raise ValueError("Установленный runtime не прошёл проверку")
            if not check_typing(target, reports / "installed-typing"):
                raise ValueError("Ввод установленного приложения не прошёл проверку")
            if not check_open(target, reports / "installed-open"):
                raise ValueError("Открытие из Windows Shell установленного приложения не прошло проверку")
        finally:
            uninstaller = target / "unins000.exe"
            if uninstaller.exists():
                builder.run([str(uninstaller), "/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART",
                             "/LOG=" + str(reports / "uninstall.log")])
        # Uninstall может завершить перенос своего running exe асинхронно,
        # но файлы приложения должны быть удалены к его успешному выходу.
        deadline = time.monotonic() + 30
        while (target / "uniedit.exe").exists() and time.monotonic() < deadline:
            time.sleep(0.1)
        for original in (build / "bin").rglob("*"):
            if original.is_file() and (target / original.relative_to(build / "bin")).exists():
                raise ValueError("Uninstall оставил файл приложения: " + str(original.relative_to(build / "bin")))
        if not personal.is_file() or personal.read_text(encoding="utf-8") != "Личный файл пользователя\n":
            raise ValueError("Uninstall удалил личный файл пользователя")


def main() -> int:
    """Собирает и испытывает installer, записывает SHA-256 и release notes.

    Args:
        Нет; CLI задаёт --build, --version, --output.
    Returns:
        0 только при пройденном Windows CI и успешной установке/удалении; иначе 1.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--build", type=Path, required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    output = args.output.resolve()
    (output / "reports").mkdir(parents=True, exist_ok=True)
    report = {"status": "FAIL", "scope": "windows-installer", "version": args.version}
    try:
        if platform.system() != "Windows":
            raise ValueError("Нужен нативный Windows runner")
        build = args.build.resolve()
        _validate_build(build, args.version)
        compiler = _compiler(output)
        numeric = args.version.split("-", 1)[0] + ".0"
        builder.run([str(compiler), "/Qp", "/DAppVersion=" + args.version, "/DNumericVersion=" + numeric,
                     "/DInputDir=" + str(build / "bin"), "/DOutputDir=" + str(output),
                     str(ROOT / "packaging/windows/uniedit.iss")])
        installer = output / ("UniEdit-" + args.version + "-windows-amd64-setup.exe")
        if not installer.is_file():
            raise ValueError("ISCC не создал installer")
        _smoke(installer, build, output, args.version)
        checksum = builder.digest(installer)
        installer.with_suffix(".exe.sha256").write_text(checksum + "  " + installer.name + "\n", encoding="utf-8")
        notes = (f"UniEdit {args.version} — предварительный выпуск для Windows x64.\n\n"
                 "Открытие из Windows Shell передаёт файл уже работающему редактору; второй сеанс не создаётся.\n"
                 "Читаемые файлы без права записи открываются только для чтения.\n"
                 "Проверены cold/warm ShellExecuteEx, Unicode/пробелы, dirty вкладка и ReadOnly-ввод.\n\n"
                 "Исправлены задержка набора, потеря быстрых IME commit и пересоздание текстового окна.\n"
                 "Символы показываются до дискового ACK; Save и Undo сохраняют порядок ввода.\n\n"
                 "Установка для текущего пользователя, оба exe, Qt/MinGW runtime, ярлыки и удаление.\n"
                 "Нативные Windows build/runtime/Go/race/vet/GUI typing и install/input/uninstall: PASS.\n"
                 "Проверены новый буфер, русские клавиши/IME/WM_CHAR и SendInput установленного exe.\n"
                 "Владелец файла, DACL и дополнительные потоки ADS проверены тестами сохранения.\n\n"
                 "Ограничения: установщик не подписан Authenticode; полная пользовательская/IME "
                 "приёмка и нативная macOS-приёмка не выполнены. Два отдельных Go-профиля "
                 "(regexp cost и большой JSON) не входят в этот запуск CI.\n\n"
                 f"SHA-256: `{checksum}`\n")
        (output / "RELEASE-NOTES.md").write_text(notes, encoding="utf-8")
        report.update(status="PASS", installer=installer.name, sha256=checksum,
                      iscc_sha256=builder.digest(compiler), signature="NOT_CONFIGURED", install_uninstall="PASS", installed_input="PASS", installed_open="PASS",
                      commit=os.environ.get("GITHUB_SHA", ""))
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        report["reason"] = str(exc)
        print(str(exc), file=sys.stderr)
    (output / "installer.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(report, ensure_ascii=False), flush=True)
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
