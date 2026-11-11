## Дополнение C ABI 1.12: Browse и глобальная навигация

`BROWSE_STATE=51`: тот же binding; arg0 bits 1 Follow/2 автопрокрутка,
arg1/flags=0; payload безопасный UTF-8 статус без содержимого файла.
`OPEN_BROWSE=27` — глобальное открытие без подготовки Edit;
`FOLLOW=28`, `AUTOSCROLL=29`, `PREPARE_EDIT=30` — отдельные действия вкладки.
`--browse` задаёт начальное представление, `--read-only` независимо задаёт право записи.
`BUILD_INDEX=31`/`--index` явно запрашивает idle порции; automatic policy требует
пять реальных A/B пар и запрещает регрессию >5%. `SELECT_POSITION=32` передаёт
локальный cursor uint32, viewport uint31 в bits 32..62 и Shift в bit 63;
WindowMap/binding обязателен, mouse drag coalesced и не переносится на другой кадр.


`NAVIGATION_STATE=50` использует тот же document/revision/window binding; arg0 —
полный stored размер uint64, arg1 — stored viewport offset ≤ arg0, flags=0/1 —
показ нормализованной полосы. Payload — LE uint64 в диапазоне 0..1000000,
рассчитанный Go без float. Qt не читает файл и не хранит полный индекс.
`GOTO_LINE=25` открывает строковый ввод uint64; `SEEK=26` возвращает arg1 шкалы.
Коалесцированный drag сохраняет один последний запрос при UE_BUSY и отменяется
при смене вкладки. Logical cursor/selection не заменяются локальными краями окна.

# Контракт C ABI и worker UniEdit, версия 1

## Дополнение C ABI 1.10 и IPC 1.5: regexp замена

SearchDialog arg0=2 выбирает замену всего текущего root; scope фиксирован current,
режим regexp включается явно. Query metadata добавляет action replace,
pattern_units и replacement_units. Event budget upper=4×сумма UTF-16 units;
Go допускает оба поля до чтения. Command 48 ReplacementRead читает шаблон своим
независимым cursor/token, с теми же строгими ≤64 КиБ UTF-8 chunks, что SearchRead.
Ни pattern, ни replacement не ограничены одним IPC кадром. При literal режиме
`$` сохраняется как обычный текст; при regexp доступны `$1`, `${name}`, `$$`,
включая group 0. Неизвестная группа/некорректная ссылка отклоняется до BeginEdit.
Неучаствующие и пустые группы дают пустой текст; `$1tail` — group 1 и literal tail.

Command 49 InputAdmission меняет только временный допуск native producer для
точного editor binding: arg0=0/1, ACK arg0=предыдущее состояние. Pending edit,
loading или failed projection дают Busy; текст/Document/undo не меняются. Замена
замораживает producer до snapshot/BeginEdit; отказ восстанавливает прежний допуск
только при той же revision и здоровом WAL. Успешная проекция сама включает ввод.
Frozen query отключает redraw до выдачи budget event, чтобы большой QTextDocument
не блокировал очередь Grant. Retry возвращает тот же полный редактируемый query.

IPC 1.5 MatchGroups принимает те же PlanMatchArgs и PatternReference, компилирует
выражение под ComputeGate и выдаёт CommitBatch: LE uint64 group/totalBytes/offset
и ≤64 КиБ UTF-8 имени. Unnamed группы также имеют запись с пустым именем. Большое
имя может занимать много кадров. Terminal hash/count подтверждают весь draft;
ошибка отбрасывает его целиком. Parent допускает одновременно compile peak worker,
свой массив имён/порции и таблицы шаблона; IOStalled удерживает credit до Wait.

Замена читает pinned input той же DocumentID/RootID/revision, получает captures
только после terminal ответа каждой строки и подготавливает весь output на диске.
Unmatched/captured текст и исходные EOL сохраняются; новые literal EOL проходят
общее правило вставки. Поздний отказ/Cancel/stale не публикуют частичный root.
Успех — один общий Commit/Go undo независимо от native окна или курсора.

## Дополнение C ABI 1.9 и IPC 1.4: экспорт результатов

Event 8 сохраняет set ID/generation/sequence. Действия 5 ExportAll и 8 Recover
не имеют payload/координат. 6 ExportSelected и 7 Copy принимают owned payload
LE uint64 row IDs: строго возрастающие значения, ≤4096 ID текущего native окна.
Пустой выбор для Copy означает весь подтверждённый префикс. Это размер одного
пакета UI, а не максимум выбранного набора: действия 9 ExportRange и 10 CopyRange
адресуют весь набор через arg1=first (с нуля), requestID=count, оба uint64.
Переполнение, выход за frozen boundary и malformed payload отклоняются;
получатель освобождает owned payload при любом исходе.

Action 24 ExportRecovery доступен без редактора/панели. Dialog 10 возвращает
1 Continue, 2 Discard, 0 Later; Later сохраняет все удержания. Clipboard commands
25–28 разрешены также с нулевым view/document/revision/generation: это отдельный
application transfer результатов. Begin следует после допуска полного размера,
Chunk имеет точный offset/token, только полный корректный Commit меняет clipboard.
При отказе ресурса предлагается файловый экспорт того же frozen prefix.
Проход измерения Copy проверяет payload потоковым UTF8Validator; строка с недопустимыми
байтами даёт ErrInvalidEncoding до Begin с сообщением, предлагающим экспорт в файл.
Эта ошибка не переводит Copy в экспорт автоматически.

IPC 1.4 добавляет scoped Bulk команды ExportOpen/Objects/Read/Write/Shrink/Sync/
CloseTemp/Publish/Published/SyncPublished/Discard/Close. Handle закреплён за worker
generation и одним operation ID. Read ≤128 КиБ (JSON base64 помещается в кадр),
Write ≤256 КиБ; неизвестные команды/перекрёстные bindings запрещены. Родитель
не объявляет публикацию по одному запросу: переносит доказательство лишь внутри
той же capability/operation; после restart принимает только terminal ответ полного
native stat/identity/SHA обследования с реально завершёнными I/O шагами.

ExportObject{1,1} — registry удержаний; State может открыть его OpenOrCreate под
OS lock сеанса. Bulk открывает ReadWrite и удерживает дополнительный LockSession
до закрытия target. Это блокирует новый процесс даже при смерти parent до первой
контрольной точки. LockSession других ExportObject запрещён. Writable CacheObject
и ExportObject допускают SyncCache каталога, включая повторно открытые журналы;
RemoveCache не удаляет ExportObject. Temp имеет отдельный неблокирующий OS lease
в private transaction directory; CloseTemp не снимает lease.

## Дополнение C ABI 1.8: точное совпадение и раскрытие

Event 8 Navigate использует requestID как нулевой uint64 ordinal совпадения
в исходной строке; arg1 по-прежнему задаёт ordinal строки. Ноль сохраняет прежнее
поведение перехода к первому совпадению. Для Repeat/Close requestID остаётся нулём;
Page сохраняет requestID=count. Диапазон выбирается непосредственно на диске,
независимо от сокращённого preview и числа совпадений в строке.

SetSelection (6) принимает flags=1 (UE_SELECTION_REVEAL) для явного раскрытия
исходных строк диапазона. Прочие bits отклоняются. При flags=0 восстановление
selection/scroll сохраняет прежнее сворачивание. Раскрытие не меняет текст/undo.
Переход проверяет set/generation и полный range; append новых результатов
разрешает старый sequence для уже immutable строки, будущий sequence запрещён.
Root/revision буфера либо наблюдаемая SourceVersion проверяются до смены cursor.
Устаревший результат остаётся в панели с Stale; пользователь может отменить
переход либо явно повторить поиск в новый ID с текущими версиями.

## Дополнение C ABI 1.7: полный поисковый запрос

Commands 44 SearchDialog, 45 SearchGrant, 46 SearchRead, 47 SearchResolve добавляют
порционную передачу query без ограничения одним кадром. SearchDialog проверяет
editor binding, arg0=1 выбирает начальную область каталога. Его ACK requestID
становится token; Event 9 SearchQuery содержит тот же token/binding, arg0=1
означает запрос допуска, arg1 — верхнюю оценку UTF-8 bytes (4 × UTF-16 units).
arg0=0 означает отмену; payload отсутствует.

SearchGrant: arg0=token, arg1=RAM credit ≥ upper+2 МиБ; ACK владеет JSON metadata
action next/all, scope 1/2/3, directory, recursive, encoding 0..8, regexp/case/word,
budget_seconds. Pattern передаётся отдельно. SearchRead: arg0=token, arg1=UTF-16
cursor; ACK владеет ≤64 КиБ строгого UTF-8, arg0=следующий UTF-16 cursor,
arg1=1 только на EOF. Суррогатная пара не разрезается. SearchResolve:
arg0=token, arg1=0 принять/1 повторить ввод/2 отменить; только повтор допускает
UTF-8 сообщение. Повтор/отмена освобождают прежнее состояние по явному ACK.

Action 23 FindFiles доступен и без открытого документа. Общий regexp preflight
проходит под compute gate до создания result set/обхода источников. Memory query
сохраняется до замены/закрытия документа; набор имеет независимый RAM допуск.
Find Next использует тот же LineScanner и глобальный raw cursor; автоматического
wrap нет. Нулевой hit на том же cursor повторно не выбирается. SetSelection (6)
также принимает проверенные локальные границы единиц UTF-8-проекции опубликованной
Browse страницы; native проверяет их через unitStart byte_display. BigFileView
не знает кодировку документа и считает каждый байт тройки UTF-16 отдельной единицей;
Go выдаёт только границы единиц документа, а позицию SELECT_POSITION внутри тройки
привязывает к началу единицы.

## Дополнение C ABI 1.6: виртуальные результаты

Commands 41 ResultsState, 42 ResultsPage, 43 ResultsClose — global, без editor
handle/document binding. State/Page передают owned LE bytes, Close использует
arg0=setID, arg1=storeGeneration без payload. Event 8 Results содержит
documentID=setID, revision=storeGeneration, windowGeneration=metadata sequence;
arg0: Page=1, Repeat=2, Close=3, Navigate=4; arg1 — ordinal с нуля для Page/Navigate.
Page requestID задаёт count 1..128; для остальных действий requestID=0.

State schema 1: header 64 bytes, uint16 schema, uint8 completeness (1..6),
uint8 actuality (1..2), uint32 UTF-8 title length; далее uint64 setID, generation,
rows, matches, sources, skips, sequence. Затем UTF-8 title без NUL.
Page schema 1: header 48 bytes, uint16 schema, 6 reserved zeros, uint64 setID,
generation, sequence, first; uint32 count и 4 reserved zeros. Каждая строка:
uint64 ordinal/sourceID/sourceLine/matches; uint32 previewBytes/sourceNameBytes/
highlightCount/flags (только bit0 Truncated). Далее source UTF-8, preview — байты
проекции строки ≤512 bytes, пары uint32 UTF-8 start/end. Preview усекается
по UnitBoundary(UTF-8) и может содержать недопустимые байты; имя источника и title
остаются строгим UTF-8. Числа/sequence и границы spans проверяются до изменения
cache; native строит текст preview через byte_display (мнемоники, блоки xHH)
и переводит spans в UTF-16 по его карте, не адреса исходного файла.

QAbstractTableModel показывает до 4096 ordinals и удерживает ≤1 МиБ preview cache.
Смена metadata не удаляет прежние immutable строки. Новый window публикуется после
готовой страницы. Число строк/совпадений набора не ограничивается этими размерами.
Source/store/page I/O выполняет Go background coordinator через Viewport worker.

## Дополнение IPC 1.3: план и дисковый обход

PlanMatch под compute gate возвращает SHA образца, число групп и допуск разбора/
программы. PlanMatch/MatchLine могут адресовать образец PatternReference
(handle/offset/length) в том же Bulk поколении; один transport frame не является
максимумом образца. Parent принимает captures только после terminal success.
OpenSearchDirectory/ReadDirectory создают readonly capability и выдают ≤64 имён
с исходными bytes (JSON base64) и типом. Private state commands ей недоступны.
ShrinkCache разрешает только уменьшение writable unsealed CacheObject; отдельный
I/O gate Shrink охватывает native Ftruncate. Durable/source/temp объекты запрещены.

## Владение и сообщения

Go владеет DocumentRoot, транзакциями и всей историей. Native Scintilla — Full
либо Windowed проекция; native undo отключён. QWidget/QString/STL и исключения
не пересекают C ABI. Фиксированные числа, непрозрачные handles, байтовые порции,
версии структур и функции освобождения образуют узкий предметный ABI.

Request: requestID, documentID, expectedRevision, windowGeneration, kind,
payload length/ref. Reply: те же ID, resultRevision и безопасный код.
WindowMap переводит native UTF-8 range в DocRange той же версии. Native offset
не объявляется глобальным смещением файла. Ошибка карты/версии отклоняет правку.
Позиция внутри тройки проекции недопустимой единицы UTF-16 в DocRange
не отображается (ErrInvalidEncoding): предложение с таким концом, в том числе
Backspace сразу после тройки, отклоняется через ResolveEdit с перепроецированием,
каретка возвращается к началу единицы. Удаление тройки целиком — обычная правка.

Группы функций: создать/закрыть приложение/вид; установить Full/Windowed проекцию;
передать порцию текста/карты/стилей; получить предложения ввода; подтвердить revision;
перестроить проекцию из root; прочитать/освободить принадлежащий ABI payload.
Нет функции «сохранить текущий native буфер как документ».

C ABI 1.1 сохраняет прежние структуры/номера и добавляет SetTabState (18),
GlobalActions (19) и события меню/закрытия вкладки. Status payload — 32-байтовый
LE header схемы 1 плюс UTF-8 title: uint16 version; flags dirty/readOnly/knownLine/
knownColumn/BOM; uint8 encoding/EOL/mode; reserved zeros; uint64 line/column;
ещё восемь reserved zeros. Неизвестная координата имеет known=false и value=0,
известная — значение от 1. Позиции не преобразуются в double/JSON.
Capabilities — битовая маска в Arg0; Arg1=0. Недопустимые enum/flags/UTF-8,
несогласованный режим, чужие documentID и устаревшие revision/generation отклоняются.
GlobalActions разрешает только New/Open; доступность действий задаёт Go-контроллер.

QMainWindow содержит вкладки, меню, toolbar и status. Native закрытие вкладки
только отправляет CloseTab с view/document/revision/generation: QWidget остаётся
до подтверждённого DisposeView после решения Go о dirty/сохранении. Остальные
вкладки и окно не закрываются. Текст и native undo не становятся новым владельцем
документа; Close приложения — отдельное глобальное событие.

Header порции ≤64 КиБ, binary порция ≤256 КиБ — транспортные размеры. Произвольное
число порций переносит любой доступный объём. Общего лимита вставки 256 МиБ нет;
большие данные готовятся на диске, держится только зарезервированная рабочая порция.
Длины/enum/диапазоны/переполнения проверяются до доступа к памяти.

## Потоки и события

Начальный Go-поток закрепляется до QApplication. QWidget/Scintilla и их destruction
доступны только этому потоку. Фоновые события доставляются queued, callback не ждёт
диска, работника или синхронного ответа GUI. Borrowed Go/Scintilla pointers не
сохраняются; данные копируются до возврата либо передаются owned payload handle.
Чтение owned payload не обращается к QWidget и имеет явное освобождение.

Native ввод получает seq/windowGeneration и предварительный кредит очереди.
SCN_MODIFIED копирует локальный диапазон/вставку и origin; внутри callback нет
новой мутации. Native предварительная правка не является Commit документа.
Go переводит range, валидирует и фиксирует новый root/history, подтверждает revision.
При отклонении проекция восстанавливается из прежнего root, dirty/history не меняются.
Потеря/разрыв seq блокируют ввод до сверки, а не теряются молча.

Программная загрузка/проекция имеет отдельную метку и не создаёт повторные правки.
Style/fold/visibility — не изменение текста. Ctrl+Z/redo перехвачены общим app;
Scintilla/QUndoStack не создают параллельную историю. IME и native автоматические
изменения группируются в логическую транзакцию и проверяются на текущем хосте;
различия платформ покрываются контрактными тестами без заявления о нативном запуске.

## Режимы и атомарные операции

Full используется, пока RSS процессов редактора, действующие резервы и
прогнозируемый расход проекции укладываются в предел памяти редактора
(`--memory`, по умолчанию 4 ГиБ) и в свободную память ОС. Затем перед Commit
переключается Windowed; исходный root/history
сохраняются, освобождается native буфер, загружается рабочий участок. Переход обратно
требует проверки памяти и гистерезиса. Фиксированного порога размера файла нет.
Логические cursor/selection/scroll сохраняются; Ctrl+A/Save/Find/Change/ISPF-range
действуют на весь документ и в Windowed.

Массовая операция вычисляет дисковый результат/новый root на revision R. До Commit
он невидим документу; по Cancel подготовка удаляется. Commit публикует root и одну
группу истории, а проекция обновляется ограниченными порциями. Undo выбирает прежний
root, а не откатывает миллион native действий. Если рендеринг/подсветка мешает,
уменьшается проекция/отключается цвет; логическая транзакция уже определена точно.
Ошибки projection не портят root. Сохранение сериализует весь root отдельно.

E0 проверяет примитивы root/истории/карт и native буферы. Полные приложения,
пользовательский Save/Change и SC-004 проверяются после реализации историй.

## Worker и ресурсы

uniedit-worker запускается без shell, из доверенной поставки, не линкуется с Qt.
stdout — протокол, stdin — запросы; имена/текст не попадают в логи. IPC major 1
и кадры с длинами/CRC проверяются до аллокаций. Работник не является OS sandbox;
запрет сети/XXE/внешних функций обеспечивается составом кода и испытаниями.

Hello/Accepted, Start, ReadViewport/Viewport, Progress, CommitBatch, Cancel,
Completed/Incomplete/Failed включают OperationID/root/source version. UI принимает
только действующие ID/ревизии. Сбой работника не теряет root/history/подтверждённые
результаты; чужая/устаревшая страница освобождается и не показывается.

Одна тяжёлая задача, до двух приоритетных экранных чтений и независимый процесс
состояния по разделу ниже; ограниченные очереди и обратное давление.
Размер рабочих порций/кэшей адаптируется. У индекса/подсветки
низкий приоритет, их можно приостановить/отменить. Нет обязательного индекса до
открытия/поиска и нового полного прохода для каждого кадра/порции результата.

30 с — настраиваемый бюджет одного непрерываемого regexp-вызова. Parent watchdog
не зависит от прогресса дочернего вызова. TimeLimit: 250 мс grace, затем Kill,
закрытие pipe и обязательный Wait; полный срок остановки ≤1 с. Подтверждённые строки
остаются, строка в работе повторяется с повышенным бюджетом по решению пользователя.
Обычный поиск по многим строкам не перезапускается каждые 30 с и не имеет общего
5-минутного cutoff. Для настоящего restart проверяются root/source и checkpoint.

Cancel/ошибка никогда не означают Completed. Обычный File.Read/Close/context не
объявляются универсально прерываемыми на любом томе. Для файловых шагов действует
следующий протокол; длительность всей полезной операции над большим файлом
не ограничивается искусственным сроком.

## Файловые вызовы и зависание

Файловый доступ изолирован в экземплярах того же uniedit-worker: роль тяжёлой
операции, до двух ролей экранного чтения и одна роль долговечного состояния.
Последняя обслуживает base/add/WAL/manifest независимо от Qt и тяжёлой задачи.
Роли не дублируют доменную логику: root/история/решение о Commit принадлежат
Go-контроллеру. Двух поставляемых бинарей достаточно; новые зависимости не вводятся.

Контроллер владеет процессами, очередями и дескрипторами IPC. Внутри каждого
процесса один владелец файлов, ≤16 файловых дескрипторов приложения, один вызов
одновременно и очередь ≤4 порций; ReadAt/Write получают ≤256 КиБ за вызов.
Каталог перечисляется ограниченными порциями. Контроллер учитывает память всех
четырёх процессов; уже зависший процесс продолжает занимать слот и бюджет.
Подсветка и индекс используют слот тяжёлой задачи, не создают отдельные пулы.

Каждый open/stat/перечисление/проверка прав/ReadAt/Write/Sync/Close и шаг
rename/link/ReplaceFile получает stepID, OperationID, стадию публикации и срок
2 с по умолчанию. До входа в системный вызов worker сообщает BeginIO; контроллер
разрешает шаг и запускает собственные часы, затем принимает EndIO с тем же ID.
Без разрешения файловый вызов запрещён. Начальная IPC-команда и ожидание BeginIO
также ограничены 2 с; таймеры проверяются каждые ≤50 мс. Поток обычных порций
не продлевает срок незавершённого шага. Бюджет regexp 30 с действует только
в вычислительной стадии. Настройки сроков записываются в конфигурацию/отчёт.

Cancel закрывает выдачу разрешений и принятие новых результатов для OperationID.
При отмене/просрочке: до 250 мс штатной остановки, затем Kill и закрытие IPC;
подтверждение выхода ожидается в пределах общего бюджета 1 с. Единственный
владелец Wait на процесс дожидается фактического выхода и освобождает слот;
GUI не блокируется в Wait, Close или обследовании диска. Поздний ответ/порция
старой операции отбрасывается, не публикуется в root/историю/результаты.

Если ОС не завершила вызов/процесс, состояние — IOStalled, не Cancelled.
Новые обращения к затронутому тому/поколению запрещены до фактического выхода
и обследования; очередь отклоняется с безопасной ошибкой, замещающие процессы
не запускаются. Пока существуют живые владельцы I/O, их файлы не очищаются
и не используются повторно. Повторов системного вызова автоматически нет:
частичный успех записи/публикации неоднозначен; чтение после вмешательства
пользователя требует проверки версии. Блокировка ресурса предотвращает каскад
отказов без дополнительного circuit breaker или фонового цикла повторов.

До разрешения публикации исходный пользовательский файл не меняется; temp
пишется отдельно. Если разрешение rename/link/ReplaceFile уже выдано, Cancel
не означает отсутствия изменения: неизвестный исход — RecoveryRequired,
после подтверждённой замены и неопределённого Sync — PublishedDurabilityUncertain.
Temp/backup/manifest удерживаются до обследования. Cancelled допустим только
после подтверждённой остановки без неустановленных эффектов.

Для base/add/WAL таймаут запрещает новый Commit/ввод, но не удаляет последнюю
durable-версию; Lagging на 4 с и ProtectionFailed до 5 с видны пользователю.
Завершение приложения тратит на drain не более 5 с после диалогов и явно
сообщает об оставшемся IOStalled/RecoveryRequired вместо успешной остановки.
При аварийном завершении владельцы процессов/файлов отражаются в диагностике;
освобождение зависшего внутри ядра процесса нельзя объявлять выполненным.

Профили записи: обычные локальные Btrfs/ext4 на Linux, NTFS на Windows,
APFS на macOS. Обязательные нативные проверки выполняются на Btrfs текущего хоста;
распознавание Btrfs и Unix save-адаптер проверены в T050; подключение к пользовательскому
Save остаётся в T055; durable save-journal T052 реализован и проверен.
Контракты остальных профилей проверяются локальными тестами с явными ограничениями. Неизвестные, сетевые, FUSE/cloud и специальные файлы не получают
гарантии безопасной записи; до подготовки предлагается локальный Save As.
Чтение остаётся изолированным и контролируемым по тому же протоколу.
Даже для локального диска Kill/SetDeadline не являются гарантией прерывания
неисправного драйвера. Отчёт отдельно различает bounded реакцию контроллера
и фактический выход процесса: зависший процесс/неподтверждённая отмена — FAIL,
блокирующий готовность профиля по конституции, а не обход её требований.

Обязательны проверки с управляемыми часами и зависаниями каждого типа вызова:
срок 2 с, Cancel ≤1 с при прерываемом вызове, IOStalled при непрерываемом,
позднее завершение, запрет повторов/замещающих процессов, лимит дескрипторов,
отказ WAL, Cancel до/во время/после разрешения публикации и восстановление.
Нативные испытания на текущем хосте подтверждают только его реальные исходы;
отдельные стенды других ОС не обязательны. Имитация зависания не доказывает
прерываемость произвольного драйвера.

Основания: [ограничения File.SetDeadline](https://pkg.go.dev/os#File.SetDeadline),
[ожидание Cmd.Wait](https://pkg.go.dev/os/exec#Cmd.Wait),
[отмена I/O Windows зависит от драйвера](https://learn.microsoft.com/en-us/windows/win32/fileio/canceling-pending-i-o-operations),
[блокирующая семантика fsync](https://man7.org/linux/man-pages/man2/fsync.2.html).

## Контрольные проверки

ABI/IPC version, malformed кадры, старые handles/maps, порционные вставки больше
одного кадра, seq gap, отказ до Commit, IME, Ctrl+A/Save/undo через края окна,
Full→Windowed→Full без потери истории, kill во время regexp и отказ цвета в трёх
режимах; отсутствие утечек и рабочих файлов, оставленных без владельца.

## Открытие локальных файлов, ABI 1.2

Структуры C ABI и прежние номера команд не меняются. Добавлены глобальные команды
20 OpenDialog, 21 Notice (owned UTF-8 payload), 22 OpenPathDone (arg0=token),
23 CancelOpen. Все прочие поля глобальной команды нулевые; только Notice принимает
payload. OpenDialog создаёт собственную ISPF-панель «Открыть файл» (FilePanel,
режим Open): только существующие локальные файлы, без автоматического разрешения
symlinks и значков каталогов. Панель non-blocking; её закрытие без выбора не создаёт
документ. Выбранный путь проверяется в панели до подтверждения выбора: недопустимый
путь (UNC, URI, `\\?\`) отклоняется сообщением в строке 2 панели, событие OpenPath
со status=UE_INVALID не создаётся.

Event 6 OpenPath содержит owned UTF-8 путь, arg0=Open, arg1=уникальный ненулевой
token; view/document/revision/generation/requestID нулевые. Go освобождает payload
при любом исходе декодирования. Native держит остаток текущего выбора и передаёт
не более одного пути до OpenPathDone: размер выбора не равен ёмкости очереди.
Неверный/stale token отклоняется; CancelOpen останавливает timer, закрывает диалог,
снимает ожидание и очищает только список имён. У этих команд нет файлового I/O.
Drop с URL другого scheme/UNC отвергается до передачи. URL-drop внутри native
текстового виджета считается запросом открытия и не вставляет имя в текст.

Go qt.Client имеет ≤4 pending ACK и уникальные request IDs. Known Busy до Submit
разрешает ограниченное ожидание кредита; принятый запрос не отправляется повторно.
Cancel после Submit сохраняет фактический ACK/view handle для cleanup. Ответ GUI
ожидается до 3 с; потерянный ACK остаётся pending и не трактуется как отсутствие
созданного объекта. Poll работает отдельно от единственного I/O владельца и
продолжается во время закрытия views/Wait workers.

RunDesktop обрабатывает CLI последовательно и принимает один native OpenPath.
Source открывается/инспектируется через Viewport worker, ResourceKey закрепляется
по наблюдаемому тому. Повторная FileIdentity активирует прежнюю вкладку и сохраняет
её модель; pending identity не создаёт второго буфера. После проверки версии до/после
чтения показывается ограниченный SourceRoot Browse экран. BOM UTF-8/UTF-16 учитывается;
FF FE 00 00 открывается как UTF-16 LE с BOM, 00 00 FE FF — как UTF-8 без BOM, прочие
файлы без BOM — как UTF-8. Недопустимые байты и единицы не дают отказа: экран
получает их проекцию (research.md R-04). Явная кодировка без требуемого BOM даёт ErrBOM.
ReadOnlyRequested переносится в модель открытия для последующих Edit actions.
До готовой автономной базы/WAL SourceRoot не выдаётся за защищённый Edit.
Подключение редактирования/Save и выбора Full/Windowed остаётся в T055/T056.

### State Save RPC

В T055 добавлен `RemoteDirectory.BeginSave` с SaveBinding и новым SaveObject.
SaveOpen проверяет State роль до разбора назначения, создаёт private manifest,
выполняет file/name barrier и выдаёт capability одной операции. Одновременно
существует одна Save capability на State worker; все её вызовы привязаны к
operation ID и worker generation. SaveCreate/Write/TempSync/TempClose,
SaveStage/Check/Arm/Publish/Verify/Sync/Close используют платформенный NativeSave.
Кадр Write ≤256 КиБ; весь root поступает последовательно без полного RAM image.

Completed payload каждого шага содержит `{Code, Publication, Written}`. При
ошибке Publish established publication сохраняется в этом DTO; обычный Failed
кадр потерял бы payload. Потеря самого ответа даёт Unknown либо Published только
по проверенному EndIO, никогда NotPublished по отсутствию ответа. Неизвестный
код/handle/размер отвергается. Close закрывает handles без удаления участников;
потерянный Close не повторяется, требуется Wait владельца.

Supervisor удерживает evidence permit/EndIO между RPC только одной
зарегистрированной Save capability с теми же operation ID/handle. Это необходимо,
чтобы Sync после ранее подтверждённого Rename мог подтвердить durability. Чужой
handle/operation не наследует evidence. Входной запрос/ответный DTO не могут
задать эти флаги; новый request сохраняет собственные сроки syscall. Другие
State операции между Save RPC не теряют привязку. SaveClose снимает её.

На текущем Btrfs-хосте проверены реальная замена/новый файл/conflict/no-clobber,
запрет Bulk/Viewport и полный frozen root через RPC с поздней dirty-правкой.
Это завершённый компонент T055; GUI action dispatcher/clipboard пока не подключены,
поэтому T055 остаётся открытой.

Открытие/ошибки отражаются в статусе; ошибка файла не закрывает остальные вкладки.
После обычного закрытия readonly/Browse views подтверждённо Dispose, все роли
worker Stop/Wait. Полный dirty close/drain и восстановление сеанса — T060.

## Обычные действия и диалоги, ABI 1.3

Размеры C-структур сохранены. Команды 24 Paste; 25/26/27/28 — транзакционный
clipboard Begin/Chunk/Commit/Abort; 29 CaptureView; 30 ScrollView;
31 EditDataDone; 32 SwapView; 33 NavigateLocal; 34 Dialog; 35 CancelDialog.
Clipboard принимает полную UTF-8 длину/token, затем точные offsets ограниченных
порций. До корректного Commit системный clipboard не меняется. Ошибка/Abort
оставляет прежнее значение. Допуск Go учитывает UTF-16 draft, возможное расширение
и временные копии. Если полного ресурса нет, предлагается потоковый UTF-8 экспорт;
успех экспорта не разрешает Cut удалить текст и не помечает документ сохранённым.
MeasureCopy проверяет диапазон потоковым UTF8Validator до Begin: недопустимый байт
проекции даёт ErrInvalidEncoding и сообщение, Copy/Cut не меняют clipboard и документ.
Внутреннее перетаскивание Scintilla с такими байтами отклоняется в Editor::dropEvent
(ignore и сигнал), потому что MIME-данные строятся через QString::fromUtf8.
Удаление диапазона с недопустимыми байтами — обычная правка.

CaptureView и Action возвращают owned 32-byte LE payload: anchor, caret, начало
видимой строки и горизонтальная прокрутка. ACK.arg0 либо Action.requestID содержит
selection serial пользователя. Программный clamp не увеличивает serial; Ctrl+A
хранится как глобальный DocRange даже при частично показанном выделении.
Все Windowed navigation actions переводятся в Go, чтобы сохранить логический
anchor через края окна. Native undo не включается.

Глобально допускается одна proposal. Для потокового Paste/IME после каждого Data
native ожидает EditDataDone с seq и полным принятым byte offset. Keyboard имеет
не более Begin/Data/End и не ждёт отдельного кредита Data. Go не теряет кадры:
отдельная очередь до четырёх edit-событий приоритетнее обычных действий. Принятые
bytes пишутся в add store до возврата кредита. Только общий Commit изменяет root.
После известного Commit ошибка переноса viewport не трактуется как отмена текста.

CreateEditor.arg1 может ссылаться на старый вид того же документа. Новый вид
скрыт до полной загрузки; SwapView атомарно заменяет widget в той же вкладке,
сохраняя title/активность. Старый handle становится недействительным. Во время
перехода native binding хранится отдельно от уже продвинувшегося DocumentSnapshot.
Проекция не является ещё одной историей или владельцем текста.

Dialog — неблокирующий запрос с requestID и исходным binding. Результат Event 7
Dialog повторяет binding/requestID, arg0=вид, arg1=выбор и optional owned UTF-8
payload. Виды: 1 Save As; 2 Save/Discard/Cancel; 3 внешний конфликт;
4 экспорт вместо clipboard; 5 кодировка; 6 номер строки; 7 буквальный Find;
8 буквальный Replace All; 9 подтверждение восстановления проверенного префикса.
Очередь Busy удерживает выбор, а не повторяет пользовательское действие.
WAL Sync принадлежит одному независимому Go coordinator и продолжается при
открытом диалоге. Клиент освобождает payload при ошибке/позднем ACK/неверном token.

IPC 1.1 требует поставки согласованного uniedit-worker: durable Save reply содержит
проверенную PublishedVersion. Она обновляет ожидаемые inode/hash следующего Save;
собственная замена файла не становится ложным внешним конфликтом. Смешение IPC
minor отклоняется до исполнения команд. Форматы WAL/root/session от этого не меняются.

### Выбор сеанса

ManifestObject ID=1, generation=1 содержит append-only registry UERS schema 1.
State открывает его без усечения и получает неблокирующую эксклюзивную OS-блокировку
(flock либо LockFileEx FAIL_IMMEDIATELY) до чтения/записи. Блокировка принадлежит
capability файла до Close/выхода worker; наличие имени не означает живого владельца.
Второй экземпляр не записывает общую область без блокировки.

Header и записи registry — по 64 bytes с версией/CRC; sequence монотонен. Запись
явно выбирает DocumentID, namespace поколения, ID immutable SessionObject и флаги
Closed/Discard/Active. Сначала Sync нового typed checkpoint и каталога имён,
затем append+Sync registry. mtime/наибольшее имя не выбирают авторитетную копию.
Неизвестная схема/CRC/короткая запись не переписываются автоматически.

Восстановление читает выбранный checkpoint и initial checkpoint поколения,
проверяет WAL/граф/hash raw stores и создаёт отдельные metadata/WAL в новом
namespace. Исходные служебные файлы остаются на диске. Неполный WAL-хвост требует
явного выбора проверенного префикса. Ошибка одного документа локализуется;
внешне изменённый пользовательский файл не перезаписывается при восстановлении.
Сохранённая версия остаётся ожидаемой версией Save, поэтому последующий конфликт
обрабатывается явно. Dirty root и единая undo/redo история восстанавливаются вместе.

## Подсветка, ABI 1.4 и IPC 1.2

Команды 36 StylePalette (13 записей RGB/атрибутов), 37 StyleRoles (ограниченные
byte IDs общих семантических ролей) и 38 StyleFolds (uint32 LE) привязаны к тем же
view/document/revision/windowGeneration. Native не вызывает Lexilla; style-only
не создаёт edit proposal и не включает undo. Одинаковая палитра/роли используются
Scintilla Full/Windowed и BigFileView. Browse paint строит текст фрагмента через
byte_display: корректный символ — как есть, управляющие символы — мнемониками,
недопустимый байт — блоком xHH, блоки — инвертированным фоном. Перевод байтов
проекции в UTF-16 с картой «байт → индекс UTF-16» линейный в пределах одного
ограниченного фрагмента, без вычисления QString каждого префикса.

TabState payload v2 сохраняет прежний 32-byte prefix и использует byte 6 для
устойчивого состояния цвета (нет/подготовка/готово/память/срок/лексер/кэш/worker).
Native принимает прежний v1 с нулевым byte 6. Причина выключения остаётся в статусе
вкладки после других действий. ABI query требует minor не ниже consumer headers.

Один Go coordinator владеет одним активным и одним последним pending снимком.
Root pin, readonly capabilities Viewport и файлы Bulk отделены от State/WAL.
Поздние порции отвергаются по binding. Ошибка памяти/I/O/лексера выключает цвет;
автоматического цикла повторов нет, явный повтор доступен в меню поиска.
Проверенные cache artifacts повторно используются по тому же полному LexKey
при смене проекции, без повторной сериализации root и запуска лексера.
Предыдущие собственные производные файлы удаляются только после подтверждённого
Close; неопределённый владелец удерживает pin до Pool.Wait/обследования.

IPC 1.2 добавляет RemoveCache (строго CacheObject, без Root/Base/Add/WAL) и
SyncCacheDirectory. Последний допускается только для directory capability,
создавшей собственные имена кэша; общий SyncDirectory по-прежнему доступен только
State. Readonly роль не получает ни удаления, ни барьера записи. Дисковый допуск
кэша учитывает худший объём source/styles/line offsets/states/folds и оставляет
запас recovery; отказ производной операции не усекaет текст документа.

## Бесшовное перелистывание — ABI 1.5

Команда 39 AppendFragments передаёт пакет Browse: повторяющиеся uint32 LE длины
кадра, затем существующий fragment payload (24-byte line/offset/flags + байты
UTF-8-проекции). Пакет ограничен UE_MAX_PAYLOAD_BYTES; offsets общие для всей
страницы. Framing проверяется до применения пакета, а незавершённый/ошибочный
draft не показывается. Текст порций не проверяется на корректность UTF-8:
недопустимые байты проекции принимаются Scintilla и BigFileView и показываются
блоками xHH; незавершённая последовательность в конце порции не препятствует Finish.

BeginPage/BeginProjection подготавливают отдельную ограниченную страницу/Document.
Прежние текст, роли, выделение и прокрутка остаются видимыми до успешного Finish.
Замена draft новым Begin и ошибки его framing не очищают видимое содержимое.
Пиковая оценка учитывает текущую резидентную и новую подготавливаемую проекции.

Команда 40 FinishProjectionState принимает 32-byte LE anchor/caret/viewport/xOffset.
Координаты относятся к подготовленной WindowMap, проверяются до смены Document.
Arg0=0/1 возвращает право ввода только после Go admission/проверки WAL; arg1=0.
Pointer Document, binding, позиции и допуск ввода меняются в одном GUI callback.
Прежний FinishProjection остаётся совместимым и не включает ввод автоматически.

Локальная навигация использует уже загруженную Document без повторных SetSelection,
Scroll и передачи строк. PageUp/PageDown за пределами окна сканируют соседние строки
одним ограниченным проходом, а не отдельным повторным чтением на каждую строку.

## Сопоставление строки, IPC 1.3

IPC 1.3 добавляет `regexpBudgetNanos` в header. Parent задаёт бюджет одного
непрерываемого вычисления; 0 использует policy (по умолчанию 30 с), отрицательное
значение отвергается. Supervisor использует исходный запрос parent, а не значение
из BeginCompute дочернего процесса. Бюджет не ограничивает длительность всего поиска.
Требуется пересобранная пара бинарей; strict codec отвергает другую minor-версию.

`MatchLine` выполняется только Bulk worker. Handle закрепляет UTF-8 файл;
`MatchLineArgs` содержит offset/length без EOL, SearchRequest и выданный parent
кредит MemoryBytes. До аллокации учитываются текст, программа, массивы всех
совпадений/captures и IPC буферы; отказ передаётся как NoMemory. Файловые чтения
порциями ≤256 КиБ используют обычный I/O gate. Компиляция и один
FindAllSubmatchIndex выполняются отдельными BeginCompute/EndCompute.

Draft CommitBatch содержит записи по 32 байта little endian: uint64 ordinal
совпадения с 0, uint64 ordinal группы с 0, int64 start, int64 end относительно
UTF-8 строки. Группа 0 — основной диапазон; -1/-1 означает неучаствовавшую группу.
Одна группа может продолжаться в следующем кадре; все кадры ≤256 КиБ.
Успешный терминальный ответ MatchLineSummary подтверждает число совпадений/групп.
До него кадры строки не входят в durable префикс ResultSet. При Cancel/TimeLimit/
сбое draft отбрасывается, предыдущие подтверждённые строки сохраняются.


### Фильтры: C ABI 1.12

- `FILTER_SWAP=52`: view_handle — полностью подготовленная отдельная проекция,
  arg0 — прежний handle. Удерживается один исходный widget/Document; root/history
  не меняются. Edit pending/loading и чужой документ отклоняются.
- `FILTER_RESTORE=53`: current handle и arg0 retained handle; возвращает исходный
  widget и удаляет только проекцию. После ResolveEdit допускает закрытый invalid
  draft; ввод удержанного редактора закрыт до полной проекции нового Go root.
- `LINE_LABELS=54`: bounded LE пары `(localUTF8Offset, sourceLine uint64)` по 16
  bytes, строго возрастающие offsets, ненулевые номера. Только Windowed, без
  изменения текста/Doc pointer/history. Native номера не становятся line IDs.
- Actions `ONLY=33`, `CONTEXT=34`, `EXCLUDE=35`, `RESET_FILTER=36` используют общий
  dispatcher. SearchDialog modes 3/4 передают literal ONLY/EXCLUDE через тот же
  admitted chunk protocol; fixed payload limit не ограничивает длину условия.
- Native seq относится к одному view. ID общей undo-группы выбирает Go
  `History.NextGroupID`, поэтому смена native handle не объединяет правки.

### Bridge 1.13–1.14: Command ===> и структурные действия

- 55 `COLUMNS`: display-only шкала, arg0 bool, arg1 unknown-origin bool; binding
  проверяется, Root/selection/history не меняются.
- 56 `COMMAND_TOGGLE`: arg0 0 toggle/1 show/2 hide, вне document binding.
- Event 10 `COMMAND`: request_id — opaque transfer token; arg0 — UTF-8 upper,
  arg1 — число QTextBlocks. Передаёт document/view/revision/window generation,
  текст в очередь не копируется, поле заморожено до terminal resolve.
- 57 `COMMAND_GRANT`: arg0 token, arg1 admitted credit; до grant owned QString
  не материализуется. 58 `COMMAND_READ`: arg0 token, arg1 UTF-16 cursor;
  ACK payload — UTF-8 ≤64 КиБ, arg0 next, arg1 done. Surrogate не разрывается.
- 59 `COMMAND_RESOLVE`: arg0 token, arg1 0 success/1 admitted error/2 abort,
  payload — безопасный статус. Success очищает input, error сохраняет input;
  history принимает только admitted исходы. Ни persistence, ни shell нет.
- 60 `COMMAND_CLEAR` (1.14): после drain очищает Qt input/undo/history/draft/token,
  скрывает bar, затем Go освобождает leases. Повторный сеанс не наследует запросы.
- Actions 37/38 validate/format JSON, 39/40 ключи/значения, 41/42 JSONL;
  43 fold block, 44 unfold/reset. Jobs работают с полным immutable root,
  формат готовится в add store до единственного Commit. JSON query modes 5/6
  используют общий admitted literal transfer, исключают regexp/shell.
- JSON ошибки: только исходные UTF-8 offset, Unicode line/column и фиксированный
  reason. JSONL номера физические с учётом пустых строк. Перед навигацией spans
  переводятся в raw DocRange той же revision, hidden результат раскрывается.
- Fold использует исходный диапазон внутренних строк контейнера и общий
  visibility store; это не edit delta. Текст/dirty/history сохраняются в Edit/Browse.

### Bridge 1.15: XML actions и общие структурные jobs

- Actions 45 validate XML, 46 conservative format, 47 text query, 48 attribute
  query, 49 fold element. Dialog modes 7/8 используют admitted literal-only input
  с явным учётом регистра. Один QAction ID переиспользуется в нескольких меню.
- JSON/XML используют общий serial root-job dispatcher и aggregate admission
  arena: каждый sublease допускается до allocation, high water реальных memory
  leases удерживается до конца parser/decoder. Нет syscall/RPC на каждый малый узел.
- XML проходит encoding/xml RawToken и отдельный namespace стек: URI/prefix/local
  раздельны, default namespace не применяется к unprefixed attrs, expanded attrs
  уникальны, lexical begin/end QName совпадают. DTD/directives/external entities
  отклоняются; decoder не получает внешнего resolver/Entity map.
- RawToken memory допускается до роста буфера. One-byte lookahead сохраняется,
  исходные CRLF/Unicode offsets учитываются отдельно от decoded CharData. Progress
  каждые 64 КиБ доступен и внутри большого токена; Cancel не начинает новое metadata
  I/O/навигацию после отмены. Close/RecoverReadOnly завершается до State drain.
- Formatter копирует CharData/CDATA/comments/PI/префиксы и quoted values, меняет
  только separators markup/whitespace вне корня. Mixed content и xml:space=preserve
  дают явный отказ без Commit; нет попытки угадать семантику новых отступов.
- Query text сопоставляет соседние CharData/CDATA потоковым KMP, attrs — decoded
  значения. Результат адресует исходный span логического текста/значения той же
  revision; новые имена/текст не попадают в diagnostics. Fold — исходные строки
  общей visibility mask, не delta root/history.

### Дополнение ABI 1.17 — UI profiles и P2 results

Команда 67 PROFILE принимает bounded schema 1 preferences: arg0=0 validate,
arg0=1 apply; никаких текстовых delta. Проверяются platform QAction conflicts
до изменения. Action 51 открывает общий Dialog kind 11, owned ответ JSON.
State UPR1 settings закрепляются Write/Sync до native apply; спорный хвост
не перезаписывается. PROFILE не привязан к root и не хранит запросы/текст.

Results actions 11 FILTER и 12 NEIGHBOURS используют прежние opaque set ID /
generation / sequence; 12 arg1 — ordinal строки. FILTER запускает admitted query
mode 9 и читает только readonly ResultStore. Новый самостоятельный cache сохраняет
исходные номера/ranges/versions/completeness, без source scanner. Команда 68
RESULT_CONTEXT принимает bounded plain preview с ID/generation строками uint64;
чужая/закрытая вкладка отклоняется. Соседи новой версии не смешиваются со старой.

### Дополнение ABI 1.18 — lazy structure и XPath

Actions 52/53 refresh JSON/XML tree, 54 cursor→node, 55 XPath. Commands 69
STRUCTURE_PAGE (schema 1 JSON, все uint64 строками; current parent + ≤128 children)
и 70 STRUCTURE_CLEAR не меняют document/history. Event 12 содержит численные
Doc/revision/cache generation/node/action/first; stale binding отвергается до I/O.
Qt держит только текущую страницу. Полные paths/names и source spans принадлежат
проверенному UST1 cache. UST1 закрепляет RootID/revision/size/SHA-256 + CRC,
node frames имеют CRC; Rebind проверяет immutable snapshot до навигации.

Search dialog mode 10 передаёт XPath expression и namespaces JSON через admitted
Pattern/Replacement transfer; запрос не ограничен размером transport кадра.
Bulk command XPath принимает Input/Query/Output capabilities, MemoryBytes и
BudgetNanos. Output — исключительно writable unsealed CacheObject; protected
root/history/WAL/export файлы отвергаются. Compile/parse/evaluate/batches используют
ComputeGate; disk writes происходят между permits, проверяют offset/short write,
Sync предшествует Summary. Выдача nodes — LE [UTF8 start,end,kind] по 24 bytes,
scalar — полный UTF-8. Нет общего cutoff nodes/bytes; вся выдача подтверждается
только terminal success, при failure draft не публикуется. Память удерживается
до Close/Wait, не до отправки Cancel. Внешних функций/resolvers нет.

XPath require 1.3.9 + локальная source поправка name tests в third_party/xpath,
SHA/лицензия/происхождение описаны в UNIEDIT-PATCH.md. Нет неявного default URI
или незаданных префиксов; namespace wildcards и name() проверены отдельно.
