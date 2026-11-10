# Windows save: контракт реализации T051

WindowsSaveBackend работает внутри одного State owner и получает permit для каждого
файлового вызова. Профиль: локальный NTFS с persistent ACL, обычный файл текущего
владельца, одна ссылка. Reparse/EFS/compression/sparse/readonly/чужой owner
не теряют метаданные молча: требуется Save As.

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

После операции проверяются именно TempIdentity, полный SHA, owner, creation time
и поддержанные атрибуты. DACL прежнего файла применяется к опубликованному имени
заново, но в сравнение не входит: группа файла и флаг автонаследования DACL могут
отличаться от исходных при тех же записях доступа. Затем FlushFileBuffers опубликованного writable handle;
ошибка оставляет долговечность неподтверждённой. Это Windows API, не имитация Unix
directory fsync. [Контракт Microsoft FlushFileBuffers](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-flushfilebuffers).
Архивный бит не входит в неизменяемые права: запись нового содержимого меняет его.
Close закрывает дескрипторы, сохраняет всех участников и не выполняет retry/delete.

Проверки текущего Linux-хоста: unit/race partial outcomes,
общие Go test/vet/Staticcheck/race, регрессия Unix save на Btrfs — PASS. Windows
platform вместе с нативными Windows save tests кросс-компилируется; Windows vet и
Staticcheck — PASS. Подготовлены нативные tests replacement/DACL/backup/new/no-clobber/
потерянного ответа/отмены/hardlinks. Их выполнение на NTFS — **NOT_RUN**: Windows
стенда нет; кросс-компиляция не подменяет нативную приёмку. Durable save journal
завершён в T052; пользовательский Save остаётся в T055.
