#!/usr/bin/env python3
"""Проверить хеши, размеры и контрольные позиции созданных данных."""

import argparse
import json
from pathlib import Path
import sys

from fixture_data import verify


def main() -> int:
    """Выполняет указанный в argv профиль и сохраняет фактический отчёт.

    Returns:
        Код 0 только при успехе; ошибки/недоступные предпосылки не выдаются за PASS."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", required=True, type=Path)
    args = parser.parse_args()
    try:
        result = verify(args.input)
    except (OSError, ValueError, KeyError, TypeError) as exc:
        print(f"Ошибка проверки данных: {exc}", file=sys.stderr)
        return 1
    print(json.dumps(result, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
