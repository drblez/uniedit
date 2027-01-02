# Проверки редактирования и больших файлов

Проверки ниже относятся к реализации T055. После перехода на прямую запись в
`42d584a` сохранение существующего файла не заменяет его идентичность.
[Текущее сохранение](../storage/windows-save.md).

Проверка 2026-11-08 на текущем Linux x86_64 хосте, конституция 3.1.0.
Файловая публикация проверяется на Btrfs в build; Qt запускается offscreen
с изолированными XDG-каталогами, Fusion и compose. Это настоящий Qt/Scintilla
и отдельные рабочие процессы, но не подтверждение GPU или системного IME-демона.

## Проверенный путь

- `TestDesktopEditsWholeRootAndSavesTwice`: Qt input → proposal → add store →
  один Go Commit → подтверждение в интерфейсе; Ctrl+A заменяет весь корень документа, undo общий.
  Два сохранения сверяют опубликованную версию собственного нового inode, затем сохранение под новым именем
  создаёт новый файл. Подтверждённый сохранение под новым именем поверх существующего другого файла
  заменяет именно выбранное назначение; прежний источник остаётся неизменённым.
- `TestDesktopFullWindowedFullKeepsGlobalSelectionAndHistory`: бюджет дополнительного
  пиковое потребление памяти 16 МиБ, Paste 2 100 000 байт с 700 000 строк. переход с полного буфера на частичный и обратно,
  глобальное Ctrl+A и копирование и общая история отмены и повтора работают через разные проекции.
  История вставки содержит одну группу, а не число порций обмена с Qt.
- `TestClipboardResourceRefusalExportsWholeSelectionWithoutCut`: 5 МиБ выделения
  не допускаются в буфере обмена при заданном ресурсе. После явного выбора экспорт
  записывает полный UTF-8 файл; буфер обмена, исходный корень и пользовательский файл
  не меняются. Успех экспорта не позволяет Cut удалить выделение.
- `TestDesktopOpensCLIAndDropWithRealWorkersAndKeepsTabsAfterFileErrors`: повторная
  FileIdentity активирует вкладку; ошибочное/недоступное имя не закрывает остальные.
- `TestActionEditorOneDiskHistoryAndRejectedInputNeverCommits`: все семь кодировок,
  UTF-8 порции с разрезанными символами, отмена и повтор, readonly на уровне модели,
  неверная revision и malformed Unicode. Отказ не публикует root/history.
- Native `actions_test`: буфер обмена не меняется до полного проверенного Commit,
  Copy идёт через Go; готовый новый вид заменяет старый дескриптор в той же вкладке.
  Native `edit_events_test`: ввод с клавиатуры, через IME и из буфера обмена, seq, кредит Data и отмена проекции.

## Команды и локальные отчёты

```sh
. build/env.sh
export UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker"
export UNIEDIT_TEST_LOCAL_DIR="$PWD/build"
go test -race -tags integration ./integration/qt -run TestDesktop -count=1 -v
go test -race -tags integration ./integration/qt -run TestClipboardResourceRefusal -count=1 -v
python3 scripts/test-native.py --build build --suite actions --headless
python3 scripts/test-native.py --build build --suite edit_events --headless
```

Локальные результаты: `build/reports/phase3-desktop.log`, `phase3-modes.log`,
`phase3-save-as.log`, `phase3-export-selection.log`, `phase3-action-regression.log`,
`native-actions-none.json`, `native-edit_events-none.json`. Воспроизводимые контрольные данные
синтетические, большие данные и логи не включаются в Git.

T055 не означает завершения всей фазы 3: отдельная приёмка переключений, Find,
Replace, подсветки, shutdown/recovery, больших объёмов и конечная матрица проверок
ведётся в соответствующих задачах T056–T061. Нативные запуски Windows/macOS
не выполнялись и не объявляются успешными на основании контрактных тестов.

Общие проверки после подключения действий: `go test ./...`, `go vet ./...`,
`go tool staticcheck ./...`; изменённые конкурентные пакеты дополнительно
`go test -race ./internal/app ./internal/source ./internal/document
./internal/ui/qt ./internal/view ./internal/worker`. Все команды завершились
с кодом 0. Отдельно прошли реальные регрессионные проверки процесса состояния, сохранения, служебных объектов, корневых страниц и блокировки
с `-race` в `phase3-action-regression.log`. GoDoc `GOPROXY=off go doc
./internal/app Editor` сформировал документацию API без загрузки сетевых ресурсов.

## Проверка больших файлов

Среда исходного прогона — Linux x86_64, локальная Btrfs, Qt 6.12.0 и Go 1.27.3.
Использовались контрольные файлы размером 64 МиБ и больше физической памяти
хоста. Сценарий проверяет SHA-256 всего сохранённого файла, выделение всего
документа, отмену и повтор, отклик окна и суммарный RSS редактора и рабочих
процессов.

```sh
. build/env.sh
export UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker"
export UNIEDIT_TEST_LOCAL_DIR="$PWD/build"
export UNIEDIT_TEST_FIXTURES="$PWD/build/fixtures/acceptance"
python3 scripts/scenarios/editor.py --build build --fixtures "$UNIEDIT_TEST_FIXTURES" --native-smoke
python3 scripts/test-native.py --build build --suite all --headless
python3 scripts/test-native.py --build build --suite all --sanitizer address --headless
python3 scripts/test-native.py --build build --suite all --sanitizer undefined --headless
go test ./...
go vet ./...
go tool staticcheck ./...
go test -race ./...
go test -race -tags integration ./integration -count=1
```

Сценарий пересобирает тестовую программу с `-a`, поскольку кэш Go не отслеживает
изменения внешних библиотек C++. Через `--binary` можно передать уже пересобранную
программу. `--native-smoke` открывает видимые окна в текущем рабочем окружении.
Остальные проверки используют `offscreen`, тему Fusion, Compose и отдельные
профили XDG. Проверки выполняются на локальных синтетических данных.

Отчёт `build/reports/editor.json` хранит результаты каждого прогона. Стандартный
вывод, поток ошибок и замеры RSS сохраняются отдельно. Другие отчёты описывают
[проекции и поиск](editor-projection-search.md),
[подсветку](editor-styling.md), [завершение и восстановление](editor-shutdown.md).
Бинарные артефакты и большие синтетические данные исключены из Git.

Проверялись события `QInputMethodEvent`, цикл событий Qt и видимое окно Wayland.
Системный IME и GPU отдельных проверок не проходили. Пакеты платформенного слоя
Windows проверялись кросс-компиляцией. Нативных запусков на Windows и macOS в этом
прогоне не было. Команды `I`, `DD`, `CC`, `MM`, поиск по регулярному выражению
в нескольких файлах и операции со структурой проверялись на других этапах.

## Фактический итог T061 — 2026-11-08

Отчёт `build/reports/editor.json` получил статус `PASS` по четырём проверкам:
видимое окно Wayland, функциональная приёмка, файл на 64 МиБ и файл больше ОЗУ.
Объём физической памяти хоста составлял 8 250 978 304 байта.

| Контрольный файл | Открытие с частичной загрузкой | Сохранение всего файла | Пик суммарного RSS | Максимальная пауза между сигналами отклика окна |
|---|---:|---:|---:|---:|
| 67 108 864 байта | 7,15 с | 6,27 с | 112,62 МиБ | 62,43 мс |
| 8 589 934 592 байта | 612,39 с | 796,92 с | 103,91 МиБ | 50,68 мс |

В каждом прогоне проверены Ctrl+A и Ctrl+S, SHA-256 всего файла с вставленным
байтом, общая история отмены и повтора и завершение ожидающих операций.
Предел дополнительного потребления памяти составлял 32 МиБ. В RSS входила
память Qt, Go и рабочих процессов. Первый экран доступен до готовности
автономной базы.

Итоговая матрица: `go test ./...`, `go vet ./...`, Staticcheck, `go test -race
./...`, интеграционные тесты с рабочими процессами, изменённые сценарии Qt с
проверкой гонок и тесты Python прошли. Для Qt на C++ прошли все 12 наборов
и 79 тестов в каждом прогоне: обычном, с ASan и LSan, с UBSan. Кросс-компиляция
платформенного слоя Windows прошла. Документация проверена через GoDoc,
clang-doc, Doxygen и `pydoc`. `git diff --check` завершился без замечаний.

В первом большом прогоне редактор сохранил файл. Предел сценария в 25 минут
истёк при расчёте эталонной контрольной суммы. Результаты сохранены с префиксом
`timeout-25m-`. В повторном прогоне эталон сверили с манифестом до запуска окна,
а предел сценария увеличили до часа.
