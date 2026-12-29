# Командное поле: текущая проверка

T096/T098: закрытая P1 грамматика, отдельный typed Command и полная валидация
до запуска действий. ASCII имена нечувствительны к регистру, quoted аргументы
сохраняют UTF-8 и поддерживают только `\"`/`\\`. uint64 арифметика проверяется,
CONTEXT 0 и MaxUint64 допустимы; LOCATE 0, отрицательные/overflow значения,
лишние аргументы и хвост команд отклоняются. Shell отсутствует.

Нет fixed product лимита длины условия/команды. Перед lex подготовкой вызывается
admission peak; отказ/отмена возвращают zero Command, а SyntaxError не содержит
введённого текста. Проверка с literal больше 1 МиБ прошла.

`go test -race ./internal/command -count=1` — PASS (`command-parser.log`).
Фаззинг в двух рабочих процессах за 10 с: 78 661 исполнения, PASS (`command-parser-fuzz.log`).
Интеграция dispatcher и GUI/история ещё выполняются; это не приёмка T101.

T097/T099: `command-actions.log` — PASS с protected Editor/workers: literal
CHANGE ALL меняет обе строки, включая hidden, одна отмена возвращает исходный корень;
ReadOnly/invalid typed Command сохраняют bytes/view/history, autosave отсутствует.
Общий ExecuteCommand проверяет весь typed запрос до единственного callback.
LOCATE использует GUI global handler с аргументом вместо повторного диалога;
ONLY/CONTEXT/EXCLUDE — тот же filter job с уже проверенными параметрами.

COLS: `column_ruler_test-none.txt`, 3/3 PASS. Указатель на объект `Document` в Scintilla, текст,
selection/undo сохраняются; устаревшая привязка отклонён. Шкала принадлежит UI, не root.
App/parser race и прежний замена по регулярному выражению: `command-app-build.log` — PASS.

T100/T101 завершены: `commands.json` — PASS, actual Qt сценарий 15,71 с.
Проверены Enter→admission→порционная передача→parser→общие действия,
все восемь P1 команд, hidden FIND, пересечение/полный RESET фильтров,
quoted literal, COLS, CHANGE next/ALL, одна группа Undo и отсутствие autosave.
Частичный буфер: оба совпадения за видимым фрагментом заменены в полном корне;
сохранение всего документа подтвердил результат, Отмена и сохранение восстановили исходные байты.
ReadOnly и ошибочные формы не меняют revision/текст; LOCATE за концом отклонён.
UTF-8 команда >256 КиБ передана целиком. Регулярное выражение выполняется только через
явный общий диалог; captures/одна группа Undo проверены тем же сценарием.

История, незавершённый ввод, Up, Down и Tab и новая пустая строка команд: `command_bar_test-none.txt`
и `command_bar_test-address.txt`, 4/4 PASS. История Go — только сеанс,
каждая копия имеет admission/release, нет сериализации/логирования текста.
COLS: `column_ruler_test-undefined.txt`, 3/3 PASS. Все проверки GUI проведены
с Qt offscreen/compose: это не подтверждение аппаратного ввода/IME.

Bridge 1.13: command событие содержит только token, binding и численные оценки.
Текст заморожен до допуска, затем читается порциями ≤64 КиБ; token разрешается
во всех исходах, устаревшая привязка отклоняется до выполнения. В очередь действий
текст не копируется; ресурсный отказ оставляет его в поле без исполнения.
