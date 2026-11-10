# Проверки на текущем Linux-хосте

Базовый прогон ниже сохранён в `build/history/pre-3270/reports`.
Повтор после изменения оформления описан в последнем разделе и в
[отчёте 3270](terminal-theme.md); прежние численные результаты не переизмерялись.

Конституция 3.1.0, FR-060/SC-010. Хост: Omarchy/Arch, Linux
7.2.15-1-omarchy x86_64, glibc 2.44, GCC 16.2.1, Go 1.27.3,
Qt 6.12.0 с проверенным Core5Compat patch, Python 3.14.8,
четыре логических CPU, около 8 ГБ ОЗУ, локальная Btrfs.
Другой дистрибутив, второй display backend или матрица архитектур не требуются.

`quality.json`, `package.json`, `package-standalone.json`, `linux-native.json`,
`resilience.json` и `offline-security.json`: **PASS**. T142 выполнена на этом хосте.
В ordinary/ASan/UBSan по 22 native набора: 129 passed, 0 failed, 0 skipped.

## Проверяемая граница

Общий gate проверяет Go test/vet/Staticcheck/race, реальные процессы worker,
Qt integration, четыре fuzz цели и все 22 собственных native набора в normal,
ASan и UBSan. Leak sanitizer не заявляется: `detect_leaks=0`.
Отдельный `resilience.json` подтверждает Btrfs Save/export/no-clobber,
short write/ENOSPC/Sync/Close, WAL/recovery, IOStalled/Wait и неизвестные схемы.
`performance.json` хранит реальные UI/RSS пробы, fixture hashes, тёплый cache
и исходы больших Browse/search/filters/index/color/Full/Windowed сценариев.

Пакет включает `bin/uniedit`, `bin/uniedit-worker`, `qt/lib`, Qt plugins,
`qt.conf`, launcher, лицензии и `package-manifest.json`. Оба ELF имеют
относительный **DT_RPATH `$ORIGIN/../qt/lib`**. Worker использует минимальное
окружение; bundled runtime доступен и после исключения LD_LIBRARY_PATH.
Пакет применим к совместимому с этим хостом glibc/display стеку, он не объявляется
универсальным бинарником для всех Linux. Подпись — только настроенным ключом.

```sh
. build/env.sh
python3 scripts/scenarios/linux.py --build build --package build/packages/uniedit --binary build/bin/acceptance-qt.test
```

Сценарий проверяет все hashes manifest, запуск packaged CLI `--help/--version`,
Qt `--check-runtime` из отдельного рабочего каталога и собственного XDG-профиля,
а затем пять GUI-сценариев в доступном оконном окружении:

- Открытие/редактирование, clipboard, Undo/Redo, полный Save дважды.
- CLI/drop/выбор локальных файлов и сохранение вкладок при ошибке файла.
- Close Cancel/Discard/Save без потери dirty данных.
- Qt IME commit и защита WAL во время открытого modal dialog.
- Завершение во время производной стилизации и точное dirty recovery.

Наблюдаются PID/start ticks GUI и workers, sampled RSS всего дерева и
физическое завершение всех наблюдённых owners; после выхода не должно остаться
живых процессов с файловыми ресурсами. Группа чужих процессов не завершается.

Реальный display с Qt input/clipboard/drop/QInputMethodEvent подтверждает общий
GUI маршрут. **Физическая клавиатура и системный IME daemon: NOT_RUN**.
Это не аппаратная приёмка и не native запуск другой ОС. Default sandbox не
разрешал доступ к display; для собственного тестового окна требуется доступ
к оконному сокету. Неподтверждённый запуск не считается PASS.

Автономность отдельно проверяется `offline-security.json`: seccomp запрещает
IPv4/IPv6, оставляя AF_UNIX; ptrace наблюдает только собственных потомков.
XXE не открывает sentinel, пользовательские строки/пути не попадают в product
JSONL diagnostics. Права private state Unix 0700/0600 и no-follow проверены
фактически. Подробности: [offline](offline-security.md), [отказы](resilience.md),
[эксплуатация и откат](../operations.md).

## Фактический нативный прогон

`linux-native.json`: пять выбранных Qt GUI-сценариев **PASS**,
время **18.314 с**, наблюдалось **33** собственных процессов
за весь прогон, живых после выхода **0**. Пик sampled суммы RSS
**152.83 МиБ**; сырые пробы — `linux-native-rss.json`.
Это ресурсный профиль этих сценариев, не измерение многогигабайтного Browse.
Modal Qt IME→WAL на реальном display: **1,547903 с**.
`package-help/version/check-runtime` также прошли в этом оконном окружении.

Все 441 файла manifest перечитаны с проверкой SHA-256. Отдельный
`package-standalone.json` подтверждает launcher и прямой ELF без SDK env
(шесть запусков), `package-*-ldd.txt` — разрешённые зависимости. Пакет
не зависит от Qt/CGO переменных build/env.sh; системные glibc/display драйверы
остаются зависимостью хоста. Подпись **NOT_CONFIGURED**.

Финальные crash-профили восстановили малый fixture за 0,404671/0,396242 с
с точным текстом и Undo. Финальная offline trace: ноль внешних сетевых
обращений и ноль XXE sentinel open; Qt/worker open/search/JSON/XML/recovery
выполнены под запретом IPv4/IPv6. Эти измерения не превращают физическую
клавиатуру и системный IME daemon из NOT_RUN в PASS.

## Повтор после оформления 3270

Текущий quality gate **PASS**, 17 шагов; normal/ASan/UBSan — по 22 набора,
129 passed, 0 failed/skipped. Новый пакет по прежнему пути
`build/packages/uniedit`: **443** файла, manifest SHA-256
`d0f6626f15ad95927639bd6194349e255fcc194e3137cd718507c7c93ce35928`.
Шесть standalone запусков без SDK env и native проверка всех hashes: PASS.

Повтор пяти GUI сценариев: **19,233 с**, **33** наблюдённых процесса,
**0** живых после выхода, sampled RSS **145,38 МиБ**.
Три font/glyph/моноширинность проверки Full/Windowed/Browse на реальном дисплее:
**PASS**, **4,824 с**; PNG только собственных синтетических окон находятся в
`build/reports/3270-native`. Новые измерения Browse/UI/отказов цвета —
`build/reports/terminal-theme-performance.json` и отдельный каталог
`build/theme-validation/reports`. Обычная регрессия и 10+10 повторов отмены
проверили исправления typed nil StoreFile и финального readonly fence.

Полный повтор crash/offline профилей не выполнялся. Их базовые результаты
остаются в историческом каталоге. Физическая клавиатура, системный IME daemon,
другие ОС и подпись сохраняют прежние явно указанные ограничения.
