#!/usr/bin/env python3
"""Создать контрольные файлы без загрузки больших данных в память."""

import argparse
import json
from pathlib import Path
import sys

from fixture_data import generate


def main() -> int:
    """Выполняет указанный в argv профиль и сохраняет фактический отчёт.

    Returns:
        Код 0 только при успехе; ошибки/недоступные предпосылки не выдаются за PASS."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--profile", choices=["small", "acceptance"], default="acceptance")
    parser.add_argument("--memory-bytes", type=int, help="Объём памяти контрольного стенда")
    args = parser.parse_args()
    try:
        result = generate(args.output, args.profile, args.memory_bytes)
    except (OSError, ValueError) as exc:
        print(f"Ошибка создания данных: {exc}", file=sys.stderr)
        return 1
    print(json.dumps({"profile": result["profile"], "files": len(result["files"])}, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
