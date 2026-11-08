# Журнал операции сохранения, схема 1

`internal/app/save.go` выполняет единственный проход
Prepared → VersionChecked → Published → Durable. Перед публикацией отдельно
фиксируется VersionChecked с Armed=true. Успех означает проверку содержимого,
платформенный Sync и подтверждённую durable запись журнала. После возможной
публикации Cancel не возвращает CancelledBeforePublish. Неустановленный исход
требует обследования; повтор Publish или удаление участников здесь отсутствуют.

`SaveFrozenRoot` удерживает RootSnapshot.Use до окончания всех стадий. Сериализация
обходит весь закреплённый root ограниченными порциями, без повторного захвата
snapshot lock. Одновременный Close ждёт завершения Save. Сохранённой отмечается
именно сериализованная ревизия; поздние правки остаются dirty. Поздняя смена
SourceID возвращает Stale при ModelUpdated=false, сохраняя физический исход Saved.
Snapshot не закрывается этой функцией: при неопределённости его сохраняет владелец.
Новое назначение требует новой ненулевой SourceID; повтор старой SourceID
отклоняется до CreateTemp, чтобы Save As не очищал dirty старого источника.

## Формат

Файл создаётся State worker как private `SaveObject`, без открытия существующего
для дописывания. До использования требуются Sync пустого файла и Sync имени
через `RemoteDirectory.Sync`. Отказ barrier запрещает публикацию. RPC
SyncDirectory разрешена только StateWriter, не ReadOnly/Viewport/Bulk.

Каждая запись начинается с UESR envelope, 96 bytes, little-endian:

| Смещение | Размер | Значение |
|---|---:|---|
| 0 | 4 | UESR |
| 4 | 2 | major=1 |
| 6 | 2 | compatible minor=0 |
| 8 | 8 | operationID |
| 16 | 8 | sequence, начиная с 1 |
| 24 | 8 | длина тела |
| 32 | 32 | SHA-256 полного UESM предыдущей записи, нули у первой |
| 64 | 32 | SHA-256 первых 64 bytes envelope |

Тело — существующий UESM codec с generation=sequence, Extra=`SAVE\x01`,
одним document ID=operationID. SHA страниц, документа и footer проверяются тем
же reader; второй codec не вводится. Поля:

| Tag | Содержание |
|---:|---|
| 1 | SaveBinding: DocumentSnapshot, root/history/catalogue refs, recovery generation, NewSourceID, SaveOptions |
| 2 | SaveEvidence без пяти строк путей: stage, Armed, IDs, размер/SHA temp, metadata SHA, Options |
| 3–7 | Destination, Temp, Backup, PhysicalDirectory, ReplacementBackup |

Фиксированные JSON struct полей 1/2 ограничены 8192 bytes по схеме; неизвестные
поля этих struct отклоняются. Пути — отдельные UTF-8 fields с chunks ≤448 bytes;
NUL и ошибочный UTF-8 отклоняются. Ограничения длины пользовательского пути или
документа из размера metadata не следуют. Windows требует все пять путей,
идентичность private transaction directory и metadata SHA. Unix использует первые
три пути. Armed существующего файла требует идентичность независимого backup.

Binding, пути и temp identity/size/SHA неизменны во всей операции. Metadata SHA
может измениться только Prepared→VersionChecked, когда снимаются права оригинала;
backup identity назначается при переходе в Armed. Запись проверяет ожидаемый
offset, выполняет Sync и повторное чтение с сопоставлением seal и полей. Ошибка
после начала записи отравляет writer: слепого retry нет.

## Чтение и обследование

`ReadSaveJournal` возвращает проверенный префикс и останавливается на первом
повреждении, без поиска похожего magic дальше. Unknown major и оборванный хвост
возвращают ошибку без записи в исходный файл. В памяти остаётся только фиксированная
metadata и hashes путей. Sink получает временные chunks; Commit вызывается после
проверки всей записи, включая footer. Reject отменяет staging текущей записи.

Complete подтверждает формат прочитанного файла, а не фактическую публикацию.
Перед решением об исходе/cleanup необходимы Wait прежнего I/O owner и обследование
original/temp/backup (на Windows также replacement backup) по identity и содержимому.
Нельзя выбирать новую версию по mtime, повторять замену или откатывать поверх
внешней правки. GUI Save/Save As и startup recovery подключаются последующими
задачами T055/T060; этот reader сам не открывает пользовательские пути.

## Проверки на текущем хосте

Unit: пять стадий, путь UTF-8 >2 МиБ без полного RAM поля reader, все срезы
последней записи, испорченная середина/footer, unknown major, sequence/chain,
подмена binding/участников, отказ name barrier/short write/Sync/reread, запрет retry.
Directory barrier проверена через policy и IOGate.

Integration с реальным worker и Unix save на Btrfs: полный frozen root при поздней
правке и concurrent Close, отказ Armed журнала до публикации, смена SourceID после
публикации без ложного снятия dirty. Native Windows/macOS — NOT_RUN; Windows
адаптер и directory barrier проверяются cross-build/vet/Staticcheck на этом хосте.

Следующий компонент T055 подключает этот же журнал к `worker.SaveService` и
`RemoteSave`: NativeSave, создание/последовательная запись temp и все стадии
исполняются внутри State worker. Никаких пользовательских файловых syscall в
GUI-процессе не добавлено. Полный pinned root проверен через этот RPC; поздняя
ревизия остаётся dirty. GUI команды T055 пока остаются открытой работой.
