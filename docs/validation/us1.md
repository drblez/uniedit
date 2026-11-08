# Проверки US1

Правила среды актуализированы 2026-11-08 по конституции 3.0.0: обязательные
проверки на текущем хосте, отдельные стенды Linux/Windows/macOS не требуются.
Даты и результаты ранее выполненных прогонов ниже сохранены.

Фаза основы T001–T039 завершена локально; target OS acceptance не заявлена.
В US1 задачи отмечаются по отдельности, полный SC-016 ожидает GUI/actions/Save.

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
Файловые реализации T050/T051, durable manifest и привязка pinned root к GUI
ожидают своих задач. T052 пока содержит ядро state machine и остаётся открытой.

## T042/T044–T046 — ядро recovery в работе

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

Проверка модального QDialog >5 с и порогов защиты добавлена ниже. Полная
generation/catalogue recovery остаётся в реализации. T044–T046 пока не закрываются: продуктовая привязка
owner pins, durable manifest, replay verification и compaction ещё не завершены.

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
status: 4 с — backpressure, 5 с — ProtectionFailed; его не блокирует Sync.
Sync error/panic не продвигает DurableSequence и не вызывает retry; panic содержит
безопасный trace. В настоящий offscreen QDialog (≈5102,7 мс) durable point пришла
через ≈1006,7 мс, пока диалог был открыт. Go/Qt tests с race — PASS; timing под
race не является release performance. T048 остаётся открытой до привязки общего
State coordinator, action gate и native очереди/статуса в приложении.

Session manifest framing: schema 1, 96-byte header, 512-byte pages, SHA-256
страниц/документа/сеанса. Поля передаются кусками ≤448 bytes с I/O buffer 64 КиБ;
размер opaque поля/сеанса не ограничен одним кадром. Совместимый minor и Extra
сохраняются; opaque поле >1 МиБ round-trip побайтно совпадает. Ошибка первого
элемента локализуется, второй остаётся доступным. Unknown major не переписывается,
все byte cuts хвоста сохраняют целый document prefix. Fuzz reader 6833 executions
за ≈11 с — PASS. T047 пока содержит framing: typed root/history/position/preferences
binding, resource checks при открытии source paths и atomic generation publication
ещё не завершены. Форматный Complete не означает готовность всех recovery объектов.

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
