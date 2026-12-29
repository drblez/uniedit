# Проекции, локальный поиск и замена — T056–T058

Проверено 2026-11-08 на текущем Linux x86_64/Btrfs хосте с Qt без видимого окна,
изолированным профилем и настоящими процессами worker. Конституция 3.1.0.

## Результаты

- T056: оценка включает UTF-8 gap buffer, стили, индексы строк, layout,
  рабочие буферы и очереди. Неизвестное число строк оценивается сверху, overflow
  не превращается в допуск. Full загружается порциями с повторным измерением
  памяти не реже 150 мс; отсутствие ресурса переводит в частичном буфере один раз.
  Возврат требует 25% запаса. Размер корня не ограничивается порогом файла.
- `TestProjectionBudgetChangePreservesLogicalState` изменяет только бюджет RAM
  конфигурации при том же документе: переход с полного буфера на частичный и обратно. идентификатор корня и ревизия,
  курсор, логическое выделение [10,100), viewport byte offset 10005 и XOffset=4
  сохранены. Внутренний способ буферизации не вынесен в пользовательский сценарий.
- `TestDesktopFullWindowedFullKeepsGlobalSelectionAndHistory` дополнительно
  проверяет глобальное Ctrl+A и копирование, один Undo всего Paste, Redo и возврат Full
  после маленькой замены. Программная проекция не создаёт независимой истории.
- T057: Find Next читает текущий признак несохранённых правок корень, учитывает Unicode SimpleFold и границы
  слова, сохраняет глобальные UTF-8 координаты через произвольные границы порций.
  До rune/KMP таблиц выполняется допуск по фактической RAM. EOF не запускает wrap.
- T058: Replace All готовит результат на диске и публикует один Commit на исходной
  revision. Исходные смешанные EOL сохраняются; только новая replacement-вставка
  использует InsertionEOL. Нехватка места, устаревшая ревизия и Cancel не меняют root.
  Автоматического сохранения нет. Рабочая память O(образец+порция), O(n+m)
  сканирование; соседние совпадения не копируют весь хвост на каждом шаге.

`TestFindAndReplacePreserveUnchangedEOLAndSingleHistory` прошёл для UTF-8,
UTF-16LE/BE, Windows-1251/1252, KOI8-R и CP866. Проверены mixed CRLF/CR/LF,
поток больше одной порции, перекрытия, один Commit, Undo и Redo.
`TestReplacementFailureAndCancelKeepAuthoritativeRoot` подтвердил отказ записи,
отмену во время подготовки, устаревшую ревизию и отсутствие совпадений без частичной публикации.
`TestLocalStreamingBoundaries` проверил каждый размер порции, включая разрывы
многобайтных символов, греческий sigma SimpleFold, границы слова и перекрытия.

`TestFindCurrentDirtyRootNoWrapAndReplaceOneUndo` прошёл через настоящие Qt диалоги:
поиск видит введённый X до сохранения; найденные позиции в буфере Scintilla [4,9) точны; два Find Next
после EOF не переходят к началу. Замена двух `aa` на `ZZ` отменяется одной отменой,
сохраняет предыдущий ввод X, повторяется одним Redo. Файл меняется только по Save.

## Повторение

```sh
. build/env.sh
go test -race ./internal/app ./internal/search ./internal/worker
go vet ./internal/app ./internal/search ./internal/worker
go tool staticcheck ./internal/app ./internal/search ./internal/worker
UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker" \
UNIEDIT_TEST_LOCAL_DIR="$PWD/build" \
go test -race -tags integration ./integration/qt \
  -run 'TestFindCurrent|TestProjectionBudget' -count=1 -v
```

Все перечисленные команды завершились с кодом 0. Отчёты:
`phase3-find-replace-race.log`, `phase3-find-vet.log`,
`phase3-find-staticcheck.log`, `phase3-find-projection.log`, `phase3-modes.log`.
Это не приёмка всей фазы 3: T059–T061 имеют собственные условия и проверки.
