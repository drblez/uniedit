# Сохранение адресов при компакции

Текущие RootID совпадают с ID root page; DocPosition содержит RootID и ordinal
piece. Уплотнение с перенумерацией pages изменило бы адреса active undo/redo,
cursor/selection и frozen snapshots. Для T046 выбран перенос неизменённых pages
на прежние смещения в новое поколение, с разреженными промежутками. Append
продолжает прежний high-water page ID; освобождённые ID повторно не выдаются.
Root refs и SHA-256 сохранённых pages остаются прежними.

Обход reachable graph должен использовать дисковые очередь и таблицу посещённых
ID с checksum, а не полный RAM set. Повторный ID с другим checksum — повреждение.
Каждый ref проверяется до чтения, дерево/история проходят проверку типов и CRC/
hash; чтение/запись рабочими порциями. Неполный хвост старого page file читается
через OpenRecoveryPageStore: видны только полные страницы, tail отражён в Stats,
никакой truncate или append в старый файл не допускается.

В roots обхода входят текущие heads, все active undo/redo, savepoint references,
незавершённые операции и snapshot pins. Base/add files удерживаются целиком,
пока на них ссылается любой retained root. History.Previous в схеме 1 — сильная ссылка: прежние heads и их roots
сохраняются. Ослабление требует новой схемы/миграции, не неявного решения сборщика.

Новое поколение сначала копируется и проверяется. Для проверки недостаточно
успеха Write/Sync: повторно читаются metadata refs и descriptor hashes, сохраняются
все необходимые raw stores. Перед публикацией сверяется revision реестра heads;
изменение во время копии даёт Stale и оставляет старое поколение действующим.
Публикация manifest выполняется только с согласованными heads и подтверждённой
долговечностью, без ожидания I/O под Document mutex.

Активные snapshot/I/O leases удерживают старое физическое поколение после смены
manifest. Удаление допускается после подтверждённого Wait всех затронутых owners
и отсутствия pins/quarantine. Неизвестный исход публикации требует обследования
обоих поколений; выбор по mtime и автоматический retry запрещены.

Реализован document.PageStore.CompactPages: readonly источник, отдельные пустые
sparse destination/marks, обратный проход по DAG и дисковые marks 48 байт/ID.
Память O(1), время O(high-water pages + reachable edges); ID не перенумеровываются,
append продолжает high-water. Для каждого piece проверяется protected descriptor
и удерживается его store; resolver отвечает за полный hash и физические leases.
После Sync новый metadata-файл перечитывается с пустым cache.

Интеграционные тесты на реальных временных файлах сохраняют все undo/redo roots,
отдельный pinned root и прежние адреса, отбрасывают orphan pages. Проверены отмена,
ошибка Sync, повторный ID с другим kind/SHA и порча destination перед повторным
чтением. Источник не изменяется; тесты, включая race, проходят.

Реализован session.Generations: BeginMutation/Complete исключает переключение
между WAL Commit и публикацией heads; PrepareCompaction удерживает pin физического
PageStore. Проверяются raw SHA, каталоги stores и retained heads, затем пишутся и
перечитываются metadata, новый WAL Base и checkpoint manifest UEGM (256 байт,
schema 1, SHA-256). Callback Activate публикует выбор session поколения вне mutex.
Только ActivatedDurably переключает active; потерянный ответ или panic оставляет
оба поколения quarantined. Подтверждённый отказ сохраняет draft для обследования.

RootSnapshot содержит физическую привязку Storage: одинаковые PageRef после
компакции не позволяют ошибочно pin нового файла при чтении старого. После смены
actor загружает Root/History из PreparedGeneration.Pages и использует новый WAL.
Collect допускается только для retired metadata/WAL/manifest после последнего pin
и успешного Wait владельца; raw stores этим методом не удаляются. Ошибка удаления
или panic запрещает автоматический повтор и сохраняет безопасный стек диагностики.

Тесты recovery/compaction/generations на текущем хосте, включая race: PASS.
Проверены полный и повреждённый WAL, новый root со старой/новой физической
привязкой, undo/redo после компакции, stale/busy, Sync/Cancel, неизвестный исход,
ошибки Wait/GC. Публикация глобального session manifest относится к T047;
подключение actor/UI и пользовательский сценарий остаются задачами US1.
