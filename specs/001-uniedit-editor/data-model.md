# Модель данных UniEdit

Дата: 2026-11-07. Основание: [spec.md](spec.md), [plan.md](plan.md), конституция 2.0.0.
Это предметные сущности и инварианты; объявления полного кода здесь не приводятся.

## Координаты и идентичность

- `DocumentID`, `ViewID`, `ResultSetID`, `OperationID` — непрозрачные локальные ID.
- `Revision` — монотонный uint64 внутри документа; отмена тоже создаёт новую ревизию.
- `SourceVersion` — поколение, file identity ОС, длина, mtime и SHA-256 обработанных
  диапазонов; это средство обнаружения изменений, а не атомарный снимок или CAS.
- `RawOffset` — uint64 в исходных байтах; `UTF8Offset` — uint64 в декодированной
  логической версии; `SourceLine` — uint64 от 1; конец диапазона исключительный.
- `RuneColumn` — позиция кодовой точки, `DisplayColumn` учитывает табуляцию;
  Смещения и RuneColumn начинаются с 0, пользовательская строка/колонка — с 1.
  Scintilla передаёт UTF-8-байты, Qt QString использует UTF-16 индексы.
  Преобразования выполняются явно на границах блока/экранного фрагмента.

## Основные сущности

| Сущность | Поля | Связи и проверки |
|----------|------|------------------|
| FileSource | ID, путь, разрешённая конечная цель ссылки, FileIdentity, SourceVersion, размер, права, тип тома | Один источник может иметь несколько видов; путь не служит единственным ID; каталог/устройство не обычный файл |
| Document | ID, revision, source?, mode, encoding, BOM, insertionEOL, dirty, saveRevision, recoveryState | В Edit текст/undo принадлежат Scintilla; в Browse текст читается из FileSource/снимка; Go не содержит второго полного UTF-8 |
| NativeDocument | handle, documentID, revision, referenceCount, editState, undoGroup | Доступ только в Qt-потоке; handle недействителен после dispose; стили не меняют revision |
| Provenance | упорядоченные участки: logical range, raw base range либо immutable inserted payload; EOL-map | Непрерывное покрытие текущего текста без пересечений; неизменённое сохраняется исходными байтами; нет отдельной Go-истории undo |
| SparseAnchor | sourceVersion, rawOffset, utf8Offset, completedLines, currentLineStart, decoderCarry, pendingCR | Опоры на допустимой границе кодировки примерно через 1 МиБ; сортированы; есть внутри длинной строки |
| View | ID, documentID/revision, renderer, cursor, logicalSelection, viewport, filterID, themeID | Renderer = ScintillaEdit либо BigFileView; собственный редактируемый текст не создаёт |
| ViewportPage | revision, original line IDs, raw/UTF8 ranges, text fragments, continuation flags, style generation | До 4 МиБ совокупно; фрагмент ≤64 КиБ; пропущенная часть не является новой строкой |
| FilterChain | ID, revision, predicates[], contextN, manualExcluded, state, visibilityGeneration | ONLY пересекает опорные условия; контекст затем, ручные исключения последними |
| VisibilityPage | generation, firstSourceLine, count, All/None/Bitmap, visibleCount, prefixVisibleCount | Страница ≤65536 строк; bitmap 8 КиБ; rank/select переводит видимый индекс в исходный номер |
| SearchRequest | ID, pattern, literal/regexp, caseMode, wholeWord, scope, sources/versions | Пустой literal запрещён; regexp валидируется до запуска; открытые вкладки и каталог не смешивают версии буфера/диска |
| ResultSet | ID, request, sourceVersions, state, rows, matches, processedBytes, skippedFiles, storeGeneration | Не менее 3 наборов; состояние полноты отдельно от актуальности; UI читает страницы |
| ResultRow | sourceID/version, sourceLine, raw/UTF8 ranges, payloadRef, matchRangesRef | Одна запись на исходную строку, все её совпадения; текст доступен после изменения исходника |
| MatchRange | UTF8 start/end, raw mapping, rune position | Диапазон в одной версии; нулевая длина допустима для regexp; итерация обязана продвигаться |
| Operation | ID, kind, expectedRevision, state, progress, deadline, cancellation, checkpoint?, error? | Единственный терминальный исход; после публикации Cancel не означает отсутствие изменения |
| Checkpoint | operation/query hash, sourceVersion, processed raw offset, prefix SHA, committed store offset, decoder state | Только полная строка/порция; при несовпадении StaleSource; не checkpoint произвольного Lexilla lexer |
| LexKey | documentID/revision, source hash, lexer/version, properties hash, wordlists hash | Ключ не содержит путь в журналах; фильтрация не меняет ключ |
| StyleGeneration | LexKey, state, stylePages, lineStates, foldLevels, committedLength | Публикуется только проверенное завершённое поколение; цвет связан с исходником до фильтрации |
| Theme | ID/version, map language+styleID→role, role→font/color | Одна тема для Scintilla и BigFileView; диапазоны совпадений/выделения — отдельные слои |
| EditDelta | ID, expectedRevision, resultingRevision, UTF8 position, deletedLength, inserted payload handle, groupID, source flags | Упорядочен; native уведомления скопированы до выхода; style-only исключён; undo/redo проходят тот же канал |
| RecoveryGeneration | schema, documentID, baseSnapshot, committedSeq/revision, WAL, CRC, createdAt | Автономная база; только полный Commit; исходник не перезаписывается при восстановлении |
| Session | schema, generation, open documents, positions, settings, recovery references | Неизвестная схема не перезаписывается; повреждение одного документа локализовано |
| Profile (P2) | name, panel visibility, shortcuts, conflict policy | Classic/ISPF Enhanced не владеют текстом и не меняют результаты |
| StructureNode (P2) | kind, parent/children, ordinal, name/namespace, raw/UTF8 span, LexKey-like revision | Дубли JSON сохраняют ordinal; XML namespace URI отдельно от prefix; дерево связано с текущей версией |

Provenance реализуется деревом диапазонов с агрегатами длин: локальная правка
O(log P + K), без копирования всех фрагментов на каждый символ. Это индекс
сериализации и восстановления, не вторая история текста. Начальная структура
строится потоково с сохранением raw/EOL; дельта применима только при совпадении
ожидаемой ревизии. Разрыв последовательности блокирует запись до сверки со снимком.

## Переходы состояния

### Документ и режим

`Opening → Browsing | PreparingEdit → Editing → Closing → Closed`.
Ошибка открытия даёт Failed с причиной; другие документы не закрываются.
Редактирование разрешено после строгого декодирования, подготовки автономной базы
и регистрации native документа. До 64 МиБ переход Browse→Edit возможен по явному
действию; больший источник остаётся Browse. Режим не меняет файл.

`Editing → BrowseProjection` сохраняет NativeDocument и undo. Изменение через команду
по исходному диапазону обновляет native документ, revision и затем проекцию.
При переходе обратно сохраняются логический курсор/выделение и позиции; фильтр
можно снять без изменения текста. Внешнее изменение ставит Conflict/StaleSource;
несохранённый native документ не заменяется автоматически.

### Результаты и операции

Выполнение: `Queued → Running → Completed | Cancelled | Incomplete | Failed`.
Актуальность: `Current → Stale` независимо от полноты. Completed означает, что
вся заявленная область проверена без пропусков; хотя бы один пропуск даёт Incomplete.
По Cancel сохраняется только подтверждённый префикс результатов.

Для изменяющей операции: `Preparing → Ready → Applying → Committed` либо
`Aborting → RolledBack`. До Ready документ не меняется. На Applying ввод блокируется;
отмена публикуется лишь после полного rollback. Время native применения/отката
проверяется отдельно от времени worker. Ошибка rollback даёт RecoveryRequired,
а не фиктивный успех или продолжение редактирования повреждённой ревизии.

### Follow/Tail

`Following → Appended | Truncated | Replaced | Missing | ReadFailed | Paused`.
Append сохраняет перенос неполного символа/CR/строки. Truncated/Replaced создаёт
новый SourceVersion; старые строки не приклеиваются к новому поколению.
Follow и снимок обычного поиска имеют разные границы длины.

### Подсветка

`Queued → Lexing → Folding → Verifying → Ready` либо `Cancelled | Limited | Stale | Failed`.
До Ready страничное поколение не является окончательным. После правки/замены
старое поколение не применяется к новой версии. Нейтральный текст остаётся доступным.
Ни один объект не содержит универсального сериализованного ILexer checkpoint.

### Сохранение и восстановление

`Idle → Prepared → VersionChecked → Published → Durable`.
До Published допустимы Cancelled/Conflict/FailedBeforePublish.
После Published — Saved, DurabilityUncertain либо RecoveryRequired; отмена не
отменяет исторический факт публикации. Backup и manifest сохраняются при неопределённости.

Защита правок: `PreparingBase → Protected → Lagging → ProtectionFailed`.
DurableSeq продвигается только после Sync полного Commit. Отставание 4 с включает
обратное давление, 5 с без подтверждения — видимое отсутствие гарантии.
Replay = проверка базы + подтверждённый префикс WAL; оборванный хвост не применяется.

## Общие правила проверки

- Нет отрицательных/переполненных размеров, ссылок за границы payload или смешения
  ревизий; длины из служебных файлов проверяются до выделения памяти.
- Неполные/превысившие квоту результаты никогда не становятся Completed.
- Часы и генерация ID внедряются в тестах, случайное состояние машины не влияет
  на проверку; метаданные не заменяют проверку содержимого перед возобновлением.
- Персональные пути/содержимое допустимы только в защищённом локальном состоянии,
  не в диагностике, именах метрик и внешних запросах.
