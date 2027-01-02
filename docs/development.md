# Сборка и разработка UniEdit

## Сборка и запуск

Нужны Go 1.27.3, Python 3.11+, Qt 6.12.0 Core/Gui/Widgets/Core5Compat/Qt Test,
комплект инструментов C++17, qmake и make. Core5Compat должен содержать исправление
CVE-2026-100140, проверенное по `third_party/manifest.json` и `qt-build.json`.
Версия qmake сама по себе не подтверждает исправление. Scintilla 5.6.9 и
Lexilla 5.5.5 собираются из архивов с проверкой SHA-256.

```sh
python3 scripts/build.py --output build --mode release --jobs 2 --emit-env sh
. build/env.sh
build/bin/uniedit --help
build/bin/uniedit -- файл.txt
build/bin/uniedit --read-only -- файл.txt
build/bin/uniedit --browse -- журнал.log
```

На Windows используются совместимые версии MinGW-w64, Qt и CGO. Укажите
`--emit-env powershell` и выполните `. .\build\env.ps1`. На macOS используются Qt
и Clang. Прежний Windows SDK закрепляет GCC 13.1.0. Для SDK с GCC 15.1.0 версия
задаётся в поле `windows_gcc_version` файла описания комплекта.
`UNIEDIT_QT_SDK` выбирает отдельный файл описания с теми же проверками контрольных
сумм и исправлений Qt.
Локальный [Windows-комплект под Wine](validation/windows-wine.md) запускается
через `python3 scripts/wine.py`. Глобальные настройки Go не меняются.
Для macOS с установленным Qt 6.7.3 есть [проверенная последовательность сборки](build-macos.md).
Для автоматической сборки и проверки на Windows настроен
[GitHub Actions](validation/github-actions.md); готовые `.exe` и DLL
доступны в артефактах запуска.

## Проверки и поставка

```sh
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

Проверка работы без сети в Linux использует seccomp и ptrace только для собственного
дерева процессов. Если среда запрещает ptrace, проверка завершается с `FAIL`.
Скрипты используют синтетические данные и новые профили. Тесты производительности
выполняются последовательно и могут занимать десятки минут.

Полная проверка сборки включает `go test`, `go vet`, Staticcheck 0.8.2, проверку
гонок, запуск рабочих процессов и тесты Qt. Отдельно выполняются фаззинг IPC, WAL
и индексов и тесты C++ в обычной сборке, с ASan и с UBSan. При запуске с `--only`
отчёт получает статус `PARTIAL`, а упаковка недоступна. Пакет содержит оба
исполняемых файла, динамические библиотеки Qt, плагины, лицензии и манифест
с контрольными суммами SHA-256.

Команда `go doc -all ./internal/document` показывает правила работы с
координатами и транзакциями. Команда `python3 -m pydoc scripts/metrics.py`
показывает правила измерений. Отчёты GoDoc, Doxygen и `pydoc` находятся в
`build/reports/api`. [Условия проверок](validation/p1.md).

## Устройство редактора

Go хранит текст, историю изменений и результаты поиска. Qt и Scintilla
отображают весь текст или его часть. Поиск, замена, выделение и сохранение
используют весь документ. Перед редактированием создаётся рабочая копия.

Встроенные команды Lua из `internal/scripting/builtin/` включаются в оба
исполняемых файла. Разбор JSON и XML, XPath, загрузку узлов дерева и применение
правок выполняет ядро редактора. Версия Golua закреплена в `go.mod`.
[Локальные изменения в Golua](../third_party/golua/UNIEDIT-PATCH.md).

- [Спецификация](../specs/001-uniedit-editor/spec.md)
- [Команды и интерфейс](../specs/001-uniedit-editor/contracts/commands.md)
- Хранилище. [Доступ к файлам](storage/windows-save.md),
  [формат сеанса](storage/session-v1.md),
  [журнал предварительной записи](storage/wal-v1.md),
  [уплотнение страниц](storage/compaction.md)
- [Ресурсы значка](application-icon.md)

## Отчёты о проверках

- [Отчёты по функциям и платформам](validation/)
- [Сводки P1](validation/p1.md) и [P2](validation/p2.md)
- [Открытие, редактирование и сохранение больших файлов](validation/editor-actions.md#проверка-больших-файлов)
- [Проверки хранилища](validation/resilience.md#проверки-хранилища)
- [Сборка и выпуск установщика Windows](validation/windows-installer.md)

## Очистка и откат

Закройте приложение и дождитесь выхода всех рабочих процессов. Если остались
несохранённые документы или незавершённые операции сохранения и экспорта,
скопируйте весь [каталог состояния](operations.md#восстановление-сеанса).
Сохраните `base`, `add`, `root`, `history`, `wal`, `recovery`, `manifest`, `save`,
`session`, `export` и неизвестные объекты. Даже `cache` нельзя удалять массово,
пока экспорт использует его данные. Штатная очистка удаляет отдельный объект
кэша после закрытия всех его владельцев. Перед удалением `build/` завершите
тесты, скопируйте нужные отчёты и проверьте, остались ли там файлы восстановления.

Для отката закройте приложение после сохранения или подтверждённой записи
данных восстановления. Скопируйте каталог состояния и верните предыдущий комплект
исполняемых файлов целиком, включая рабочий процесс и Qt. Сначала запустите
старую версию на копии состояния. При неизвестной схеме прекратите запись,
сохраните оригинал и вернитесь к версии, которая читает эту схему. Номер схемы
вручную не изменяйте. Для подписи пакета локально задайте `UNIEDIT_SIGN_IDENTITY`.
Без ключа отчёт содержит статус `NOT_CONFIGURED`.
