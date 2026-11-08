# WAL schema 1: реализованное ядро

Все числа little-endian. WAL принадлежит одному State owner. В тестах протокола
используется малый byte oracle; продуктовый I/O проходит через permit на каждый
файловый call. Фиксированного предела размера WAL/транзакции/числа stores нет.

Header 128 байт: `UEWL`, major/minor uint16 (1/0), DocumentID, generation,
initial sequence/revision uint64, root ref и history ref (каждый uint64 ID +
SHA-256 32 байта), CRC32C первых 120 байт, четыре зарезервированных нуля.
Пользовательских путей и текста в header нет. Raw base hash хранится в sealed
store descriptor; manifest/catalogue связывают эти descriptor refs с поколением.

Frame header 32 байта: `UEWF`, major/minor uint16, kind uint8, три нуля,
body length uint32, sequence uint64, CRC32C uint32, четыре нуля. CRC покрывает
header без поля CRC и всю body. Сначала проверяется общий предел кадра ≤1 МиБ,
затем точная длина DTO до аллокации. Writer использует calls ≤256 КиБ.

| Kind | Body | Смысл |
|---|---:|---|
| Begin = 1 | 144 | Revision/group/history cursor uint64 и три refs: before root, after root, after history |
| Store = 2 | 64 | Store ID/generation, kind Base/Add, reserved zeros, sealed descriptor ref |
| Commit = 3 | 40 | Число Store frames uint64 и SHA-256 всех Begin/Store frames этой транзакции |

Store frames передаются и потребляются потоком, без полного RAM перечня.
Sequence увеличивается на один, revision монотонна; before root совпадает с
предыдущим after root. Полный baseline/base и реальные descriptor hashes
проверяются дополнительно при сборке recovery catalogue: один WAL не доказывает
готовность восстановления. CRC не является аутентификацией.

`WAL.Append` подтверждает полный Commit и продвигает CommittedSequence.
DurableSequence меняется только после успешного `Sync`. Snapshot статуса имеет
отдельный mutex; файловые вызовы его не удерживают. Любой short write/ошибка
записи/Sync либо panic writer запрещают последующий append в то же поколение.
При попытке записи Commit до получения подтверждения выставляется
CommitUncertain; ошибка/потеря ответа оставляет этот признак для обследования.
Результат не выдаётся за безопасную отмену и не повторяется автоматически.

`document.CommitWithJournal` сначала резервирует публикацию metadata документа
и общей history, затем готовит disk draft и вызывает journal без удержания их
mutex. Конкурирующие text/history/mode mutations получают Busy. После успешного
RecordCommit выполняется короткая публикация root/history даже при поздней
отмене. До этой точки ошибка оставляет прежние root/history/dirty. Неизвестный
исход либо panic journal включает ProtectionFailed и запрещает новые публикации;
поздний ответ Protected не снимает этот запрет. Save старого pinned snapshot
по-прежнему относится к его версии, последующие правки остаются dirty.

Replay разрешён после подтверждённого Wait прежнего writer. Begin/Store формируют
отдельный draft sink; только проверенный Commit разрешает его публикацию.
Оборванный хвост пропускается с явным ErrWALTruncated. Повреждение середины/seq gap
останавливает чтение на первом дефекте, без поиска следующего похожего magic.
Неизвестная схема не переписывается. Ошибка sink Commit помечается как
CommitUncertain; спорные участники не удаляются. Сам Replay не выполняет Write,
truncate, удаления или записи пользовательского файла.

Завершённые проверки: все byte cuts последней транзакции после 1000 Store frames,
corrupt middle/oversized length/unknown schema, Sync failure, short write и panic,
root/undo/redo binding, потеря ответа после физически полного Commit, поздний Cancel.
Fuzz parser: 455 362 executions за ≈10,6 с, PASS. T046 добавляет проверку raw
catalogue, графа, отдельный recovery draft, поколения и compaction; T047 — typed
session reader/rewrite (docs/storage/session-v1.md). Подключение к пользовательскому
контроллеру/статусу и запуску/закрытию приложения остаётся в T055/T060. Flusher и
binding WAL/history проверены в T045/T048; весь US1 этим документом не объявляется
готовым.
