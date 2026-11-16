#!/usr/bin/env python3
"""Воспроизводимая сборка native-компонентов и двух бинарей UniEdit."""

from __future__ import annotations

import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shlex
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]


def digest(path: Path) -> str:
    """Вычисляет SHA-256 обычного файла.

    Args:
        path: Файл для потокового чтения.
    Returns:
        Hex сумма; ошибки открытия/чтения передаются вызывающему."""
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def run(command: list[str], *, cwd: Path | None = None, env: dict | None = None, capture: bool = False) -> str:
    """Выполняет toolchain команду без shell с ограничением harness 1800 с.

    Args:
        command: Закрытый список аргументов executable.
        cwd: Рабочий каталог либо текущий.
        env: Явное окружение либо наследуемое.
        capture: Захватить stdout вместо показа.
    Returns:
        Обрезанный stdout при capture, иначе пустая строка.
    Raises:
        subprocess.SubprocessError: Ошибка/timeout команды."""
    result = subprocess.run(command, cwd=cwd, env=env, check=True, timeout=1800,
                            text=True, stdout=subprocess.PIPE if capture else None)
    return result.stdout.strip() if capture else ""


def sdk_path(root: Path, value: str) -> Path:
    """Разрешает путь компонента SDK.

    Args:
        root: Корень checkout.
        value: Абсолютный либо относительно root путь.
    Returns:
        Path без открытия/изменения файлов."""
    path = Path(value)
    return path if path.is_absolute() else root / path


def validate_sdk(root: Path) -> dict:
    """Проверяет lock/patch/kit и хеши текущего SDK.

    Args:
        root: Checkout с manifest.json и qt-build.json.
    Returns:
        Проверенный словарь SDK.
    Raises:
        ValueError: Несогласованный состав, версия, происхождение или hash."""
    manifest_file = root / "third_party/manifest.json"
    manifest = json.loads(manifest_file.read_text(encoding="utf-8"))
    sdk_file = sdk_path(root, os.environ.get("UNIEDIT_QT_SDK", "third_party/qt-build.json"))
    sdk = json.loads(sdk_file.read_text(encoding="utf-8"))
    if manifest.get("schema") != 1 or sdk.get("schema") != 1:
        raise ValueError("Неподдерживаемая схема manifest/SDK")
    if sdk.get("manifest_sha256") != digest(manifest_file):
        raise ValueError("SDK не соответствует текущему manifest")
    base = next(c for c in manifest["components"] if c["name"] == "qtbase")
    compat = next(c for c in manifest["components"] if c["name"] == "qt5compat")
    patch = next(c for c in manifest["components"] if c["name"] == "qt5compat-security-patch")
    if sdk.get("qt_version") != base["version"] or sdk["source"].get("patch_sha256") != patch["archive"]["sha256"]:
        raise ValueError("Версия Qt или обязательное исправление не подтверждены")
    context = hashlib.sha256(json.dumps(patch.get("context_adjustments", {}), sort_keys=True).encode()).hexdigest()
    if sdk["source"].get("archive_sha256") != compat["archive"]["sha256"] or sdk["source"].get("context_sha256") != context:
        raise ValueError("Происхождение исходников или адаптации исправлений не подтверждены")
    expected = patch["apply_order"]
    if [p["file"] for p in sdk["source"].get("patches", [])] != expected:
        raise ValueError("Применены не все обязательные исправления Qt")
    libraries = sdk["libraries"]
    if {lib["module"] for lib in libraries} != {"Core", "Gui", "Widgets", "Core5Compat"}:
        raise ValueError("Некорректный состав Qt SDK")
    for lib in [*libraries, sdk["qmake"]]:
        path = sdk_path(root, lib["path"])
        if not path.is_file() or digest(path) != lib["sha256"]:
            raise ValueError("Изменён или отсутствует проверенный компонент SDK: " + lib["path"])
    if sdk["host_os"] != platform.system() or sdk["host_arch"] != platform.machine():
        raise ValueError("SDK подготовлен для другой ОС/архитектуры")
    return sdk


def macos_sdk(prefix: Path) -> dict:
    """Описывает установленный комплект Qt для сборки разработки на macOS."""
    if sys.platform != "darwin":
        raise ValueError("--qt-prefix предназначен для установленного Qt на macOS")
    prefix = prefix.resolve()
    qmake = prefix / "bin/qmake"
    version = run([str(qmake), "-query", "QT_VERSION"], capture=True)
    if not version.startswith("6.") or tuple(map(int, version.split("."))) < (6, 7, 0):
        raise ValueError("Для этой сборки нужен Qt 6.7 или новее в пределах Qt 6")
    frameworks = run([str(qmake), "-query", "QT_INSTALL_LIBS"], capture=True)
    return {"qt_version": version, "core5compat_prefix": str(prefix),
            "frameworks": frameworks, "qmake": {"path": str(qmake)}}


def validate_kit(spec: str, cc_target: str, cxx_target: str, version: str, system: str,
                 windows_gcc_version: str = "13.1.0") -> None:
    """Проверяет единый ABI компиляторов и Qt.

    Args:
        spec: QMAKE_XSPEC.
        cc_target: Target C compiler.
        cxx_target: Target C++ compiler.
        version: Версия C compiler.
        system: Linux/Windows/Darwin текущего хоста.
        windows_gcc_version: Закреплённая в выбранном Windows SDK версия GCC.
    Returns:
        None; несовместимый kit отклоняется ValueError."""
    if cc_target != cxx_target:
        raise ValueError("C и C++ компиляторы принадлежат разным kit")
    if system == "Windows":
        # Старый SDK использует 13.1. Новый официальный Qt 6.12 сообщает 15.1
        # в qconfig.pri, хотя его installer metadata всё ещё указывает 13.1.
        # Версия задаётся отдельно для SDK: это не разрешение смешивать kit/CRT.
        if (windows_gcc_version not in {"13.1.0", "15.1.0"} or spec != "win32-g++"
                or "mingw" not in cxx_target or version != windows_gcc_version):
            raise ValueError("Windows требует согласованный MinGW-w64 " + windows_gcc_version + ", не MSVC")
    elif system == "Darwin":
        if spec != "macx-clang" or "darwin" not in cxx_target:
            raise ValueError("macOS требует согласованный Qt/Clang kit")
    elif not spec.startswith("linux-g++") or "linux" not in cxx_target:
        raise ValueError("Linux требует согласованный Qt/GCC kit")


def validate_version(value: str) -> str:
    """Проверяет версию приложения для linker, установщика и имени release asset.

    Args:
        value: SemVer без префикса v, с необязательным prerelease суффиксом.
    Returns:
        Исходная строка; неверный формат или числа вне Windows WORD дают ValueError.
    """
    match = re.fullmatch(r"(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?", value)
    if not match or any(int(n) > 65535 for n in match.groups()):
        raise ValueError("Нужна версия major.minor.patch[-prerelease] с числами до 65535")
    return value


def shell_environment(values: dict[str, str], kind: str) -> str:
    """Формирует quoted окружение только процесса.

    Args:
        values: Имена и значения переменных выбранного toolchain.
        kind: sh либо powershell.
    Returns:
        Текст команд с корректным quoting и сохранением прежних search paths."""
    lines = ["# Окружение только текущего процесса; системные настройки не меняются."]
    prepend = {"PATH", "PKG_CONFIG_PATH", "LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH", "DYLD_FRAMEWORK_PATH"}
    for key, value in values.items():
        if kind == "sh":
            suffix = f':"${{{key}:-}}"' if key in prepend else ""
            lines.append(f"export {key}={shlex.quote(value)}{suffix}")
        else:
            quoted = "'" + value.replace("'", "''") + "'"
            suffix = f" + [IO.Path]::PathSeparator + $env:{key}" if key in prepend else ""
            lines.append(f"$env:{key} = {quoted}{suffix}")
    return "\n".join(lines) + "\n"


def pc_quote(value: Path | str) -> str:
    # pkg-config передаёт C-кавычки в cgo; пробелы не превращаются в новые флаги.
    """Экранирует путь для pkg-config/cgo.

    Args:
        value: Строка либо Path одного флага.
    Returns:
        C-quoted строка, сохраняющая пробелы и обратные слеши."""
    return '"' + str(value).replace("\\", "\\\\").replace('"', '\\"') + '"'


def pkg_config_files(output: Path, sdk: dict) -> None:
    """Пишет consumer .pc для статических мостов.

    Args:
        output: Каталог build с lib и pkgconfig.
        sdk: Проверенное описание Qt/Core5Compat.
    Returns:
        None; ошибки файлов передаются вызывающему."""
    directory = output / "pkgconfig"
    directory.mkdir(parents=True, exist_ok=True)
    runtime = "-lc++" if sys.platform == "darwin" else "-lstdc++"
    if sys.platform.startswith("linux"):
        runtime += " -lm"
    prefix = sdk_path(ROOT, sdk["core5compat_prefix"])
    include = prefix / "include/qt6"
    if not include.exists():
        include = prefix / "include"
    common = "Version: 1\n"
    ui = ("Name: uniedit-ui\nDescription: Статический мост Qt/Scintilla UniEdit\n" + common
          + "Requires: Qt6Widgets Qt6Core5Compat\n"
          + f"Libs: -L{pc_quote(output / 'lib')} -luniedit_ui -lScintillaEditBase -L{pc_quote(prefix / 'lib')} {runtime}\n"
          + f"Cflags: -I{pc_quote(ROOT / 'native/ui')} -I{pc_quote(include)}\n")
    lex = ("Name: uniedit-lex\nDescription: Статический мост Lexilla без Qt\n" + common
           + f"Libs: -L{pc_quote(output / 'lib')} -luniedit_lex -llexilla {runtime}\n"
           + f"Cflags: -I{pc_quote(ROOT / 'native/lex')}\n")
    (directory / "uniedit-ui.pc").write_text(ui, encoding="utf-8")
    (directory / "uniedit-lex.pc").write_text(lex, encoding="utf-8")
    if "frameworks" in sdk:
        frameworks = Path(sdk["frameworks"])
        for module, requires in [("Core", ""), ("Gui", "Qt6Core"), ("Widgets", "Qt6Gui"),
                                 ("Core5Compat", "Qt6Core"), ("Test", "Qt6Core")]:
            framework = "Qt" + module
            headers = frameworks / (framework + ".framework/Headers")
            text = (f"Name: Qt6 {module}\nDescription: Модуль Qt {module}\n"
                    f"Version: {sdk['qt_version']}\nRequires: {requires}\n"
                    f"Libs: -F{pc_quote(frameworks)} -framework {framework}\n"
                    f"Cflags: -F{pc_quote(frameworks)} -I{pc_quote(headers)} -DQT_{module.upper()}_LIB\n")
            (directory / ("Qt6" + module + ".pc")).write_text(text, encoding="utf-8")


def build_cpp_archive(sources: list[Path], includes: list[Path], target: Path, cxx: str, ar: str, jobs: int, mode: str) -> None:
    """Собирает архив native исходников согласованным kit.

    Args:
        sources: Файлы C++ в стабильном порядке.
        includes: Каталоги заголовков.
        target: Итоговый архив.
        cxx: C++ executable.
        ar: Архиватор того же kit.
        jobs: Число одновременно компилируемых единиц.
        mode: release либо debug.
    Returns:
        None; неуспешная сборка не заменяет итоговый архив."""
    objects = target.parent.parent / "obj" / target.stem
    objects.mkdir(parents=True, exist_ok=True)
    flags = ["-std=c++17", "-O2" if mode == "release" else "-O0", "-DNDEBUG" if mode == "release" else "-g"]
    if os.name != "nt":
        flags += ["-fPIC", "-fvisibility=hidden"]
    flags += ["-I" + str(p) for p in includes]
    def compile_one(item: tuple[int, Path]) -> Path:
        """Компилирует одну пару ordinal/source в отдельный object и возвращает его Path."""
        index, source = item
        obj = objects / f"{index:04d}-{source.stem}.o"
        run([cxx, *flags, "-c", str(source), "-o", str(obj)])
        return obj
    with ThreadPoolExecutor(max_workers=jobs) as pool:
        built = list(pool.map(compile_one, enumerate(sources)))
    response = objects / "archive.rsp"
    # ar разбирает @-файл по правилам libiberty: обратная косая черта экранирует
    # следующий символ, поэтому пути Windows записываются с прямыми косыми.
    response.write_text("\n".join(shlex.quote(p.as_posix()) for p in built) + "\n", encoding="utf-8")
    temporary = target.with_suffix(".a.new")
    temporary.unlink(missing_ok=True)
    members = [str(p) for p in built] if sys.platform == "darwin" else ["@" + str(response)]
    run([ar, "rcs", str(temporary), *members])
    temporary.replace(target)


def build_qt(project: Path, output: Path, sdk: dict, jobs: int, mode: str, target: str) -> None:
    """Собирает статический Qt bridge через проверенный qmake.

    Args:
        project: Исходный .pro.
        output: Корень build.
        sdk: Проверенное описание Qt.
        jobs: Параллелизм make.
        mode: release/debug.
        target: Имя архива и отдельного object каталога.
    Returns:
        None; ошибки qmake/make прерывают сборку."""
    directory = output / "obj" / target
    directory.mkdir(parents=True, exist_ok=True)
    qmake = str(sdk_path(ROOT, sdk["qmake"]["path"]))
    run([qmake, "CONFIG+=staticlib", "CONFIG-=shared", "CONFIG+=" + mode, str(project),
         "-after", "CONFIG-=lib_bundle", "DEFINES+=EXPORT_IMPORT_API=", "DESTDIR=" + str(output / "lib"),
         "TARGET=" + target, "QMAKE_CXXFLAGS+=-std=c++17"], cwd=directory)
    make = shutil.which("mingw32-make" if os.name == "nt" else "make")
    if not make:
        raise ValueError("Не найден make выбранного Qt kit")
    run([make, "-s", "-j" + str(jobs)], cwd=directory)


def main() -> int:
    """Собирает CLI из argv и пишет build.json с фактическими стадиями.

    Returns:
        Код 0 для успешного выбранного объёма, 1 при отказе; секреты не записывает."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mode", choices=["release", "debug"], default="release")
    parser.add_argument("--output", type=Path, default=ROOT / "build")
    parser.add_argument("--emit-env", choices=["sh", "powershell"], default="powershell" if os.name == "nt" else "sh")
    parser.add_argument("--native-only", action="store_true")
    parser.add_argument("--qt-prefix", type=Path, help="Установленный Qt для сборки разработки на macOS")
    parser.add_argument("--jobs", type=int, default=2)
    parser.add_argument("--version", default=(ROOT / "VERSION").read_text(encoding="utf-8").strip())
    args = parser.parse_args()
    try:
        validate_version(args.version)
        if not 1 <= args.jobs <= 4:
            raise ValueError("Число работников сборки должно быть от 1 до 4")
        if os.environ.get("GOEXPERIMENT"):
            raise ValueError("Контрольная сборка требует Go без GOEXPERIMENT")
        output = args.output.resolve()
        output.mkdir(parents=True, exist_ok=True)
        for name in ["lib", "bin", "reports"]:
            (output / name).mkdir(exist_ok=True)
        if args.qt_prefix:
            sdk = macos_sdk(args.qt_prefix)
            version = sdk["qt_version"]
        else:
            sdk = validate_sdk(ROOT)
            version = run([str(sdk_path(ROOT, sdk["qmake"]["path"])), "-query", "QT_VERSION"], capture=True)
            if version != sdk["qt_version"]:
                raise ValueError("qmake сообщает другую версию Qt")
        qmake = sdk_path(ROOT, sdk["qmake"]["path"])
        cxx = shutil.which("clang++" if sys.platform == "darwin" else "g++")
        cc = shutil.which("clang" if sys.platform == "darwin" else "gcc")
        ar = shutil.which("ar")
        if not cxx or not cc or not ar:
            raise ValueError("Не найден согласованный C/C++ kit и ar")
        cxx_target = run([cxx, "-dumpmachine"], capture=True)
        validate_kit(run([str(qmake), "-query", "QMAKE_XSPEC"], capture=True),
                     run([cc, "-dumpmachine"], capture=True), cxx_target,
                     run([cc, "-dumpfullversion", "-dumpversion"], capture=True), platform.system(),
                     sdk.get("windows_gcc_version", "13.1.0"))
        go = shutil.which("go")
        if not go:
            raise ValueError("Не найден Go")
        values = {"GOTOOLCHAIN": "go1.27.3", "GO111MODULE": "on", "GOPATH": str(ROOT / "build/cache/gopath"),
                  "GOMODCACHE": str(ROOT / "build/cache/gomod"), "GOCACHE": str(ROOT / "build/cache/gobuild"),
                  "STATICCHECK_CACHE": str(ROOT / "build/cache/staticcheck"),
                  "CGO_ENABLED": "1", "CC": cc, "CXX": cxx,
                  "PKG_CONFIG_PATH": str(output / "pkgconfig")}
        patched = sdk_path(ROOT, sdk["core5compat_prefix"])
        if os.name == "nt":
            values["PATH"] = os.pathsep.join([str(patched / "bin"), str(Path(sdk["base_prefix"]) / "bin"), str(Path(cc).parent)])
        else:
            values["DYLD_LIBRARY_PATH" if sys.platform == "darwin" else "LD_LIBRARY_PATH"] = str(patched / "lib")
        if "frameworks" in sdk:
            values["DYLD_FRAMEWORK_PATH"] = sdk["frameworks"]
            values["PATH"] = str(Path(go).parent)
        environment = os.environ.copy()
        for key, value in values.items():
            environment[key] = value + (os.pathsep + environment[key] if (key == "PATH" or key.endswith("_PATH")) and environment.get(key) else "")
        go_version = run([go, "version"], env=environment, capture=True)
        if not go_version.startswith("go version go1.27.3 "):
            raise ValueError("Нужен официальный Go 1.27.3 без локального суффикса")
        prepare = [sys.executable, str(ROOT / "scripts/prepare-deps.py")]
        if args.qt_prefix:
            prepare += ["--components", "scintilla", "lexilla"]
        run(prepare)
        if not args.native_only and any(not (ROOT / "cmd" / name / "main.go").is_file() for name in ["uniedit", "uniedit-worker"]):
            raise ValueError("Исходники обоих приложений ещё не реализованы; --native-only проверяет имеющиеся native-компоненты")
        scintilla = ROOT / "third_party/scintilla"
        lexilla = ROOT / "third_party/lexilla"
        build_qt(scintilla / "qt/ScintillaEditBase/ScintillaEditBase.pro", output, sdk, args.jobs, args.mode, "ScintillaEditBase")
        sources = sorted((lexilla / "src").glob("*.cxx")) + sorted((lexilla / "lexlib").glob("*.cxx")) + sorted((lexilla / "lexers").glob("*.cxx"))
        build_cpp_archive(sources, [lexilla / "include", lexilla / "lexlib", scintilla / "include"], output / "lib/liblexilla.a", cxx, ar, args.jobs, args.mode)
        bridge_ui = ROOT / "native/ui/ui.pro"
        if bridge_ui.is_file():
            build_qt(bridge_ui, output, sdk, args.jobs, args.mode, "uniedit_ui")
        bridge_lex = sorted((ROOT / "native/lex").glob("*.cpp"))
        if bridge_lex:
            build_cpp_archive(bridge_lex, [lexilla / "include", lexilla / "lexlib", scintilla / "include"], output / "lib/libuniedit_lex.a", cxx, ar, args.jobs, args.mode)
        pkg_config_files(output, sdk)
        name = "env.sh" if args.emit_env == "sh" else "env.ps1"
        (output / name).write_text(shell_environment(values, args.emit_env), encoding="utf-8")
        if not args.native_only:
            if not bridge_ui.exists() or not bridge_lex:
                raise ValueError("Не реализованы native-мосты UI/Lexilla")
            for binary in ["uniedit", "uniedit-worker"]:
                suffix = ".exe" if os.name == "nt" else ""
                # Внешние .a/.pc не участвуют в Go cache key: принудительно обновляем cgo.
                linker = []
                if binary == "uniedit":
                    linker += ["-X", "main.version=" + args.version]
                    if os.name == "nt":
                        resource = output / "lib/uniedit-icon.o"
                        icons = ROOT / "native/ui/icons"
                        run([str(Path(cc).with_name("windres.exe")), "-i", str(icons / "uniedit.rc"),
                             "-o", str(resource), "-O", "coff"], cwd=icons, env=environment)
                        linker += ["-H=windowsgui", "-linkmode=external", "-extldflags", "'\"" + resource.as_posix() + "\"'"]
                if sys.platform.startswith("linux"):
                    # Worker исключает LD_LIBRARY_PATH из окружения. RPATH относительно
                    # собственного ELF сохраняет bundled C++ runtime без передачи env/секретов.
                    linker += ["-extldflags=-Wl,--disable-new-dtags,-rpath,$ORIGIN/../qt/lib"]
                link_flags = ["-ldflags", " ".join(linker)] if linker else []
                run([go, "build", "-a", "-trimpath", *link_flags, "-o", str(output / "bin" / (binary + suffix)), "./cmd/" + binary], cwd=ROOT, env=environment)
            if os.name == "nt":
                # Без DLL Qt, плагинов и runtime MinGW рядом exe не запускается вне env.ps1
                # (0xC0000135). Раскладка повторяет поставку scripts/package.py.
                # windeployqt отклоняет uniedit-worker.exe как программу без Qt; нужный ему
                # runtime MinGW кладётся в тот же каталог при раскладке uniedit.exe.
                deploy = sdk_path(ROOT, sdk["qmake"]["path"]).parent / "windeployqt.exe"
                run([str(deploy), "--release", "--compiler-runtime", "--no-translations", "--dir", str(output / "bin"),
                     str(output / "bin/uniedit.exe")], env=environment)
                compat = next(lib for lib in sdk["libraries"] if lib["module"] == "Core5Compat")
                shutil.copy2(sdk_path(ROOT, compat["path"]), output / "bin/Qt6Core5Compat.dll")
        report = {"schema": 1, "status": "PASS", "scope": "native-components" if args.native_only else "application-build",
                  "version": args.version,
                  "qt_source": "installed" if args.qt_prefix else "verified-sdk",
                  "go": go_version, "qt": version, "compiler": run([cxx, "--version"], capture=True).splitlines()[0],
                  "target": cxx_target, "manifest_sha256": digest(ROOT / "third_party/manifest.json"),
                  "artifacts": {p.name: digest(p) for p in sorted((output / "lib").glob("*.a"))}}
        (output / "reports/build.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        print(json.dumps(report, ensure_ascii=False), flush=True)
        return 0
    except (OSError, ValueError, KeyError, StopIteration, subprocess.SubprocessError) as exc:
        print(f"Сборка остановлена: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
