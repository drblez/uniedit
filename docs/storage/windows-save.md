# Windows save: контракт реализации T051

WindowsSaveBackend работает внутри одного State owner и получает permit для каждого
файлового вызова. Профиль: локальный NTFS с persistent ACL, обычный доступный
на запись файл, одна ссылка. Owner может отличаться от пользователя процесса,
в том числе быть группой Administrators. Reparse/EFS/compression/sparse/readonly
и невозможность сохранить owner требуют Save As до публикации.

Альтернативные потоки данных (ADS) игнорируются: агент безопасности асинхронно
добавляет их в файлы тома, поэтому по решению владельца продукта наличие ADS
у исходного, временного или опубликованного файла не препятствует сохранению
и не входит в сравнение metadata. Основной поток сохраняется как обычно; потоки
специально не переносятся и не удаляются. ReplaceFileW переносит в опубликованный
файл именованные потоки замещаемого файла, которых нет у замещающего
([Remarks ReplaceFileW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-replacefilew)).
Новый файл, опубликованный MoveFileExW, содержит только потоки временного файла.

Все ancestor directory handles открыты без FILE_SHARE_DELETE, путь API строится
через volume GUID. В новом приватном каталоге операции того же тома находятся
candidate.tmp, snapshot.bak и replaced.bak; каталог создаётся исключительно,
проверяется owner/DACL и удерживается открытым. Его FileIdentity записана в SaveEvidence.
Существующий служебный каталог не принимается. Кооперативная блокировка удерживается
до Close/Wait. Temp пишет последовательно, считает SHA-256, проверяет Sync/Close.

Перед Armed сверяются identity/size/mtime/full hash, права и metadata hash исходника.
В metadata hash входят SID владельца, время создания и поддержанные атрибуты.
Смена только владельца после CheckDestination считается внешним конфликтом.
Если SID отличается от пользователя процесса, возможность его назначения
проверяется на ещё пустом snapshot.bak; затем файлу возвращаются private owner
и DACL, и только после успешной проверки копируются исходные байты.
Привилегии процесса не включаются, права доступа не расширяются. Отказ проверки
оставляет исходник целым и не вызывает ReplaceFileW.
Snapshot.bak — самостоятельная потоковая копия с hash/Sync, не hardlink и не будущий
rename старого inode. Поэтому поздний writer старого файла не изменит эту копию.
Дополнительный replaced.bak служит отдельным участником атомарной Windows операции.
Все имена/identities/хеши записываются durable SaveRecorder до изменения назначения.
Непосредственно перед публикацией candidate и original проверяются повторно.

Существующее назначение публикуется ReplaceFileW с flags=0: IGNORE_ACL_ERRORS и
IGNORE_MERGE_ERRORS не используются, WRITE_THROUGH у этого API не поддержан.
1175 оставляет исходные имена; 1176 без backup и 1177 требуют обследования, а не
слепого повторения. Подтверждённый успех с потерянным ответом транспорта остаётся
известной публикацией с ошибкой. [Контракт Microsoft ReplaceFileW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-replacefilew).

Новый файл публикуется MoveFileExW с WRITE_THROUGH, без REPLACE_EXISTING и COPY_ALLOWED;
EEXIST/ALREADY_EXISTS — Conflict. Неустановленный исход не считается отсутствием
записи. [Контракт Microsoft MoveFileExW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-movefileexw).

После операции исходный owner восстанавливается до применения прежнего DACL:
candidate ещё предоставляет процессу WRITE_OWNER, а исходный DACL может его
не предоставлять. Затем проверяются именно TempIdentity, полный SHA, исходный
owner, creation time и поддержанные атрибуты. DACL применяется к опубликованному
имени заново, но в hash не входит: группа файла и флаг автонаследования DACL могут
отличаться от исходных при тех же записях доступа. Затем FlushFileBuffers опубликованного writable handle;
ошибка оставляет долговечность неподтверждённой. Это Windows API, не имитация Unix
directory fsync. [Контракт Microsoft FlushFileBuffers](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-flushfilebuffers).
Архивный бит не входит в неизменяемые права: запись нового содержимого меняет его.
Close закрывает дескрипторы, сохраняет всех участников и не выполняет retry/delete.

Проверки текущего Linux-хоста: unit/race partial outcomes,
общие Go test/vet/Staticcheck/race, регрессия Unix save на Btrfs — PASS. Windows
platform вместе с нативными Windows save tests кросс-компилируется; Windows vet и
Staticcheck — PASS. Нативные Windows file tests выполнены в
[CI 43155049303](https://github.com/drblez/uniedit/actions/runs/43155049303): PASS,
включая replacement/owner/inherited и protected DACL/ADS/backup/new/no-clobber/
потерянный ответ/отмену/hardlinks. Отказ переноса owner до публикации сохраняет
исходник, а отказ после ReplaceFileW остаётся SavePublished с ошибкой и backup;
повторная публикация запрещена. Durable save journal завершён в T052,
пользовательский Save подключён в T055. Полная пользовательская приёмка отдельно.
