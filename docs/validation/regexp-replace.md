# Regexp замена всего root (T075)

Проверено 2026-11-09 на текущем Linux-хосте, Go 1.27.3, Qt 6.12,
локальный Btrfs. C ABI 1.10, IPC 1.5; приложение и worker пересобраны.

Общий диалог Ctrl+H явно выбирает literal/regexp режим и весь текущий документ.
Pattern и replacement имеют независимые UTF-16 cursors, общий предварительный
RAM допуск и порционную передачу без ограничения одним IPC кадром. Regexp
compile/match и получение имён групп выполняются в изолированном Bulk worker.
Длинное имя группы также может занимать много кадров. Terminal hash/count
подтверждают весь draft имён/captures до использования.

Шаблон поддерживает `$1`/`${name}`/`$$`, group 0, многоразрядные номера,
пустые и неучаствовавшие группы. Неизвестная/некорректная ссылка ошибочна до
BeginEdit. `$1tail` означает group 1 с literal tail; повторяющееся имя адресует
первую группу. Это описанная грамматика замены, а не обещание всех форм Go Expand.
В literal режиме `$` не интерпретируется. Исходные/captured EOL сохраняются,
новые literal EOL следуют общему правилу вставки.

Native producer замораживается до snapshot. Pending native edit даёт Busy до
модификации root; при отказе прежний допуск возвращается только для той же revision
и здорового WAL. Весь output подготавливается на диске и применяется одним Commit,
с одной Go undo-группой. Сбой поздней строки, отмена и stale не публикуют часть
результата. Один read buffer на строку исключает аллокацию 64 КиБ на каждую capture.

В frozen диалоге redraw отключается до budget event: повторная раскладка большого
поля с font fallback между Submit и Grant больше не блокирует native ACK.
Retry возвращает полный редактируемый запрос. Диагностика timeout содержит только
номер команды; шаблон/путь не включаются в ошибку.

Доказательства в `build/reports/`:

- `replace-regexp-core.log`, `replace-core-race.log`: PASS. Семь codecs,
  mixed EOL, groups/optional/empty/доллар, пустой root, длинный Unicode range,
  revision+1, Undo/Redo, отказ после уже подготовленной строки, late Verify/stale,
  ошибочный шаблон без первого emit, отказ memory admission, bounded UTF-8 chunks.
- `replace-groups-worker.log`: PASS race; настоящее имя длиной 270000 bytes,
  подтверждённая порционная передача и корректный срок удержания memory credit.
- `replace-regexp-desktop.log`: PASS, 5.668 с на соответствующей функциональной
  ревизии. Qt dialog → worker → root → SafeSave UTF-16BE/BOM; группы и один
  Undo/Redo, неизвестная группа, literal вставка >256 КиБ без усечения.
- `replace-regexp-race.log`: PASS, 29.441 с. Тот же путь с часто чередующимися
  кириллицей/emoji и регрессия поиска current/opened/directory/Find Next.
- `replace-windowed-desktop.log`: PASS race, 16.262 с. Начальный Windowed,
  2.4 МиБ логического текста, совпадения вне загруженного окна, полный Save
  после замены и возврат исходных bytes одним Undo.
- `replace-dialog-native.log`: PASS, 4 Qt проверки. Независимый replacement
  cursor, допуск, frozen current scope, полная длинная Unicode вставка.
- `replace-input-native.log`: PASS, 6 Qt проверок; freeze не меняет текст,
  Document/undo, запрещает новый producer и отвергает pending edit.
- `replace-dialog-asan.log`, `replace-dialog-ubsan.log`,
  `replace-input-asan.log`, `replace-input-ubsan.log`: PASS.
  `search_dialog_test-address-leaks.txt`, `actions_test-address-leaks.txt`:
  PASS ASan/LeakSanitizer вне ptrace sandbox.
- `replace-go-all.log`, `replace-vet.log`, `replace-staticcheck.log`: PASS.
  `replace-dependency-provenance.log`: pinned исходники Scintilla/Lexilla/Qt
  проверены; эксперимент с cache threshold отменён, исходники зависимостей не изменены.
- Worker перекрёстно скомпилирован Windows amd64 без cgo. Пересобранное
  приложение прошло `--check-runtime` с offscreen Qt (exit 0).

Offscreen не подтверждает физический ввод/IME другой ОС. Во время отдельной
пробы большого поля с частым font fallback измерен max GUI gap около 1.18 с
без race и 1.22 с под race. Эта проба включает ввод поля/переключение диалога;
SC-005 ею не подтверждён. T076/T138 должны отдельно измерить ≥100 действий
во время фоновой работы и устранить недопустимые блокировки по условиям SC-005.
