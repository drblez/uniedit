# Сеанс schema 1

Session manifest UESM содержит 96-байтовый заголовок и страницы UESP по 512 байт.
Заголовок хранит major=1, compatible minor, generation и 48 opaque bytes Extra.
Документы идут по возрастающему DocumentID: Begin → поля → Commit с SHA-256.
Поле делится на chunks до 448 байт с непрерывным offset. Footer подтверждает
число документов и hash префикса; ManifestSeal хранит SHA-256 всего файла.

Известные tags:

| Tag | Поле | Проверка |
| --- | --- | --- |
| 1 | SessionDocument, 512 байт | Версии root/history/catalogue/savepoint, Document, SourceVersion, ViewState |
| 2 | Путь пользовательского источника, поток UTF-8 | Обязателен при SourceID≠0; без NUL, Unicode может пересекать chunks |
| 3 | BufferPreferences, 32 байта | schema 1, tab/indent width в положительном native int; use tabs, wrap, whitespace, highlight, read-only |
| остальные | Совместимые расширения | Точный поток bytes, не RawMessage/массив всего поля |

Позиции cursor/viewport/selection содержат RootID, PieceID и raw offset uint64.
ValidateSessionRoot после полного recovery сверяет heads, формат savepoint,
DurableSequence и границы Unicode в реальных immutable stores. Browse SourceRoot
не выдаётся за защищённую автономную базу; его источник повторно инспектирует app.
Путь tag 2 никогда не задаёт имя служебного файла: State capabilities выводятся
только из проверенных kind/ID/generation, а пользовательский путь проходит
инспекцию доступа и версии при открытии.

ReadSession использует фиксированные буферы. SessionSink.BeginDocument/Field
резервируют фактический ресурс потребителя; отказ отклоняет один draft и позволяет
читать следующие документы. Число документов, длина пути/unknown field и общий
размер сеанса не имеют продуктового cutoff. ValidateDocument выполняется после
checksum и до side-effect Commit; ошибка Commit означает Uncertain, без retry.
Форматный Complete не подтверждает готовность recovery объектов или открытие GUI.

RewriteSession пишет отдельные пустые destination и spool, сохраняя исходник.
Spool append-only, один открытый файл; незавершённый/некорректный элемент не попадает
в output. Память O(1), время/диск O(input+output), ограничение — фактический ресурс.
Фиксированные metadata/preferences можно изменить через SessionEdit. Minor/Extra
и неизвестные tags копируются побайтно, SHA scratch проверяется до Commit. После
Finish/Sync output полностью перечитывается и его Seal сверяется с записанным.
Unknown major отклоняется до любых записей destination/spool. При повреждении
исходника можно получить отдельно читаемый draft проверенных элементов вместе с
ошибкой; такой исход не разрешает автоматическую публикацию или удаление оригинала.

Выбор активного session поколения выполняет владелец State через durable publisher;
RewriteSession не публикует файл и не удаляет старое поколение. Подключение запуска,
закрытия и этого publisher к приложению относится к пользовательскому циклу US1.
GenerationManifest UEGM — отдельный 256-байтовый checkpoint: docID/generation/WALID,
revision/sequence, Root/History/Catalogue/SavedRoot refs и SHA-256. Он связывает
WAL Base с baseline catalogue, а не заменяет глобальный manifest сеанса.

Проверки на текущем хосте: ≥2049 документов, opaque fields по 2 МиБ на документ,
UTF-8 между chunks, повреждённые/отсутствующие поля, admission refusal, unknown
major/minor, изменение preferences, short write/Sync, порча scratch/output,
отмена и реальные metadata/raw stores. Native Windows/macOS запуск этим не заявлен.
