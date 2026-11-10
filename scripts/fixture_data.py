"""Потоковое создание и проверка воспроизводимых контрольных данных UniEdit."""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import shutil
import stat
import sys

MIB = 1 << 20
GIB = 1 << 30
CHUNK = MIB
SC004_ROWS = 1_048_576
SC004_MATCHES = 1_000_000
ERROR_LINE = b"ERROR " + b"A" * 1017 + b"\n"
INFO_LINE = b"INFO  " + b"A" * 1017 + b"\n"
LARGE_SIZES = {
    "large/search-1gib.log": GIB,
    "large/browse-4gib.log": 4 * GIB,
    "large/lf-4gib.txt": 4 * GIB,
    "large/line-100mib.txt": 100 * MIB,
    "large/line-cp866-100mib.txt": 100 * MIB,
    "large/edit-64mib.txt": 64 * MIB,
    "large/edit-dense-64mib.txt": 64 * MIB,
}


def physical_memory() -> int:
    """Не подменяем неизвестную память произвольным контрольным объёмом."""
    if sys.platform == "win32":
        import ctypes
        from ctypes import wintypes

        class MemoryStatus(ctypes.Structure):
            """ABI MEMORYSTATUSEX для определения реальной памяти при выборе большого fixture."""
            _fields_ = [("length", wintypes.DWORD), ("load", wintypes.DWORD)] + [
                (name, ctypes.c_ulonglong)
                for name in (
                    "total_phys", "available_phys", "total_page", "available_page",
                    "total_virtual", "available_virtual", "available_extended",
                )
            ]

        info = MemoryStatus()
        info.length = ctypes.sizeof(info)
        if not ctypes.windll.kernel32.GlobalMemoryStatusEx(ctypes.byref(info)):
            raise OSError("Не удалось определить объём памяти Windows")
        return info.total_phys
    try:
        value = os.sysconf("SC_PHYS_PAGES") * os.sysconf("SC_PAGE_SIZE")
    except (ValueError, OSError, AttributeError) as exc:
        raise ValueError("Задайте --memory-bytes для этой платформы") from exc
    if value <= 0:
        raise ValueError("Некорректный объём физической памяти")
    return value


def small_files() -> list[tuple[str, bytes, dict]]:
    """Возвращает синтетические bytes/ожидаемые metadata кодировок, EOL и структурированных крайних случаев."""
    result = []
    encodings = [
        ("utf8", "utf-8", b"", "Привет café"),
        ("utf8-bom", "utf-8", b"\xef\xbb\xbf", "Привет café"),
        ("utf16-le", "utf-16-le", b"\xff\xfe", "Привет café"),
        ("utf16-be", "utf-16-be", b"\xfe\xff", "Привет café"),
        ("cp1251", "cp1251", b"", "Привет"),
        ("cp1252", "cp1252", b"", "café €"),
        ("koi8-r", "koi8-r", b"", "Привет"),
        ("cp866", "cp866", b"", "Привет ░"),
    ]
    for name, encoding, bom, text in encodings:
        for ending, eol in [("lf", "\n"), ("crlf", "\r\n"), ("cr", "\r")]:
            data = bom + f"INFO {text}{eol}ERROR {text}{eol}END".encode(encoding)
            result.append((f"small/{name}-{ending}.txt", data, {
                "encoding": encoding, "bom": bom.hex(), "eol": ending,
                "lines": 3, "error_rows": 1, "error_lines": [2],
            }))
    extras = {
        "small/empty.txt": b"",
        "small/bom-only.txt": b"\xef\xbb\xbf",
        "small/mixed-eol.txt": b"one\r\ntwo\nthree\rfour",
        "small/invalid-utf8.txt": b"valid\n\xff\xc3",
        "small/invalid-utf16-le.txt": b"\xff\xfe\x00\xd8",
        "small/binary.bin": b"\x00\xff\x00ERROR\x00",
        "structured/duplicates.json": b'{"x":1,"x":2,"n":123456789012345678901234567890,"s":"a\\nb"}',
        "structured/invalid.json": b'{"x": [1,}',
        "structured/records.jsonl": b'\n\n{"x":1}\n[2,3]\n',
        "structured/invalid-record.jsonl": b'\n\n{"x":}\n',
        "structured/namespaces.xml": b'<r xmlns="urn:r" xmlns:p="urn:p"><p:x a="1">text</p:x></r>',
        "structured/mixed.xml": b'<r>A<b>B</b>C</r>',
        "structured/preserve.xml": b'<r xml:space="preserve">  A\n B </r>',
        "structured/markup.xml": b'<?test yes?><r><!--comment--><![CDATA[a<b]]></r>',
        "structured/invalid.xml": b'<r><x></r>',
        "structured/external.xml": b'<!DOCTYPE r [<!ENTITY e SYSTEM "file:///uniedit-forbidden-fixture">]><r>&e;</r>',
        "session/corrupt.wal": b"UniEdit\x00\x01\xffbroken-frame",
    }
    for name, data in extras.items():
        extra = {"error_line": 3} if name.endswith("invalid-record.jsonl") else {}
        result.append((name, data, extra))
    return result


def write_repeated(stream, digest, pattern: bytes, count: int) -> int:
    """Пишет повторяемый шаблон ограниченными порциями.

    Args:
        stream: Уже открытый собственный binary output.
        digest: Обновляемый hash записанных bytes.
        pattern: Непустой синтетический блок.
        count: Неотрицательное число повторов.
    Returns:
        Точное число байтов; short write и неверные аргументы дают исключение."""
    if not pattern or count < 0:
        raise ValueError("Некорректный повторяемый блок")
    batch_count = max(1, CHUNK // len(pattern))
    batch = pattern * batch_count
    remaining = count
    while remaining:
        current = min(remaining, batch_count)
        data = batch if current == batch_count else pattern * current
        if stream.write(data) != len(data):
            raise OSError("Неполная запись контрольных данных")
        digest.update(data)
        remaining -= current
    return len(pattern) * count


def create_file(root: Path, relative: str, parts: list[tuple[bytes, int]], metadata: dict) -> dict:
    """Создаёт один fixture исключительным временным именем.

    Args:
        root: Собственный каталог fixtures.
        relative: Фиксированный относительный путь.
        parts: Пары bytes/count для потоковой записи.
        metadata: Ожидаемые свойства синтетического текста.
    Returns:
        Путь/размер/SHA-256 и metadata после flush/fsync/rename; существующий файл не заменяется."""
    target = root / relative
    target.parent.mkdir(parents=True, exist_ok=True)
    temporary = target.with_name(target.name + ".part")
    digest = hashlib.sha256()
    length = 0
    # Исключительное создание не позволяет затереть результат чужого запуска.
    with temporary.open("xb") as stream:
        for pattern, count in parts:
            length += write_repeated(stream, digest, pattern, count)
        stream.flush()
        os.fsync(stream.fileno())
    if target.exists() or target.is_symlink():
        raise FileExistsError(target)
    temporary.rename(target)
    return {"path": relative, "size": length, "sha256": digest.hexdigest(), **metadata}


def generate(output: Path, profile: str, memory_bytes: int | None = None) -> dict:
    """Создаёт воспроизводимый набор fixtures и manifest.

    Args:
        output: Пустой собственный каталог без symlink.
        profile: small либо acceptance с большими файлами.
        memory_bytes: Явная память хоста либо измерение ОС для acceptance.
    Returns:
        Manifest с фактическими хешами; нехватка диска/чужие файлы останавливают запись."""
    if profile not in {"small", "acceptance"}:
        raise ValueError("Неизвестный профиль")
    if output.is_symlink():
        raise ValueError("Каталог вывода не должен быть ссылкой")
    output = output.absolute()
    if output.exists() and any(output.iterdir()):
        raise FileExistsError("Каталог вывода должен быть пустым")
    output.mkdir(parents=True, exist_ok=True)
    memory = memory_bytes if memory_bytes is not None else physical_memory() if profile == "acceptance" else 0
    if memory < 0 or (profile == "acceptance" and memory == 0):
        raise ValueError("Объём памяти должен быть положительным")
    larger = (memory // GIB + 1) * GIB if profile == "acceptance" else 0
    expected = sum(len(data) for _, data, _ in small_files())
    if profile == "acceptance":
        expected += 9 * GIB + 328 * MIB + larger
    if shutil.disk_usage(output).free < expected + 64 * MIB:
        raise OSError(f"Недостаточно диска: нужно не менее {expected + 64 * MIB} байт")
    manifest = {"schema": 1, "profile": profile, "memory_bytes": memory, "files": []}
    for name, data, metadata in small_files():
        manifest["files"].append(create_file(output, name, [(data, 1)] if data else [], metadata))
    if profile == "acceptance":
        samples = [1 + i * (SC004_MATCHES - 1) // 99 for i in range(100)]
        large = [
            ("large/search-1gib.log", [(ERROR_LINE, SC004_MATCHES), (INFO_LINE, SC004_ROWS - SC004_MATCHES)],
             {"encoding": "utf-8", "lines": SC004_ROWS, "error_rows": SC004_MATCHES,
              "row_bytes": 1024, "sample_error_lines": samples, "match_column": 1}),
            ("large/browse-4gib.log", [(INFO_LINE, 4 * GIB // 1024)],
             {"encoding": "utf-8", "lines": 4 * GIB // 1024, "error_rows": 0}),
            ("large/lf-4gib.txt", [(b"\n", 4 * GIB)], {"encoding": "utf-8", "lf_bytes": 4 * GIB}),
            ("large/line-100mib.txt", [(b"A", 100 * MIB)], {"encoding": "utf-8", "lines": 1}),
            ("large/line-cp866-100mib.txt", [(b"\xb0", 100 * MIB)],
             {"encoding": "cp866", "lines": 1, "decoded_utf8_bytes": 300 * MIB}),
            ("large/edit-64mib.txt", [(INFO_LINE, 64 * MIB // 1024)], {"encoding": "utf-8", "lines": 65536}),
            ("large/edit-dense-64mib.txt", [(b"\n", 64 * MIB)], {"encoding": "utf-8", "lf_bytes": 64 * MIB}),
            ("large/larger-than-memory.log", [(INFO_LINE, larger // 1024)],
             {"encoding": "utf-8", "larger_than_memory_bytes": memory}),
        ]
        for name, parts, metadata in large:
            manifest["files"].append(create_file(output, name, parts, metadata))
    temporary = output / "manifest.json.part"
    with temporary.open("x", encoding="utf-8", newline="\n") as stream:
        json.dump(manifest, stream, ensure_ascii=False, indent=2)
        stream.write("\n")
        stream.flush()
        os.fsync(stream.fileno())
    temporary.rename(output / "manifest.json")
    return manifest


def verify(root: Path) -> dict:
    """Перечитывает файлы manifest и проверяет размеры/SHA-256.

    Args:
        root: Каталог подготовленных синтетических fixtures.
    Returns:
        Статистика проверенных файлов; несоответствие даёт исключение."""
    manifest_path = root / "manifest.json"
    if manifest_path.is_symlink() or manifest_path.stat().st_size > 4 * MIB:
        raise ValueError("Некорректный manifest")
    manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
    if manifest.get("schema") != 1 or manifest.get("profile") not in {"small", "acceptance"}:
        raise ValueError("Неподдерживаемая схема или профиль")
    files = manifest.get("files")
    if not isinstance(files, list) or len(files) > 1000:
        raise ValueError("Некорректный перечень файлов")
    expected_data = {name: data for name, data, _ in small_files()}
    expected_sizes = {name: len(data) for name, data in expected_data.items()}
    if manifest["profile"] == "acceptance":
        memory = manifest.get("memory_bytes")
        if type(memory) is not int or memory <= 0:
            raise ValueError("Некорректный объём контрольной памяти")
        expected_sizes.update(LARGE_SIZES)
        expected_sizes["large/larger-than-memory.log"] = (memory // GIB + 1) * GIB
    if len(files) != len(expected_sizes):
        raise ValueError("Перечень не соответствует полному контрольному профилю")
    seen = set()
    total = 0
    for item in files:
        relative = Path(item["path"])
        if relative.is_absolute() or ".." in relative.parts or not relative.parts or relative in seen:
            raise ValueError("Недопустимый или повторный путь")
        seen.add(relative)
        key = relative.as_posix()
        if key not in expected_sizes or item["size"] != expected_sizes[key]:
            raise ValueError("Файл/размер не соответствует контрольному профилю")
        path = root
        for part in relative.parts:
            path /= part
            if path.is_symlink():
                raise ValueError("Ссылки в контрольных данных запрещены")
        if not stat.S_ISREG(path.stat().st_mode) or path.stat().st_size != item["size"]:
            raise ValueError(f"Размер/тип не совпадает: {relative}")
        digest = hashlib.sha256()
        with path.open("rb") as stream:
            while block := stream.read(CHUNK):
                digest.update(block)
        if digest.hexdigest() != item["sha256"]:
            raise ValueError(f"SHA-256 не совпадает: {relative}")
        if key in expected_data and digest.hexdigest() != hashlib.sha256(expected_data[key]).hexdigest():
            raise ValueError(f"Изменено эталонное содержимое: {relative}")
        if "larger_than_memory_bytes" in item and item["size"] <= item["larger_than_memory_bytes"]:
            raise ValueError("Контрольный файл должен превышать объём памяти")
        if relative.as_posix() == "large/search-1gib.log":
            rows = matches = 0
            with path.open("rb") as stream:
                while block := stream.read(CHUNK):
                    if len(block) % 1024 or any(block[i + 1023] != 10 for i in range(0, len(block), 1024)):
                        raise ValueError("Нарушен формат строк SC-004")
                    rows += len(block) // 1024
                    matches += block.count(b"ERROR")
            if rows != SC004_ROWS or matches != SC004_MATCHES or item["size"] != GIB:
                raise ValueError("Контрольные количества SC-004 не совпадают")
            with path.open("rb") as stream:
                for line in item["sample_error_lines"]:
                    stream.seek((line - 1) * 1024)
                    if stream.read(5) != b"ERROR":
                        raise ValueError("Неверная контрольная позиция")
        total += item["size"]
    return {"schema": 1, "profile": manifest["profile"], "files": len(files), "bytes": total, "status": "PASS"}
