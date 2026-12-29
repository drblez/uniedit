# Обычные действия редактора — T055

Проверки ниже относятся к реализации T055. После перехода на прямую запись в
`42d584a` сохранение существующего файла не заменяет его идентичность.
[Текущее сохранение](../file-operations.md).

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
