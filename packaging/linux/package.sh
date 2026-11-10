#!/bin/sh
# Сборка переносимого каталога; аргументы передаются без shell expansion.
set -eu
uniedit_pack_root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
exec python3 "$uniedit_pack_root/scripts/package.py" "$@"
