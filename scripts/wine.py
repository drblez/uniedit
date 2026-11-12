#!/usr/bin/env python3
"""Запускает Windows-инструменты в локальном Wine-комплекте UniEdit на Linux."""

from __future__ import annotations

import argparse
import os
from pathlib import Path
import subprocess

# Корень checkout определяет все пути без изменения системного PATH.
ROOT = Path(__file__).resolve().parents[1]
# Отдельный каталог Windows SDK, prefix, кэша и результатов.
BASE = ROOT / "build/windows"


def _windows(path: Path) -> str:
    """Возвращает Windows-путь через стандартное Wine-сопоставление Z: корню Linux."""
    return "Z:" + path.resolve().as_posix()


def _environment() -> tuple[dict[str, str], list[Path]]:
    """Готовит окружение отдельного prefix и каталоги согласованного Windows kit."""
    # GOROOT/test содержит compiler fixtures с намеренно неверными Go-пакетами.
    # Граница модуля исключает SDK из go test ./... основного checkout.
    sdk = BASE / "tools/go"
    if sdk.is_dir() and not (sdk / "go.mod").exists():
        (sdk / "go.mod").write_text("module uniedit.local/windows-go-sdk\n\ngo 1.27.3\n", encoding="utf-8")
    directories = [BASE / "qt-compat/bin", BASE / "qt/6.12.0/mingw_64/bin",
                   BASE / "tools/Tools/mingw1510_64/bin", BASE / "tools/go/bin",
                   BASE / "tools/python", BASE / "tools/cmake-4.4.5-windows-x86_64/bin",
                   BASE / "tools/ninja", BASE / "tools/pkgconf/PFiles64/pkgconf-3.0.10"]
    env = os.environ.copy()
    env.update(WINEPREFIX=str(BASE / "prefix"), WINEARCH="win64", WINEDEBUG="-all",
               WINEDLLOVERRIDES="winemenubuilder.exe,mscoree,mshtml=d",
               WINEPATH=";".join(_windows(p) for p in directories),
               GOTOOLCHAIN="local", GOOS="windows", GOARCH="amd64", CGO_ENABLED="1",
               PYTHONUTF8="1", PYTHONIOENCODING="utf-8",
               GOPATH=_windows(BASE / "cache/gopath"),
               GOCACHE=_windows(BASE / "cache/gobuild"),
               GOMODCACHE=_windows(ROOT / "build/cache/gomod"),
               UNIEDIT_QT_SDK=_windows(BASE / "qt-build.json"),
               PKG_CONFIG=_windows(directories[-1] / "pkgconf.exe"),
               PKG_CONFIG_PATH=";".join(_windows(p) for p in
                                       [BASE / "product/pkgconfig", BASE / "qt-compat/lib/pkgconfig",
                                        BASE / "qt/6.12.0/mingw_64/lib/pkgconfig"]),
               CC=_windows(directories[2] / "gcc.exe"),
               CXX=_windows(directories[2] / "g++.exe"))
    # Linux env.sh может быть загружен вызывающим shell. Его пути .so и .pc
    # не должны выбирать библиотеки Linux для Windows CGO.
    env.pop("LD_LIBRARY_PATH", None)
    for key in ["QT_PLUGIN_PATH", "QT_QPA_PLATFORM_PLUGIN_PATH", "QT_QPA_PLATFORMTHEME", "QML2_IMPORT_PATH"]:
        env.pop(key, None)
    if env.get("QT_QPA_PLATFORM") not in {"windows", "offscreen", "minimal"}:
        env["QT_QPA_PLATFORM"] = "windows"
    env["PKG_CONFIG_LIBDIR"] = env["PKG_CONFIG_PATH"]
    return env, directories


def main() -> int:
    """Запускает выбранную команду или проверку версий локального Windows kit.

    Args:
        Нет; параметры командной строки читает argparse.
    Returns:
        Код Windows-процесса, 0 после успешной проверки либо 1 при отсутствии kit.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true", help="Проверить версии установленных инструментов")
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    wine = BASE / "tools/wine/usr/bin/wine"
    env, directories = _environment()
    commands = [["python.exe", "--version"], ["go.exe", "version"],
                ["gcc.exe", "-dumpfullversion", "-dumpversion"], ["g++.exe", "-dumpmachine"],
                ["mingw32-make.exe", "--version"], ["qmake.exe", "-query", "QT_VERSION"],
                ["cmake.exe", "--version"], ["ninja.exe", "--version"],
                ["pkgconf.exe", "--version"]] if args.check else [args.command]
    if not args.check and not args.command:
        parser.error("укажите Windows-команду или --check")
    try:
        for command in commands:
            if command and command[0] == "--":
                command = command[1:]
            if not command:
                parser.error("после -- требуется команда")
            executable = next((p / command[0] for p in directories if (p / command[0]).is_file()), None)
            program = _windows(executable) if executable else command[0]
            # /VERYSILENT и /DName=value — Windows switches, а не Linux paths.
            arguments = [_windows(Path(a)) if Path(a).is_absolute() and Path(a).exists() else a for a in command[1:]]
            result = subprocess.run([str(wine), program, *arguments], cwd=ROOT, env=env)
            if result.returncode:
                return result.returncode
        return 0
    except OSError as exc:
        print("Windows kit не подготовлен:", exc)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
