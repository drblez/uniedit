# T072: области поиска и общий Find Next

Реализованы обычные Find/Find Next и Ctrl+Shift+F, видимый выбор текущего буфера,
открытых буферов либо каталога на диске; literal/regexp, регистр, слово целиком,
кодировка и срок одного regexp-вызова. Диалог открывается асинхронно. После
ресурсного допуска запрос передаётся порциями без предела одного IPC кадра.

Find All фиксирует версии/pins на actor и передаёт работу одному Bulk coordinator.
Readonly preview reader работает отдельно через Viewport, страницы проверяются по
set/generation/sequence. Подсветка уступает Bulk на границах безопасных порций.
При выходе coordinator отменяются/ожидаются до снятия root pins; IOStalled не
снимает память и refs до физического Wait. State memory RPC не отменяется вместе
с поиском. Регулярное выражение проверяется worker до создания набора/обхода.

Find Next использует тот же SearchScanner/LineMapper и pinned root либо проверенный
SourceRoot. Координаты учитывают BOM и разные кодировки pieces. После нулевого
совпадения повторный Next пропускает только этот hit на том же cursor. Wrap нет.
Browse показывает точный исходный номер строки и локальное UTF-8 выделение;
неполный draft страницы не заменяет текущий экран. Legacy Editor.FindNext также
использует общий matcher; Replace пока остаётся буквальным до T075.

Проверки на текущем Linux-хосте:

- `build/reports/find-next-core.log`: PASS для семи кодировок, raw cursor,
  исходного номера, EOF без wrap, нулевого hit и stale SourceVersion.
- `build/reports/search-dialog-tests.log`: PASS, настоящий Qt query document,
  >256 КиБ Unicode, ограниченные порции, отказ недостаточного credit.
- `build/reports/search-browse-selection.log`: PASS, 7 Qt checks, UTF-8 границы,
  выделение/caret без изменения текста и сохранение старой страницы до Finish.
- `build/reports/search-desktop-integration.log`: PASS, Find/Next/Replace/undo;
  dirty Current = 2 строки/3 hits, Opened = 3/4, Files = 2/2;
  regexp Current = 2/3, четыре независимые Qt модели и ленивые страницы.
- `build/reports/search-desktop-race.log`: PASS тех же сквозных сценариев с race;
  дополнительно unsupported lookbehind отклоняется без нового набора;
  последовательный regexp Next выделяет точные глобальные диапазоны.
- `build/reports/search-actions-go-all.log`, `search-actions-vet.log`,
  `search-actions-staticcheck.log`: Go test/vet/Staticcheck PASS. Staticcheck
  запущен из уже подготовленного локального executable без загрузки модулей.

Qt проверки выполнены offscreen, реальный ввод/IME этим отчётом не подтверждён.
Нативная приёмка и SC-004–SC-006 остаются отдельной T076; T073/T074/T075 открыты.
