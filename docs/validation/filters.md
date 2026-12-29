# Фильтры: промежуточная проверка

T088: PASS на текущем Linux-хосте. `integration/filter_view_test.go` проверяет
управляемый ввод-вывод в рабочем процессе, копирование visible строк и отказ изменять hidden диапазон.
`integration/qt/filter_view_test.go` проверяет настоящий dispatcher/диалоги:
ONLY ERROR → CONTEXT 1 → ONLY disk → EXCLUDE near → Copy → отклонённый Paste →
RESET. Исходный файл/ревизия не меняются. Пустой результат не заменяет документ;
RESET возвращает прежний дескриптор и тот же Scintilla Document.

Отчёты: `build/reports/filter-integration.log`, `filter-qt.log`.
Ядро фильтра/visibility и семь кодировок: `filter-job-race.log`,
`filter-selection-race.log`. Нативное удержание/RESET: ASan,
`projection_test-address.txt`, 10 проверок без ошибок.

Рабочий набор ограничен: bitmap 8 КиБ, LRU 8 МиБ на mask, ограниченная экранная страница,
необязательные 2048 sparse checkpoints. Маски живут на диске, не в массиве строк
всего файла. Готовые capabilities закрываются между действиями; при новом draft
прежние masks читаются readonly рабочий процесс, не исчерпывая 16 permits Bulk.

Это не финальная приёмка T095: навигация/перестроение после правки и профили
1/4 ГиБ ещё проверяются.

## Подключение и выделения (T092–T094)

PASS: полный `^TestFilter` GUI набор (`filter-qt.log`): empty/reset identity,
intersection/context/exclude/copy/hidden-edit rejection, LOCATE hidden,
visible edit + manual rebase + отмена и повтор, копирование в режиме просмотра и сброс фильтра,
Home/End/Left в строке 2 МиБ, переход от просмотра к редактированию, независимые группы отмены после
пересоздания view, исходные роли UTF-8/UTF-16 по обе стороны hidden gaps.
ASan и UBSan: `projection_test`, по 11/11, `filter-native-test.log`,
`filter-native-ubsan.log`. проверка гонок в Go: `filter-app-race.log`; дополнительно
`filter-history.log` проверяет историю и существующие замена по регулярному выражению cases.

Редактируемый фильтр — отдельная Scintilla Windowed проекция, режим просмотра исходного файла —
BigFileView. Исходный буфер Scintilla удерживается до RESET. Маска не владеет текстом.
Неоднозначная массовая перестройка строк оставляет полный документ и явное
Stale состояние ручных исключений до RESET. Она не приписывает old line IDs
другой версии и не объявляет старую маску Ready.

## Приёмочные профили T095

PASS: `scripts/scenarios/filters.py --build build --fixtures build/fixtures/acceptance --binary build/bin/filter-qt.test`; `build/reports/filters.json`.

| Контрольный файл | ONLY, с | Cancel, с | UI p95, мс | Пик RSS дерева, МиБ |
|---|---:|---:|---:|---:|
| search-1gib.log | 10.857 | 0.009283 | 26.555 | 129.43 |
| alternating-4gib.log | 42.930 | 0.005548 | 29.445 | 118.73 |

4 ГиБ — независимый сгенерированный контрольный файл с 4 194 304 чередующимися ERROR/INFO строками. ONLY даёт 2 097 152 строки, CONTEXT 3 — 4 194 305 logical строк с пустым EOF, EXCLUDE INFO — 2 097 153. Для 1 ГиБ проверено 1 000 000 совпадений, контекст 1 000 003, после EXCLUDE ERROR — три строки. Второй ONLY, empty view, RESET и действительный Cancel выполнялись через Qt dispatcher. SHA-256 до/после совпадают для обоих полных файлов; Source просмотр не создаёт dirty/history. RSS измерялся для всего дерева процессов каждые 20 мс. Headless/offscreen, OS cache не очищался; файлы проверены/созданы перед чтением, это не с непрогретым кэшем результат.
