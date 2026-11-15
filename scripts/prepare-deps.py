#!/usr/bin/env python3
"""Проверить закреплённые архивы и подготовить исходники без изменения системы."""

from __future__ import annotations

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
import zipfile

ROOT = Path(__file__).resolve().parents[1]
CACHE = ROOT / "build/deps/downloads"
LOCK = ROOT / "build/deps/source-lock.json"


def sha256(path: Path) -> str:
    """Считает SHA-256 файла.

    Args:
        path: Проверяемый archive/patch.
    Returns:
        Hex digest; ошибки I/O не скрываются."""
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def tree_hash(path: Path) -> str:
    """Считает стабильный hash дерева исходников.

    Args:
        path: Распакованный компонент.
    Returns:
        SHA-256 упорядоченных относительных имён/содержимого."""
    digest = hashlib.sha256()
    # WindowsPath сравнивает имена без учёта регистра, PosixPath — с учётом.
    # Сортируем исходные компоненты строками: lock одного checkout одинаков
    # на обеих ОС, включая соседние имена вроде File/file и dir.txt/dir/file.
    for entry in sorted(path.rglob("*"), key=lambda item: item.relative_to(path).parts):
        if entry.is_symlink():
            value = b"link:" + os.readlink(entry).encode()
        elif entry.is_file():
            value = bytes.fromhex(sha256(entry))
        else:
            continue
        digest.update(entry.relative_to(path).as_posix().encode() + b"\0" + value + b"\0")
    return digest.hexdigest()


def _apply_git_patch(data: bytes, directory: Path) -> None:
    """Применяет точный diff вне контекста внешнего Git checkout, без fuzzy matching."""
    environment = os.environ.copy()
    # Без ceiling git apply из вложенного staging может молча пропустить src/,
    # считая пути относительно внешнего checkout. Индекс проекта не используется.
    environment["GIT_CEILING_DIRECTORIES"] = str(directory.parent.resolve())
    for key in ["GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"]:
        environment.pop(key, None)
    subprocess.run(["git", "apply", "--whitespace=nowarn", "-"], input=data,
                   cwd=directory, env=environment, check=True, timeout=30)


def archive(component: dict, download: bool) -> Path:
    """Находит и проверяет locked archive.

    Args:
        component: Запись third_party manifest.
        download: Разрешение получить отсутствующий archive.
    Returns:
        Path локального проверенного archive; hash mismatch останавливает подготовку."""
    info = component["archive"]
    name = info["filename"]
    if Path(name).name != name or not re.fullmatch(r"[0-9a-f]{64}", info["sha256"]):
        raise ValueError("Некорректное имя/хеш архива в manifest")
    path = CACHE / name
    if not path.exists():
        if not download:
            raise FileNotFoundError(f"Нет {name}; используйте --download для загрузки")
        CACHE.mkdir(parents=True, exist_ok=True)
        errors = []
        for url in [info["url"], *info.get("mirrors", [])]:
            if not url.startswith("https://"):
                raise ValueError("Для загрузки требуется HTTPS")
            temporary = path.with_name(name + ".download")
            try:
                start = time.monotonic()
                length = 0
                with urllib.request.urlopen(url, timeout=45) as response, temporary.open("wb") as stream:
                    while block := response.read(256 * 1024):
                        length += len(block)
                        if length > 256 * (1 << 20) or time.monotonic() - start > 300:
                            raise ValueError("Превышен бюджет загрузки архива")
                        stream.write(block)
                if sha256(temporary) != info["sha256"]:
                    raise ValueError("SHA-256 загруженного архива не совпадает")
                temporary.replace(path)
                break
            except (OSError, ValueError) as exc:
                errors.append(str(exc))
                temporary.unlink(missing_ok=True)
        else:
            raise OSError(f"Не удалось загрузить {name}: {'; '.join(errors)}")
    if path.is_symlink() or sha256(path) != info["sha256"]:
        raise ValueError(f"Архив изменён или не соответствует manifest: {name}")
    return path


def prepare(component: dict, source: Path, destination: Path, records: dict, patch: dict | None) -> dict:
    """Распаковывает компонент и применяет зафиксированные patches.

    Args:
        component: Locked описание зависимости.
        source: Проверенный archive.
        destination: Отдельный каталог исходников.
        records: Обновляемый provenance отчёт.
        patch: Необязательное описание исправлений/адаптации контекста.
    Returns:
        Словарь подтверждённого происхождения; несоответствие состава/hash/patch
        вызывает исключение."""
    key = component["name"]
    previous = records.get(key)
    expected = {"archive_sha256": component["archive"]["sha256"]}
    local_patches = component.get("local_patches", [])
    for local in local_patches:
        if sha256(ROOT / local["file"]) != local["sha256"]:
            raise ValueError("Изменено локальное исправление зависимости")
    if local_patches:
        expected["local_patches_sha256"] = hashlib.sha256(json.dumps(local_patches, sort_keys=True).encode()).hexdigest()
    if patch:
        expected["patch_sha256"] = patch["archive"]["sha256"]
        expected["context_sha256"] = hashlib.sha256(json.dumps(patch.get("context_adjustments", {}), sort_keys=True).encode()).hexdigest()
    if destination.exists():
        if not previous or any(previous.get(k) != v for k, v in expected.items()):
            raise ValueError(f"Нет подходящего происхождения для {destination}")
        if destination.is_symlink() or tree_hash(destination) != previous["tree_sha256"]:
            raise ValueError(f"Исходники изменены: {destination}")
        return previous
    staging = ROOT / "build/deps/staging"
    staging.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=staging) as temporary:
        temp = Path(temporary)
        with tarfile.open(source) as bundle:
            bundle.extractall(temp, filter="data")
        extracted = temp / component["source_prefix"]
        if not extracted.is_dir() or extracted.is_symlink():
            raise ValueError("Не найден корень исходников архива")
        if key in {"scintilla", "lexilla"}:
            if (extracted / "version.txt").read_text(encoding="utf-8").strip() != component["version"].replace(".", ""):
                raise ValueError(f"Версия {key} внутри архива не совпадает")
        if key.startswith("qt"):
            version = re.search(r'set\(QT_REPO_MODULE_VERSION "([^"]+)"\)', (extracted / ".cmake.conf").read_text(encoding="utf-8"))
            if not version or version[1] != component["version"]:
                raise ValueError("Версия Qt внутри архива не совпадает")
        applied = []
        for local in local_patches:
            if sha256(extracted / local["source_file"]) != local["original_source_sha256"]:
                raise ValueError("Исходник не соответствует локальному исправлению")
            _apply_git_patch((ROOT / local["file"]).read_bytes(), extracted)
            applied.append({"file": local["file"], "sha256": local["sha256"]})
        if patch:
            patch_archive = CACHE / patch["archive"]["filename"]
            if sha256(patch_archive) != patch["archive"]["sha256"]:
                raise ValueError("Архив исправлений изменён")
            adjustments = patch.get("context_adjustments", {})
            for adjustment in adjustments.values():
                if sha256(extracted / adjustment["source_file"]) != adjustment["original_source_sha256"]:
                    raise ValueError("Исходник Qt не соответствует адаптации контекста")
            with zipfile.ZipFile(patch_archive) as bundle:
                for name in patch["apply_order"]:
                    data = bundle.read(name)
                    adjustment = adjustments.get(name)
                    if adjustment:
                        replacement = ROOT / adjustment["replacement_diff"]
                        if sha256(replacement) != adjustment["replacement_sha256"]:
                            raise ValueError("Изменена адаптация контекста Qt")
                        original_changes = [s for s in data.splitlines() if s[:1] in (b"+", b"-") and not s.startswith((b"+++", b"---")) and s[1:].strip()]
                        data = replacement.read_bytes()
                        changes = [s for s in data.splitlines() if s[:1] in (b"+", b"-") and not s.startswith((b"+++", b"---")) and s[1:].strip()]
                        if changes != original_changes:
                            raise ValueError("Адаптация меняет добавления/удаления официального исправления")
                    if os.name == "nt":
                        # Старый GNU patch из Windows runner отклоняет точный
                        # адаптированный hunk; git apply сохраняет все context checks.
                        _apply_git_patch(data, extracted)
                    else:
                        subprocess.run(["patch", "--batch", "--fuzz=0", "--forward", "-p1"],
                                       input=data, cwd=extracted, check=True, timeout=30)
                    applied.append({"file": name, "sha256": hashlib.sha256(bundle.read(name)).hexdigest(),
                                    **({"context_sha256": adjustment["replacement_sha256"]} if adjustment else {})})
        record = {**expected, "path": str(destination.relative_to(ROOT)),
                  "tree_sha256": tree_hash(extracted), "patches": applied}
        destination.parent.mkdir(parents=True, exist_ok=True)
        extracted.rename(destination)
        return record


def main() -> int:
    """Читает argv и подготавливает locked зависимости.

    Returns:
        Код 0 при успехе либо 1 при отказе с явной причиной."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--download", action="store_true", help="Разрешить сетевую загрузку недостающих архивов")
    parser.add_argument("--components", nargs="+", choices=["scintilla", "lexilla", "qtbase", "qt5compat"],
                        default=["scintilla", "lexilla", "qtbase", "qt5compat"],
                        help="Подготовить только указанные компоненты")
    args = parser.parse_args()
    try:
        manifest = json.loads((ROOT / "third_party/manifest.json").read_text(encoding="utf-8"))
        if manifest.get("schema") != 1:
            raise ValueError("Неизвестная схема manifest")
        components = {c["name"]: c for c in manifest["components"]}
        expected_names = {"scintilla", "lexilla", "qtbase", "qt5compat", "qt5compat-security-patch"}
        if set(components) != expected_names:
            raise ValueError("Состав зависимостей не соответствует плану")
        requested = list(args.components)
        if "qt5compat" in requested:
            requested.append("qt5compat-security-patch")
        sources = {key: archive(components[key], args.download) for key in requested}
        records = json.loads(LOCK.read_text(encoding="utf-8")) if LOCK.exists() else {}
        for key in args.components:
            destination = ROOT / ("third_party/" + key if key in {"scintilla", "lexilla"} else "build/deps/sources/" + key)
            patch = components["qt5compat-security-patch"] if key == "qt5compat" else None
            records[key] = prepare(components[key], sources[key], destination, records, patch)
            # Каждый завершённый компонент получает собственную подтверждённую запись.
            LOCK.parent.mkdir(parents=True, exist_ok=True)
            temporary = LOCK.with_suffix(".json.tmp")
            temporary.write_text(json.dumps(records, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
            temporary.replace(LOCK)
            print(f"Проверен и подготовлен {key} {components[key]['version']}", flush=True)
        if "qt5compat" in args.components and sys.platform == "linux" and os.uname().machine == "x86_64":
            tool = next(c for c in manifest["build_tools"] if c["name"] == "cmake")
            source = archive(tool, args.download)
            records["cmake"] = prepare(tool, source, ROOT / "build/tools" / tool["source_prefix"], records, None)
            LOCK.write_text(json.dumps(records, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
        return 0
    except (OSError, ValueError, KeyError, subprocess.SubprocessError, tarfile.TarError, zipfile.BadZipFile) as exc:
        print(f"Подготовка зависимостей остановлена: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
