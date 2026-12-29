# Открытие любых файлов

Фаза 15, T152–T158. Любой файл, включая двоичный, открывается. Управляющие
символы показываются мнемониками, недопустимые байты — блоками `xHH`,
неизменённые байты сохраняются побайтно, без замены на U+FFFD. Правило
проекции — research.md R-04; поведение операций — spec.md FR-002, FR-005,
FR-007, FR-008, FR-012, FR-013, FR-019, FR-021.

Хост: Windows 11 Pro 10.0.22631, Go 1.27.3, Qt 6.12.0, MinGW-w64 13.1.
Коммит прогона: `fd12a5f`.

## Go

- `go test ./internal/source/... ./internal/view/... ./internal/search/...
  ./internal/result/... ./internal/ui/qt/... ./internal/app/... ./internal/document/...
  -count=1`: PASS во всех пакетах.
- `go test ./internal/source -run '^$' -fuzz '^FuzzDecoderProjection$' -fuzztime 60s`:
  PASS, 664 375 запусков, 162 образца корпуса. Отказов декодера, кроме BOM, нет;
  сумма ширин в исходных байтах равна длине входа; для UTF-8 проекция равна входу.

## Интеграционные тесты с `uniedit-worker`

`go test -tags integration ./integration -run '^(TestBinaryFiles|TestUTF16InvalidUnits|TestRecoveryBase|TestOpenedSource|TestSearchScope|TestGroupedSearch)' -count=1`,
`UNIEDIT_TEST_WORKER=build\bin\uniedit-worker.exe`: PASS, 24,2 с.

| Тест | Проверка | Итог |
|---|---|---|
| TestBinaryFilesOpenFirstScreen | NUL, ESC, `E2`, `80…FF`, 1 МиБ случайных байтов, префиксы `FF FE 00 00` и `00 00 FE FF`: первый экран равен байтам файла | PASS |
| TestBinaryFilesRoundTripWithoutEdits | SHA-256 после сохранения без правок равен исходному: двоичный UTF-8, Windows-1251 с `0x98`, UTF-16LE нечётной длины с одиночными суррогатами, один байт `FF`, пустой файл | PASS |
| TestBinaryFilesEditsPreserveUntouchedBytes | Правки между недопустимыми единицами не меняют нетронутые байты; отмена всех правок возвращает исходный файл | PASS |
| TestUTF16InvalidUnitsRewriteRestoresBytes | ReplaceAll в UTF-16LE и UTF-16BE восстанавливает одиночные суррогаты и нечётный последний байт | PASS |
| TestBinaryFilesRecoverWALOfBinaryDocument | Восстановление WAL двоичного документа: полный журнал и журнал без последнего байта | PASS |
| TestRecoveryBaseRefusesSourceChangeAndSyncFailure | Неполная последовательность `F0 9F` переносится в хранилище побайтно | PASS |
| TestSearchScopeUsesRealWorkersAndPublishesOnlyDurableResults | Поиск по каталогу с двоичным файлом: 9 источников, 0 пропусков, 15 строк, 22 совпадения, Completed | PASS |
| TestSearchScopeSearchesFilesWithInvalidBytes | Файл с недопустимыми байтами обрабатывается целиком, текст строк передаётся без изменений | PASS |
| TestSearchScopeReadFailureKeepsConfirmedPrefixAndContinues, TestGroupedSearchReadFailureDiscardsOnlyDraftMetadata | Отказ чтения посреди файла сохраняет подтверждённый префикс | PASS |

## Тесты C++ и Qt

Наборы на платформе windows, все PASS: byte_display 20, projection 11,
big_file_view 8, results 9, edit_events 12, lex_equivalence 20, json_styles 4,
xml_styles 4. Проверяются мнемоники NUL, ESC, DEL, C1, LS/PS и блоки `xHH`
в Scintilla (вид `Blob`), режиме просмотра и панели результатов; границы и hit-test по
правилам Go; отклонение внутреннего перетаскивания недопустимых байтов;
эквивалентность подсветки с эталонной Scintilla на `eda080`, `f09f`, `ff`,
`efbfbe` и JSON-строке с тройкой UTF-16.

## Не проверено

- Санитайзеры ASan/UBSan: на Windows не запускаются.
- Приёмочные файлы по 64 МиБ случайных байтов и нулей в `scripts/scenarios/editor.py`.
- Визуальная сверка с Notepad++.
