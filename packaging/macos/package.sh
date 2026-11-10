#!/bin/sh
# Нативная упаковка .app с проверенным Qt SDK и явной необязательной подписью.
set -eu
uniedit_pack_root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
exec python3 "$uniedit_pack_root/scripts/package.py" "$@"
