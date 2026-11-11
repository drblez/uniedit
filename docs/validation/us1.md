# Проверки US1

Правила среды актуализированы 2026-11-08 по конституции 3.0.0: обязательные
проверки на текущем хосте, отдельные стенды Linux/Windows/macOS не требуются.
Даты и результаты ранее выполненных прогонов ниже сохранены.

Фаза основы T001–T039 завершена локально; target OS acceptance не заявлена.
В US1 задачи отмечаются по отдельности, полный SC-016 ожидает GUI/actions/Save.

## T052 — whole-root Save и durable save manifest

Завершены state machine и append-only журнал с root/history/catalogue binding,
стадиями и подтверждённым Armed до замены. Формат и правила обследования —
[save-journal-v1.md](../storage/save-journal-v1.md). SaveFrozenRoot удерживает pin
на весь Save; concurrent Close не вызывает recursive RWMutex deadlock. Поздняя
правка остаётся dirty, смена SourceID не очищает новую привязку даже при физически
успешной записи. Отказ Armed journal не публикует temp.

Unit проверяет потоковые пути >2 МиБ, все обрывы последней записи, footer/середину,
schema/chain/binding/участников, barrier/short write/Sync/reread, запрет retry.
Sink Commit выдаётся только после проверки всего record/footer. Реальный worker
пишет private SaveObject и выполняет directory barrier; реальный Unix backend
публикует весь frozen root на Btrfs. Три сценария сохранения/поздней правки/
concurrent Close/ошибки журнала/смены SourceID прошли с race.

После изменений: полный Go test/vet/Staticcheck/race — PASS. Полный integration
race: integration 7,471 с, Qt 32,589 с — PASS; integration vet/Staticcheck — PASS.
Windows platform cross-build/vet/Staticcheck — PASS, native Windows/macOS NOT_RUN.
Worker и GUI пересобраны, CLI help/version/ошибка аргумента/check-runtime 4/4 PASS
в изолированном offscreen-профиле. Native код после матрицы 70/70 не менялся.
GUI Save/Save As, action dispatcher и startup обследование остаются в T055/T060;
полная US1 и SC-016 ещё не приняты.

## T040/T043 — начальные регрессии и provenance

`integration/editor_actions_test.go` проверяет выбор всего дискового root из
4095 pieces, диапазон возле конца без обхода всего дерева (≤64 page reads),
ReadOnly и Sync failure до публикации prepared edit. Это часть T040: clipboard,
GUI Save и полный набор пользовательских действий ещё не подключены, T040 остаётся открытой.

`document.Provenance` заимствует существующий root, обходит упорядоченные raw
base/add ranges за O(log P+K), проверяет обе границы до callback. Полного массива
pieces/текста и второго дерева нет. При частичном диапазоне неизвестные UTF-8/EOL
aggregates не выдаются за ноль. 400 random ranges сравнены с малым byte oracle;
проверены пустой root, malformed end, отмена и отказ потребителя.
`source.ReadRootRunes` использует один store resolver lease и buffer 64 КиБ,
сверяет immutable descriptor ID/generation/size/kind/encoding, отдаёт strict
UTF-8-relative↔DocPosition spans без материализации строки. Тест включает base/add
UTF-16, CP866, смешанные CR/LF/CRLF через границу stores, разрез surrogate,
подмену store и отказ consumer. T043 остаётся в работе до завершения зависимой T040.

Дополнительный regression обнаружил отказ чтения UTF-16 add store от offset 0:
внутренний диапазон ошибочно проверялся как файл с BOM. NewPieceDecoder явно
отделяет piece от исходного файла; NewDecoder по-прежнему требует BOM для UTF-16.
Каждое состояние carry восстанавливается после однобайтового ввода. SourceVersion
sparse anchors не принимают piece checkpoint вместо file decoder state.
Document/source/view test/vet/Staticcheck/race — код 0.

## T041 — протокол отказов сохранения

`integration/save_protocol_test.go` использует fault adapter одной State capability
и настоящий `app.RunSave`, без автоматического удаления и retry. Проверяются
все шесть исходов storage.md, полная сериализация предоставленного image вне
native окна, порядок Write→Sync→Close→manifest→version check→backup/arm→publish→
verification→directory Sync→durable manifest. Источник и image остаются доступны.
Existing требует expected full hash; no-clobber конфликт не затирает внешнее
назначение. Ошибка callback Write фиксируется даже при игнорировании producer.

Инъекции: short write, ENOSPC/permissions/closed pipe, temp Sync/Close, каждый
manifest, внешняя версия, arm/backup, известный отказ до публикации, неизвестный
исход и ACL partial, verification/directory Sync, Cancel до/после публикации,
panic до/внутри публикации. После публикации исход никогда не превращается в
CancelledBeforePublish; неопределённые участники удерживаются для обследования.
Проверяется не более одного вызова Publish и сохранность backup, если replacement
мог состояться. Ошибки не выводят исходный PathError/текст panic.

Это модельный fault adapter, не native ReplaceFileW/Unix adapter acceptance.
Unix-реализация T050 проверена ниже; Windows T051 и durable save manifest T052
описаны в следующих разделах. Привязка pinned root к GUI остаётся в T055/T060.

## Проверки основы recovery до завершения T046/T047

Base preparation читает и пишет порциями ≤64 КиБ, строго декодирует вход,
считает UTF-8/EOL и сверяет две потоковые SHA-256 копии с metadata до/после.
BOM сохраняется в raw store, text piece начинается после него. Подготовка не
меняет Browse/Document; Protected Edit требует ещё durable WAL/manifest.
Новый пустой UTF-16 документ имеет пустой text root и единственный BOM в store.
Отмена, malformed encoding, изменение содержимого при прежних metadata и Sync
failure не дают готовый root; builder после отказа не может Seal/Append.

Реальный worker test (race) готовит base через Viewport/State RPC, удаляет source
и читает прежние raw bytes из автономной базы. Snapshot pin удерживает root/history
refs без чтения native buffer, повторно проверяет revision после Pin и освобождает
stale lease. Снимок остаётся прежним после новой правки и undo, Close идемпотентен.
Физические I/O refs остаются у owner до Wait; логический Release не удаляет files.

WAL schema/ядро описаны в `docs/storage/wal-v1.md`. Controlled clock проверяет
Committed/Durable sequence и PendingSince. Все byte cuts последней транзакции
сохраняют прежний Commit; malformed frame/схема не переписываются. Полный Commit
пишется после потоковых 1000 Store refs. Fuzz 455 362 executions — PASS.
Doc/history publication reservation не удерживает mutex во время I/O; ReadOnly и
конкурирующий history writer получают Busy до завершения. После известного Commit
поздние Cancel/Abort не откатывают root. Потеря ответа после полного физического
Commit оставляет текущий root прежним, включает ProtectionFailed, запрещает retry
и позволяет отдельное обследование/replay варианта, без записи user source.

Проверка модального QDialog >5 с и порогов защиты добавлена ниже.
Generation/catalogue recovery и compaction завершены в T046; результаты ниже.
Продуктовая привязка к запуску/закрытию приложения остаётся в задачах US1.

Дополнительные safety regressions: Save As атомарно меняет SourceID и savepoint,
поздний Save прежнего SourceID получает Stale и не очищает dirty новой привязки.
SafeSave hint требует известный LinkCount=1, читаемость/записываемость и поддержанный
локальный том; hardlink/неизвестное число links ведут к Save As. Unix/Windows
metadata считывают число ссылок, Unix Refresh обнаруживает добавленный hardlink.
Windows worker package повторно cross-compiled без CGO, это не запуск Windows.
Sparse anchor origin не может одновременно называть root и SourceVersion.
По указанию пользователя от 2026-11-08 обязательные проверки выполняются на этом
хосте; отдельные стенды других ОС не требуются. Нативные Windows/macOS запуски
остаются NOT_RUN, что не блокирует приёмку на текущем Linux-хосте.

Flusher использует один принадлежащий caller Go loop с периодом 1 с, без Qt timer
и без внутренних дополнительных горутин. ObserveProtection читает отдельный WAL
status: отставание — Lagging без ограничения ввода, ProtectionFailed — только
отказ записи; его не блокирует Sync.
Sync error/panic не продвигает DurableSequence и не вызывает retry; panic содержит
безопасный trace. В настоящий offscreen QDialog (≈5102,7 мс) durable point пришла
через ≈1006,7 мс, пока диалог был открыт. Go/Qt tests с race — PASS; timing под
race не является release performance. T048 завершена; привязка общего
State coordinator, action gate и native очереди/статуса — в T055/T060.

Session manifest framing: schema 1, 96-byte header, 512-byte pages, SHA-256
страниц/документа/сеанса. Поля передаются кусками ≤448 bytes с I/O buffer 64 КиБ;
размер opaque поля/сеанса не ограничен одним кадром. Совместимый minor и Extra
сохраняются; opaque поле >1 МиБ round-trip побайтно совпадает. Ошибка первого
элемента локализуется, второй остаётся доступным. Unknown major не переписывается,
все byte cuts хвоста сохраняют целый document prefix. Fuzz reader 6833 executions
за ≈11 с — PASS. T047 дополнена typed reader/rewrite и проверкой root/positions
(результаты ниже). Форматный Complete не означает готовность recovery объектов,
открытие пользовательских путей или публикацию выбора активного поколения.

Readonly recovery PageStore читает целые страницы при неполном хвосте, отражает
TailBytes, отклоняет Write/Sync и не меняет исходный файл. History.WalkRoots
потоково перечисляет base/current/все active undo/redo, с проверкой последовательности
и монотонных refs; полный RAM перечень не создаётся. Graph copier/publisher
компакции всё ещё не реализованы; решение о сохранении RootID описано отдельно.

Контрольная точка проверок: T041 и T042 отмечены как добавленные и пройденные
наборы контрактных/компонентных тестов. Это не закрывает реализацию US1 или P1
acceptance. Последний полный Go test/vet/Staticcheck/race — код 0; integration
с real worker и race — код 0; Go/Qt integration с race — код 0; Python 24/24.
Полная P1 приёмка на текущем Linux-хосте ещё не выполнена; Windows/macOS
нативно не запускались и отдельными обязательными профилями не являются.

SessionStateField теперь имеет фиксированный бинарный DTO 512 bytes: document/
root/history/savepoint, recovery generation/WAL/durable seq, source version,
логические cursor/selection/viewport и buffer mode. Source paths и opaque поля
остаются отдельными streaming fields. Проверяются one-of source/disk root,
revision/root согласованность View, dirty/savepoint, BOM/encoding/EOL и reserved
bits. Эта metadata не создаёт второй текстовый root. Typed state round-trip
прошёл; source path materialization/admission и generation publisher ещё в работе.

## Продолжение реализации 2026-11-08: T040, T043–T045, T048–T049

Задачи отмечены сразу после проверки соответствующих компонентов. T040 дополнена
контрактом copy/cut/paste, Ctrl+A/Save всего root, undo/redo и Full/Windowed:
`go test -tags integration ./integration -run '^TestEditor' -count=1` — код 0.
Это контракт общей модели; реальный clipboard/клавиши/GUI Save остаются в T061.

T043: воспроизведён и исправлен приём пустой позиции внутри UTF-8/UTF-16 символа.
Provenance.CheckRange проверяет обе координаты до потребления текста;
MapRootUTF8Range переводит относительные UTF-8 offsets потоково без полного индекса
и таблицы на весь документ. Проверены все семь кодировок, base/add, mixed EOL,
суррогаты, stale, отмена и диапазон за концом. `go test ./internal/document
./internal/source -count=1` — код 0, включая сериализацию T049 с BOM/EOL.

T044: проверки автономной базы/отмены/ошибок и root snapshot выполнены повторно
через реальные worker-процессы; после удаления источника защищённый текст доступен.
T045: WAL/Journal Commit, undo/redo и неопределённый исход проверены интеграционно;
DurableSeq продвигается только после Sync. Целевые Go-наборы — код 0.

T048: controlled-clock пороги и ошибки flusher — код 0. Интеграция с настоящим
Qt offscreen modal dialog выполнена повторно: `go test -tags integration
./integration/qt -run 'Test.*Modal' -count=1` — код 0, диалог открыт более 5 секунд.
Все запуски — на текущем хосте. Полная реализация US1/приёмка P1 не завершена;
GUI/Save интеграция остаётся открытой. Результаты T046/T047 приведены ниже.

## T050 — Unix save-адаптер на текущем Btrfs-хосте

T050 отмечена после проверки. OpenUnixSave реализует SaveBackend с разрешением
на каждый syscall, capability родительского каталога, ограниченными 64-КиБ
чтениями/записями, кооперативным flock, сверкой identity/metadata/full hash.
Temp создаётся O_EXCL/NOFOLLOW рядом с назначением; Sync/Close проверяются.
Unix rename существующего и link+unlink нового файла не имеют truncate/fallback.
Backup — отдельная проверенная и синхронизированная копия, не hardlink: прежний
внешний fd не может изменить её после замены. Итог проверяется повторным чтением,
Sync каталога и durable записью стадии через обязательный SaveRecorder.
Durable recorder завершён в T052; пользовательское подключение остаётся в T055.

Сохраняются поддержанные mode/uid/gid. Hardlink, symlink, set-id, чужой owner,
неизвестный том и расширенные ACL/xattrs отклоняются до публикации с Save As;
неподдержанную metadata адаптер не удаляет молча. Ошибка/неопределённый исход
не удаляет temp/backup/evidence. Close закрывает владельцев без удаления файлов.

Проверки на локальной Btrfs (fixtures в build/, не tmpfs /tmp):

```sh
. build/env.sh
UNIEDIT_TEST_LOCAL_DIR="$PWD/build" go test -tags integration ./integration -run 'Test(UnixSave|LinuxSave)' -count=1
UNIEDIT_TEST_LOCAL_DIR="$PWD/build" go test -race -tags integration ./integration -run 'Test(UnixSave|LinuxSave|Compaction|Editor)' -count=1
```

Код 0. Проверены существующий/новый Unicode-путь, права 0640/0600, no-clobber,
конфликт версии/прав, Sync temp/каталога, отказ/потеря ответа rename, отказ journal
перед публикацией, symlink/hardlink/xattrs и независимость backup от старого writer.
Дополнительно проверено отклонение tmpfs до создания temp. Linux mountinfo-тесты
проверяют device ID, границы компонентов, вложенные mount и escaped paths.

Go-часть Unix save-адаптера успешно скомпилирована для Darwin/arm64 без CGO;
полный platform package требует существующий cgo memory_darwin.go и macOS SDK.
Windows worker package скомпилирован с CGO=0. Это не нативные запуски других ОС
и не полная кросс-сборка GUI; обязательный стенд — текущий Linux-хост.

## T053 — оболочка и вкладки Qt

T053 отмечена после normal/ASan+LSan/UBSan и реального Go/Qt прогона. MainWindow
содержит меню, toolbar, вкладки и status кодировки/BOM/EOL/позиции/режима/dirty.
Доступность действий задаётся Go capabilities; не подключённые операции не
показываются как готовые. Native undo остаётся отключён. Полный Scintilla показывает
номера и текущую строку; width номера вычисляется из счётчика строк без прохода
по тексту. В Windowed локальные номера не выдаются за глобальные; глобальные
строковые метки/навигация подключаются последующими задачами.

CloseTab отправляет view/document/revision/generation и сохраняет QWidget до
подтверждённого DisposeView. Подтверждение удаляет только выбранную вкладку;
остальные и оболочка остаются. Закрытие приложения — отдельное глобальное событие.
Контроллер удерживает тот же native handle при встраивании редактора во вкладку.

C ABI 1.1 добавляет SetTabState/GlobalActions без изменения прежних структур.
Status header схемы 1 — 32 bytes и UTF-8 title; line/column uint64, unknown явен.
Проверены семь кодировок через Go/C ABI, координата >2^63, readonly actions,
устаревшая revision, invalid encoding/UTF-8/flags/reserved/mode и capabilities.
Названия вкладок экранируют mnemonic &, tooltip — HTML; путь не исполняется.

Native общая регрессия: **63 passed, 0 failed, 0 skipped** в normal,
ASan+LSan и UBSan. Go/Qt integration с race — код 0, 46,397 с при одновременной
сборке sanitizer-наборов; это функциональный прогон, не измерение SC.
Первый прогон обнаружил устаревший test driver: редактор искался только среди
окон верхнего уровня. Драйвер теперь находит виджет внутри вкладки; повторный
полный Qt integration с 64-МиБ root/Full→Windowed→Full/undo/redo и modal WAL прошёл.
Системный ввод/IME/GPU и полный пользовательский редактор этим не подтверждаются.

T046: RecoverRootHistory проверяет автономные stores, граф метаданных и только
полный префикс WAL, пишет отдельный draft и не меняет исходники. Persistent AVL
catalogue (StoreID, generation) заменяет полный RAM список stores. Compaction
сохраняет PageRef/RootID, checkpoint manifest и новый WAL; Generations защищает
физические pins, stale переключение, uncertain публикацию и Wait перед GC.
Набор TestGenerations/RecoverRootHistory/RecoveryGraph/RecoveryMetadataClone/
Compaction/StoreCatalogue прошёл go test -race на текущем хосте.

T047: ReadSession/RewriteSession сохраняют совместимые minor/Extra/unknown fields
через дисковый spool, проверяют state/preferences/root/history/Unicode positions
перед Commit. Ошибка элемента локализована, unknown major не вызывает запись.
Проверены 2049 документов, поля по 2 МиБ, Sync/short write/порча scratch/output,
Cancel, resource refusal и реальные raw stores. Unit/race и интеграционный тест
SessionRoot — PASS. Формат и границы описаны в docs/storage/session-v1.md.

T054 завершена следующим приращением, описанным ниже; её исходные unit/worker
проверки индекса FileIdentity и ParseArguments сохранены.

Итог проверки этого приращения на текущем Linux-хосте: go test ./..., go vet
./..., go tool staticcheck ./..., go test -race ./..., integration vet/staticcheck
— PASS после последних изменений. Полный integration race с worker/fixtures/Qt —
PASS; новые OpenDocuments и progress/recovery/session проверки дополнительно
пройдены с race. FuzzManifestReader: 48 472 прогона за ≈6 с, PASS.
GUI пересобрана с -a для актуального native static archive; --check-runtime с
изолированным offscreen окружением — код 0. Native: 63/0/0 в каждом из обычного,
ASan/LSan и UBSan наборов (passed/failed/skipped); native код после этого не менялся.
На этой контрольной точке было 51/147; последующее завершение T054/T051/T052
описано отдельно. Полная приёмка US1 не завершена.

## T054 — локальное открытие и CLI

Начальные Qt Test воспроизвели отсутствие drag/drop и OpenDialog command: 3 passed,
2 failed (компиляция успешна). Реализованы QFileDialog, приём локальных URL на shell
и внутри текстового viewport, token/backpressure для любого конечного выбора,
CancelOpen без позднего продолжения. URL другого scheme отвергаются. Go Client
ограничивает pending ACK, сохраняет handle при Cancel после принятого Submit.

CLI использует ParseArguments: --help/--version дают 0 без GUI, неверный синтаксис 2;
GUI ошибки проходят в код 1, обычный runtime/shutdown — 0. --read-only/-- и literal
имена передаются в общий обработчик. RunDesktop инспектирует через настоящий worker,
показывает ограниченный SourceRoot Browse, сохраняет readonly preference и активирует
ту же FileIdentity вместо повторной вкладки. Редактирование ещё не подключено (T055),
поэтому эта проверка не является приёмкой всего US1.

Go integration с настоящим Qt/worker: CLI Unicode-файл → alias activation → два
независимых отказа (malformed encoding/нет файла) → пустой файл → drag/drop → закрыть
одну вкладку, сохранив остальные → Dispose всех views и Stop/Wait workers. PASS,
включая race. Отдельно UTF-8/UTF-16 LE/BE BOM, mixed EOL, CR/LF через fragment/page
boundary, sparse файл 1 ГиБ при bounded первом экране и внешняя смена версии — PASS.
Общие Go test/vet/Staticcheck/race и integration race пройдены на текущем хосте;
нативный обычный набор — 70 passed, 0 failed, 0 skipped. ASan/LSan и UBSan также прошли по 70 тестов без ошибок/пропусков.
GUI пересобрана с -a; CLI smoke реального бинаря: help/version/runtime 0,
unknown option 2. T054 отмечена [X] после этих результатов; всего 52/147.

## T051 — Windows adapter и проверки на текущем хосте

Добавлен WindowsSaveBackend с private transaction directory/participants,
сохранением поддержанных DACL/metadata, самостоятельным snapshot backup и отдельным
ReplaceFileW backup. Реализованы no-replace MoveFileEx нового файла, повторная
проверка candidate/original, проверка published identity/hash/metadata, flush и
one-shot публикация без удаления участников/слепого retry. Unsupported metadata
отклоняются до публикации. Подробности и API источники: docs/storage/windows-save.md.

Host unit/race проверяет 1175/1176/1177/ACL-denied/lost reply и stream metadata parser;
Windows cross-build (включая native tests), vet и Staticcheck — PASS. Общие Linux
Go test/vet/Staticcheck/race и регрессия UnixSave на реальном Btrfs — PASS.
Нативные Windows tests **NOT_RUN** согласно принятому профилю текущего хоста.
T051 отмечена по этим проверкам; это не утверждение о нативной NTFS приёмке.

## Компонент T055 — State Save RPC (задача открыта)

NativeSave и durable SaveJournal связаны внутри изолированного State worker.
RemoteSave передаёт ограниченные raw chunks и стадии, сохраняет publication
evidence при ошибке Publish и не удаляет участников при Close. Bulk/Viewport
отклоняют Save до разбора пути. Supervisor переносит permit/EndIO evidence
между RPC только для той же capability/operation, сохраняя отдельные сроки I/O.

Реальные Btrfs integration/race проверяют существующий/новый файл, конфликт
версии, no-clobber и запрет других ролей. Дополнен тест настоящего frozen root
через RPC: полный Save при поздней правке, durable manifest и сохранённый dirty.
Регрессия supervisor проверяет evidence после промежуточного другого State RPC
и отказ чужому operation ID/handle. New Save As без новой SourceID отклоняется
до CreateTemp, тот же backend после отказа остаётся пригоден для обычного Save.

T055 не отмечена: action dispatcher/clipboard/GUI Edit и Save ещё предстоит
подключить. Компонент RPC сам по себе не завершает пользовательскую приёмку.

Финальная проверка компонента: Go test/vet/Staticcheck/race — PASS; integration
race 6,768 с / Qt 32,107 с — PASS, после проверки привязки Save As целевой Save
integration/race повторён — PASS (2,550 с). Integration vet/Staticcheck — PASS.
Windows platform/worker cross-build и platform/session/worker vet/Staticcheck —
PASS, нативный Windows/macOS запуск — NOT_RUN. GUI/worker пересобраны,
CLI smoke 4/4 и git diff --check — PASS. Native код после матрицы 70/70
normal/ASan+LSan/UBSan не изменялся. Tasks: 54/147, T055 открыта.
