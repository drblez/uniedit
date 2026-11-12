#!/usr/bin/env python3
"""Устанавливает закреплённый Qt/MinGW SDK и собирает исправленный Core5Compat."""

from __future__ import annotations

import argparse
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import urllib.request
import zipfile

import build as builder

# Пути вычисляются от checkout, а не от каталога запуска.
ROOT = Path(__file__).resolve().parents[1]
TOOLCHAIN = ROOT / "third_party/windows-toolchain.json"


def _download(record: dict, cache: Path) -> Path:
    """Находит или загружает архив, всегда сверяя закреплённый SHA-256."""
    name = record["filename"]
    if Path(name).name != name or not re.fullmatch(r"[0-9a-f]{64}", record["sha256"]):
        raise ValueError("Некорректная запись Windows toolchain")
    path = cache / name
    if not path.exists():
        if not record["url"].startswith("https://"):
            raise ValueError("Архивы toolchain требуют HTTPS")
        cache.mkdir(parents=True, exist_ok=True)
        temporary = path.with_name(name + ".download")
        try:
            with urllib.request.urlopen(record["url"], timeout=180) as response, temporary.open("wb") as stream:
                shutil.copyfileobj(response, stream)
            if builder.digest(temporary) != record["sha256"]:
                raise ValueError("Неверный SHA-256: " + name)
            temporary.replace(path)
        finally:
            temporary.unlink(missing_ok=True)
    if path.is_symlink() or builder.digest(path) != record["sha256"]:
        raise ValueError("Повреждённый кэш Windows toolchain: " + name)
    return path


def _extract(archive: Path, destination: Path, seven_zip: str) -> None:
    """Распаковывает проверенный ZIP/7z/MSI в отдельный каталог SDK."""
    destination.mkdir(parents=True, exist_ok=True)
    if archive.suffix == ".zip":
        with zipfile.ZipFile(archive) as bundle:
            bundle.extractall(destination)
    elif archive.suffix == ".7z":
        builder.run([seven_zip, "x", "-y", "-o" + str(destination), str(archive)], capture=True)
    elif archive.suffix == ".msi":
        builder.run(["msiexec.exe", "/a", str(archive), "/qn", "TARGETDIR=" + str(destination)])
    else:
        raise ValueError("Неподдерживаемый архив: " + archive.name)


def _environment(output: Path, qt: Path, compat: Path) -> dict[str, str]:
    """Возвращает пути согласованного Windows kit, не меняя настройки пользователя."""
    compiler = output / "tools/Tools/mingw1510_64/bin"
    pkgconf = output / "tools/pkgconf/PFiles64/pkgconf-3.0.10/pkgconf.exe"
    paths = [compat / "bin", qt / "bin", compiler,
             output / "tools/cmake-4.4.5-windows-x86_64/bin", output / "tools/ninja", pkgconf.parent]
    return {"PATH": os.pathsep.join(str(p) for p in paths), "CC": str(compiler / "gcc.exe"),
            "CXX": str(compiler / "g++.exe"), "PKG_CONFIG": str(pkgconf),
            "PKG_CONFIG_PATH": os.pathsep.join(str(p / "lib/pkgconfig") for p in [compat, qt]),
            "UNIEDIT_QT_SDK": str(output / "qt-build.json")}


def _inventory(output: Path, qt: Path, compat: Path, lock: dict) -> dict:
    """Создаёт Windows inventory из фактически собранных DLL и source provenance."""
    source = json.loads((ROOT / "build/deps/source-lock.json").read_text(encoding="utf-8"))["qt5compat"]
    libraries = []
    for module in ["Core", "Gui", "Widgets", "Core5Compat"]:
        path = (compat if module == "Core5Compat" else qt) / ("bin/Qt6" + module + ".dll")
        libraries.append({"module": module, "path": str(path), "sha256": builder.digest(path),
                          "origin": "Windows Qt archive; Core5Compat rebuilt with manifest patches"})
    qmake = qt / "bin/qmake.exe"
    return {"schema": 1, "qt_version": lock["qt_version"], "host_os": platform.system(),
            "host_arch": platform.machine(), "base_prefix": str(qt), "core5compat_prefix": str(compat),
            "windows_gcc_version": lock["gcc_version"],
            "qmake": {"path": str(qmake), "sha256": builder.digest(qmake)}, "libraries": libraries,
            "source": source, "manifest_sha256": builder.digest(ROOT / "third_party/manifest.json"),
            "toolchain_sha256": builder.digest(TOOLCHAIN)}


def main() -> int:
    """Подготавливает SDK, проверяет kit и при запросе экспортирует пути в Actions.

    Args:
        Нет; CLI задаёт каталог установки и --github-env для текущего CI job.
    Returns:
        0 при проверенном SDK; 1 при загрузке с неверным хешем или ошибке сборки.
    """
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, default=ROOT / "build/ci/windows")
    parser.add_argument("--github-env", action="store_true")
    args = parser.parse_args()
    output = args.output.resolve()
    reports = output / "reports"
    reports.mkdir(parents=True, exist_ok=True)
    report = {"status": "FAIL", "scope": "windows-sdk"}
    try:
        if platform.system() != "Windows" or platform.machine().lower() not in {"amd64", "x86_64"}:
            raise ValueError("Нужен Windows amd64, в том числе Windows Python под Wine")
        lock = json.loads(TOOLCHAIN.read_text(encoding="utf-8"))
        if lock["schema"] != 1:
            raise ValueError("Неизвестная схема Windows toolchain")
        seven_zip = shutil.which("7z") or str(Path(os.environ.get("ProgramFiles", r"C:\Program Files")) / "7-Zip/7z.exe")
        if not Path(seven_zip).is_file():
            raise ValueError("Нужен 7-Zip: стандартный windows-2025 runner уже содержит его")
        for record in lock["archives"]:
            print("Windows dependency: " + record["filename"], flush=True)
            relative = Path(record["directory"])
            if relative.is_absolute() or ".." in relative.parts:
                raise ValueError("Каталог toolchain должен находиться внутри output")
            _extract(_download(record, output / "downloads"), output / relative, seven_zip)
        qt = output / "qt/6.12.0/mingw_64"
        compat = output / "qt-compat"
        (qt / "bin/qt.conf").write_text("[Paths]\nPrefix=..\n", encoding="utf-8")
        # .pc официального архива содержит абсолютный путь машины сборки Qt.
        for pc in (qt / "lib/pkgconfig").glob("*.pc"):
            pc.write_text(re.sub(r"^prefix=.*$", "prefix=" + qt.as_posix(),
                                 pc.read_text(encoding="utf-8"), flags=re.M), encoding="utf-8")
        values = _environment(output, qt, compat)
        if not shutil.which("patch"):
            git = shutil.which("git")
            patch_directory = Path(git).parent.parent / "usr/bin" if git else Path()
            if not (patch_directory / "patch.exe").is_file():
                raise ValueError("Нужен patch.exe из Git for Windows")
            values["PATH"] += os.pathsep + str(patch_directory)
        os.environ.update({k: v + os.pathsep + os.environ.get(k, "") if k == "PATH" else v
                           for k, v in values.items()})
        # Подтверждаем версию по самому SDK, а не устаревшей зависимости Updates.xml.
        config = (qt / "mkspecs/qconfig.pri").read_text(encoding="utf-8")
        version = ".".join(re.search(r"QT_GCC_" + part + r"_VERSION\s*=\s*(\d+)", config)[1]
                           for part in ["MAJOR", "MINOR", "PATCH"])
        builder.validate_kit(builder.run([str(qt / "bin/qmake.exe"), "-query", "QMAKE_XSPEC"], capture=True),
                             builder.run([values["CC"], "-dumpmachine"], capture=True),
                             builder.run([values["CXX"], "-dumpmachine"], capture=True),
                             builder.run([values["CC"], "-dumpfullversion", "-dumpversion"], capture=True),
                             "Windows", version)
        if version != lock["gcc_version"]:
            raise ValueError("Компилятор архива Qt не совпадает с Windows lock")
        builder.run([sys.executable, str(ROOT / "scripts/prepare-deps.py"), "--download"])
        work = output / "qt-compat-build"
        builder.run(["cmake.exe", "-S", str(ROOT / "build/deps/sources/qt5compat"), "-B", str(work),
                     "-G", "Ninja", "-DCMAKE_BUILD_TYPE=Release", "-DCMAKE_PREFIX_PATH=" + qt.as_posix(),
                     "-DCMAKE_INSTALL_PREFIX=" + compat.as_posix(), "-DCMAKE_C_COMPILER=" + Path(values["CC"]).as_posix(),
                     "-DCMAKE_CXX_COMPILER=" + Path(values["CXX"]).as_posix(), "-DQT_BUILD_TESTS=OFF",
                     "-DQT_BUILD_EXAMPLES=OFF", "-DCMAKE_DISABLE_FIND_PACKAGE_Qt6Quick=TRUE", "-DFEATURE_pkg_config=OFF"])
        builder.run(["cmake.exe", "--build", str(work), "--parallel", "2"])
        builder.run(["cmake.exe", "--install", str(work)])
        sdk = _inventory(output, qt, compat, lock)
        Path(values["UNIEDIT_QT_SDK"]).write_text(json.dumps(sdk, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        builder.validate_sdk(ROOT)
        if args.github_env:
            # GITHUB_ENV/PATH применяются только к следующим шагам этого job.
            with Path(os.environ["GITHUB_ENV"]).open("a", encoding="utf-8") as stream:
                for name, value in values.items():
                    if name != "PATH":
                        stream.write(name + "=" + value + "\n")
            with Path(os.environ["GITHUB_PATH"]).open("a", encoding="utf-8") as stream:
                # Runner добавляет строки GITHUB_PATH в обратном порядке.
                stream.write("\n".join(reversed(values["PATH"].split(os.pathsep))) + "\n")
        report.update(status="PASS", sdk=values["UNIEDIT_QT_SDK"], toolchain_sha256=builder.digest(TOOLCHAIN))
    except (OSError, ValueError, KeyError, TypeError, subprocess.SubprocessError, zipfile.BadZipFile) as exc:
        report["reason"] = str(exc)
        print("Windows SDK: " + str(exc), file=sys.stderr)
    (reports / "sdk.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    return 0 if report["status"] == "PASS" else 1


if __name__ == "__main__":
    raise SystemExit(main())
