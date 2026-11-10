# Виртуальная панель результатов — T071

Проверено 2026-11-09 на текущем Linux x86_64 хосте, Qt 6.12.0 / Go 1.27.3.

`ResultsModel` — QAbstractTableModel в нижнем `ResultsPanel` dock: окно до 4096
ordinals, preview cache ≤1 МиБ, асинхронные запросы страниц без I/O в paint/data.
Полные uint64 счётчики не становятся массивом items и не переводятся в double.
Рост набора сохраняет preview, а переход к далёкому ordinal сохраняет прежнее
окно до готовности новой страницы. Источники сгруппированы последовательными
строками с заголовком первого элемента группы. Видны исходные номера, Unicode
подсветка, отдельные полнота/актуальность и число пропусков. Пустой regexp-range
показывается caret-границей, полный текст остаётся в дисковом store.

Проверены три независимые вкладки, переключение, Repeat и создание четвёртого
ID без замены прежнего набора. `SearchRequest.Repeat` закрепляет новый ID и свежие
версии буферов. Close удаляет native вкладку только после команды Go с проверкой
store generation. Действия обычного поиска подключаются в T072; навигация в
документ и production export остаются в T073/T074.

`ResultPageReader` читает опубликованный ResultStore/Ledger через отдельные
readonly Viewport backends. Preview ≤512 UTF-8 bytes заканчивается полной rune.
Проверка 100001 совпадения получила preview 510 bytes с 170 Unicode highlights
и точный диапазон 100001; прочитано менее 512 КиБ, многомегабайтный blob целиком
не загружен. Реальный app/worker сценарий семи кодировок сформировал native page
из 14 подтверждённых строк.

## Проверки

- Все 13 native suites: PASS, включая 6 проверок results suite.
- Results с ASan/LeakSanitizer и UBSan: PASS; инструментированы ui/lex исходники.
  LSan запущен вне песочницы, поскольку внутри он завершался из-за ptrace.
- Go tests, vet, staticcheck и race: PASS.
- Проверены ordinals выше 2^53, Unicode byte→UTF-16 spans, malformed/late pages,
  bounded cache, сохранение прежнего окна и настоящий queued C ABI State/Page/Close.
- `build/reports/results-panel.png` просмотрен: вкладки, группы, статус и
  подсветка видимы. Offscreen не подтверждает физический ввод/IME.
  Миллион в Qt metadata fixture проверяет виртуализацию; полная GUI-приёмка
  миллиона дисковых строк остаётся в T076.

Отчёты в `build/reports/`: `results-native-all.log`, `results-native-asan.log`,
`results-native-ubsan.log`, `results_test-*.txt`, `results-preview.log`,
`results-reader-worker.log`, `results-go-all.log`, `results-vet.log`,
`results-staticcheck.log`, `results-go-race.log`.

Native C ABI обновлён 1.5→1.6; пользовательские файлы не меняются. Откат требует
согласованной пары Go binary/native archive. IPC остаётся 1.3.
