#!/usr/bin/env python3
"""Создаёт PNG и многоразмерный значок Windows из исходного SVG."""

from pathlib import Path
import struct
import subprocess


def main() -> None:
    """Преобразует SVG установленным rsvg-convert; файлы включаются в репозиторий."""
    directory = Path(__file__).resolve().parents[1] / "native/ui/icons"
    sizes = [16, 20, 24, 32, 40, 48, 64, 128, 256]
    images = [subprocess.run(["rsvg-convert", "--width", str(size), "--height", str(size),
                             str(directory / "uniedit.svg")], check=True, capture_output=True).stdout
              for size in sizes]
    offset = 6 + 16 * len(images)
    entries = []
    for size, image in zip(sizes, images):
        entries.append(struct.pack("<BBBBHHII", size % 256, size % 256, 0, 0, 1, 32, len(image), offset))
        offset += len(image)
    (directory / "uniedit.ico").write_bytes(struct.pack("<HHH", 0, 1, len(images)) + b"".join(entries + images))
    (directory / "uniedit.png").write_bytes(images[-1])


if __name__ == "__main__":
    main()
