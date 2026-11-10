# Проверка UniEdit на текущем хосте

Действуют конституция 3.1.0 и [инструкция сборки](../../README.md).
Платформы продукта: Linux/Windows/macOS. Обязательна проверка на текущем хосте;
кросс-компиляция и контракты не объявляются нативным запуском другой ОС.

```sh
python3 scripts/build.py --output build --mode release --jobs 2 --emit-env sh
. build/env.sh
python3 scripts/check.py --build build
python3 scripts/make-fixtures.py --output build/fixtures/acceptance --profile acceptance
python3 scripts/check-fixtures.py --input build/fixtures/acceptance
go test -a -tags integration -c -o build/bin/acceptance-qt.test ./integration/qt
python3 scripts/scenarios/resilience.py --build build --binary build/bin/acceptance-qt.test
python3 scripts/scenarios/performance.py --build build --fixtures build/fixtures/acceptance --binary build/bin/acceptance-qt.test
python3 scripts/scenarios/offline_security.py --build build --binary build/bin/acceptance-qt.test
python3 scripts/package.py --build build --output build/packages/uniedit
build/packages/uniedit/uniedit --check-runtime
```

При уже проверенной сборке `check.py --skip-build` всё равно требует полный
`build/reports/build.json`. `--only` даёт PARTIAL. Во время quality gate исходники
не меняются. Перед измерениями завершить конкурирующие сборки/санитайзеры.
Fixtures синтетические; acceptance содержит файлы до размера больше RAM,
поэтому нужны SSD и минимум 64 ГиБ свободного пространства. Логи и сырые пробы
сохраняются в `build/reports`, отчёты отмечают тёплый кэш без фиктивной очистки.
Для Linux offline harness требуется разрешение ptrace собственных потомков.

Видимое окно на текущем хосте проверяется отдельно:

```sh
python3 scripts/scenarios/linux.py --build build --package build/packages/uniedit --binary build/bin/acceptance-qt.test
```

Проверить открытие через меню/CLI/drop, Save дважды, clipboard, Undo/Redo,
IME commit внутри modal, dirty recovery и завершение workers. Qt input events
не подтверждают физическую клавиатуру/системный IME. Отдельный дистрибутив или
второй display backend не требуются. Нативные Windows/macOS могут оставаться NOT_RUN.

Контрольные пороги: Browse первый экран ≤2 с, RSS дерева ≤512 МиБ,
буквальный ERROR по 1 ГиБ ≤30 с с полным миллионом строк результата,
UI p95 ≤100 мс при ≥100 пробах, блокировки ≤1 с, Cancel ≤1 с, Follow ≤1 с.
Индексы: ≥5 парных A/B; при регрессии медианы >5% автоматический фон отключается.
Цвет: отказ/задержка/ресурсный отказ во всех трёх режимах сохраняют текст и историю.
Большой Edit/Save измеряется полностью, без ограничения 64 МиБ.

Аварийный профиль проверяет Save/WAL/экспорт, short write/ENOSPC/Sync/Close,
неизвестные схемы, реальные crash во время native apply/rollback и exact recovery.
Btrfs проверяется фактически, NTFS/ext4/APFS — контрактно с явными границами.
Доступность нового отчёта не превращает FAIL/NOT_RUN в PASS.

Пользовательская приёмка SC-001 пока NOT_RUN: участников нет. Протокол готов в
[usability.md](../../docs/validation/usability.md).
Порядок восстановления, очистки и отката: [operations.md](../../docs/operations.md).
Фактическая матрица: [P1](../../docs/validation/p1.md), [P2](../../docs/validation/p2.md).
