# Модель данных UniEdit

Дата: 2026-11-07. Основание: [spec.md](spec.md), [plan.md](plan.md), конституция 3.0.0.
Единственный авторитет — постраничный DocumentRoot и история Go на диске.
Native Scintilla full/windowed и Browse — проекции; переключение не меняет авторитет.

## Координаты и адреса

- ID непрозрачные; Revision — монотонный uint64, undo тоже создаёт новую ревизию.
- SourceLine от 1; известные byte/rune offsets от 0; конец диапазона исключительный.
- DocPosition адресует root/piece и позицию внутри исходного диапазона. Это позволяет
  редактировать без полного предварительного подсчёта UTF-8/строк всего файла.
- NativePosition — UTF-8 offset внутри полного буфера или рабочего окна, не обязательно
  глобальное смещение документа. WindowMap переводит его в DocPosition той же revision.
  Позиции внутри тройки проекции недопустимой единицы UTF-16 существуют только
  в native: Go выдаёт позиции только на границах единиц, отображение внутренней
  позиции даёт ErrInvalidEncoding. При захвате состояния каретка и viewport
  привязываются к началу единицы, концы непустого выделения — наружу.
- RawOffset и UTF8Offset различаются; QString использует UTF-16. Известные агрегаты
  и неизвестные значения отмечаются явно, неизвестное не подменяется нулём.
- UTF8Offset отсчитывается в UTF-8-проекции без потерь (research.md R-04).
  Недопустимая единица занимает в ней 1 байт (UTF-8, legacy) или 3 байта (UTF-16).
  Для UTF-8 проекция совпадает с raw, поэтому RawOffset равен UTF8Offset;
  Piece.UTF8Bytes — длина проекции куска.
- Ограничения целочисленного адреса/ОС проверяются до арифметики и объясняются;
  размер 64 МиБ/4 ГиБ не является правилом допустимости документа.

## Сущности

| Сущность | Поля | Связи и проверки |
|----------|------|------------------|
| FileSource | ID, path, FileIdentity, SourceVersion, size, permissions, volumeType, baseGeneration? | Путь не единственный ID; обычный файл; наблюдаемая версия не является CAS |
| Document | ID, rootID, historyID, revision, source?, encoding, BOM, insertionEOL, dirty, saveRevision, recoveryState | Текст и undo принадлежат Go на диске; Scintilla не создаёт независимого документа или истории |
| DocumentRoot | rootPageID, revision, immutable stores, ordered pieces, known/unknown byte and line aggregates, checksum | Персистентный корень неизменяем; правка создаёт новый root, без полной копии текста и обязательного полного индекса |
| EditHistory | historyID, transactionID, beforeRoot, afterRoot, groupID, cursor, redoBranch, durableSeq | Одна глобальная история во всех проекциях; native undo отключён; прежние roots не теряются при смене буфера |
| NativeDocument | handle, documentID, projectedRevision, Full/Windowed, windowGeneration, WindowMap, pendingSeq, references | Это проекция; native позиции переводятся через актуальный WindowMap; после dispose handle недействителен |
| Provenance | rootID, ordered raw base/add ranges, decoded mappings, EOL data, encoding | Неизменённое сохраняется исходными байтами; вставка хранится в add store; нет второго полного RAM-буфера; decoded mappings описывают проекцию без потерь, недопустимые единицы обратимо восстанавливаются в исходные байты |
| SparseAnchor | sourceVersion/rootID, rawOffset, knownUTF8Offset?, completedLines?, currentLineStart, decoderCarry, pendingCR | Индекс необязателен; опоры создаются при нужном чтении, не требуют отдельного полного прохода |
| View | ID, documentID/revision, Browse/Edit, Full/Windowed?, cursor, logicalSelection, viewport, filterID, themeID | Ctrl+A/поиск/сохранение/undo работают со всем документом; переход сохраняет курсор, выделение и прокрутку |
| ViewportPage | revision, windowGeneration, original line references, text fragments, WindowMap, continuation flags, styles? | Ограничена текущая порция, не весь документ; искусственный разрыв фрагмента не является строкой файла |
| FilterChain | ID, revision, predicates[], contextN, manualExcluded, state, visibilityGeneration | ONLY пересекает опорные условия; контекст затем, исключения последними; размер контекста не имеет продуктового максимума |
| VisibilityPage | generation, firstSourceLine, count, All/None/Bitmap, visibleCount, prefixVisibleCount | Битовые страницы на диске; кэш ограничен; rank/select возвращает исходную строку, а не индекс экрана |
| SearchRequest | ID, pattern, literal/regexp, caseMode, wholeWord, scope, root/source versions, regexpCallBudget | Нет предела файла/числа результатов; бюджет одного regexp вызова настраивается и не ограничивает весь поиск |
| ResultSet | ID, request, versions, completeness, actuality, rows, matches, skippedFiles, storeGeneration | Минимум три набора, без максимума числа строк/совпадений; Incomplete не является Completed |
| ResultRow | source/root version, sourceLine, DocRange, payloadRef, matchRangesRef | Одна запись на исходную строку со всеми совпадениями; текст доступен после изменения источника; payload — байты проекции строки без замены недопустимых на U+FFFD |
| MatchRange | document revision, DocRange, known raw/UTF8 mapping, rune position | Одна версия; нулевое совпадение regexp продвигается по кодовой точке; нет скрытого усечения; rune position считает шаги utf8.DecodeRune по проекции (недопустимый байт — одна позиция, тройка UTF-16 — три); границы regexp внутри тройки расширяются до границ единицы |
| Operation | ID, kind, expectedRevision, state, progress, cancellation, resourcePolicy, checkpoint?, error? | Один терминальный исход; общий объём/время большого файла не ограничены константой |
| Checkpoint | queryHash, root/source version, confirmed range, prefix SHA, committed store offset, decoder state | Только подтверждённая строка/порция; при настоящем restart проверяется версия, не после каждой порции живой операции |
| ExportCheckpoint | schema, exportID, resultSetID/storeGeneration, committed boundary/completeness, selectionRef/hash, order/format/encoding, destination/directory identity, temp identity, confirmedOutputBytes/prefixSHA, row/payload cursor, encoder state, publication stage | Удерживает immutable payload; Sync temp предшествует подтверждению точки; продолжение без дублей, публикация no-clobber; полный контракт в storage.md |
| LexKey | root/source version, lexer/version, properties hash, wordlists hash | Подсветка привязана к исходному документу, не склеенному окну; полный индекс до начала не нужен |
| StyleGeneration | LexKey, state, pages, lineStates, foldLevels, committedLength, disableReason? | Draft не публикуется как Ready; Disabled сообщает причину и не меняет текст, dirty или историю |
| Theme | ID/version, language/styleID to role, role to appearance | Общие роли для просмотра и обоих буферов Scintilla; совпадения/выделения отдельные слои |
| EditDelta | seq, expectedRevision, windowGeneration, localRange, DocRange, insert payloadRef, groupID, origin | Это предложение/подтверждённая транзакция Go; borrowed native данные копируются; от style-only нет правок |
| RecoveryGeneration | schema, documentID, base/add stores, root manifest, history WAL, committedSeq, CRC | База автономна; replay только полного Commit; восстановление не перезаписывает пользовательский файл |
| Session | schema, generation, documents, logical positions, buffer preferences, recovery references | Неизвестная схема не переписывается; повреждение одного элемента не уничтожает другие |
| Profile (P2) | name, panels, shortcuts, conflict policy, dialogs (схема 2) | Профиль не владеет текстом; переключение сохраняет состояние документа/истории. dialogs — запомненные значения панелей (флажки, списки, числа, каталог поиска, маска и каталог файлов); образцы поиска, замены и ответы на запросы не запоминаются |
| StructureNode (P2) | kind, parent/children, ordinal, name/namespace, DocRange, revision | Дубли JSON сохраняют ordinal; namespace URI отдельно от prefix; дерево постранично и связано с текущим root |

## Документ и транзакции

Opening → Browsing/PreparingEdit → Editing → Closing → Closed. PreparingEdit
создаёт автономную base-версию: проверенный clone/reflink либо отменяемое потоковое
копирование. Просмотр доступен во время подготовки; эта работа не называется индексом.
Новый документ начинает с пустого root. Base/add stores неизменяемы; мутация внешнего
исходника не меняет уже защищённую редакторскую версию.

Каждая правка: Prepare → Validate(version/WindowMap/resources) → Commit(newRoot,
history group) → Project. Данные на диске записываются ограниченными кадрами.
До Commit нет изменения авторитетного документа. Native отображение допускает
ограниченное предварительное изменение; при отклонении оно восстанавливается
из root. Отсутствие кредита очереди останавливает приём нового ввода заранее.
Правка выполняется на границах единиц проекции. Предложение, конец которого лежит
внутри недопустимой единицы, расширяется до единицы целиком (начало вниз, конец
вверх) и перепроецируется. Для корня UTF-16 вставка в конец документа с нечётным
числом хранимых байтов выполняется перед нечётным байтом; Commit отклоняется, только
если add store имеет нечётную длину, а правка не доходит до конца документа.
Вставка, не представимая в кодировке корня, после согласия пользователя выполняется
вслед за переводом документа в UTF-8: отдельный Commit задаёт root формат UTF-8 без
BOM, прежние pieces сохраняют свою кодировку, сохранение перекодирует их в UTF-8,
недопустимые единицы записываются байтами проекции.

Undo/redo выбирают before/after roots общей истории, создают новую revision и
обновляют представление. Форматирование/массовая замена/строковой набор — одна
логическая группа с подготовленным дисковым результатом и единственным Commit.
Scintilla undo/QUndoStack не параллелят этот механизм. Потеря native буфера
не теряет документ; окна можно построить заново из root.

## Проекции и память

Editing имеет внутренние представления EditFull и EditWindowed. Full предпочитается,
пока RSS процессов редактора, действующие резервы и пиковая оценка проекции
укладываются в предел памяти редактора (`--memory`, по умолчанию 4 ГиБ) и в
свободную память ОС. Иначе выбирается Windowed; сохраняется логическое состояние
и единая история. Возврат на Full проверяет запас памяти и использует гистерезис.
Размер файла не служит переключателем. Выбор режима не отклоняет операцию: без
снимка памяти или при недоказанной оценке выбирается Windowed.
Browse не создаёт полноразмерного Scintilla. Ни один режим не ограничивает глобальную
область Find/Change/Save/Ctrl+A/строковых команд отображаемой порцией.

## Поиск, индексы и подсветка

ResultSet: Queued → Running → Completed/Cancelled/Incomplete/Failed;
Current/Stale — отдельное измерение. TimeLimit одного regexp вызова оставляет
подтверждённые строки; продолжение с повышенным бюджетом не дублирует записи.

Экспорт: Preparing → Running → Paused/ValidatingResume → Running → Publishing →
Published. Недоступная/повреждённая точка либо неопределённая публикация переводят
экспорт в RecoveryRequired, не в Published. До явного отказа или подтверждённого
завершения ExportCheckpoint удерживает поколение набора, выбор и payload, даже
после закрытия панели/перезапуска. Источник для продолжения — зафиксированный
набор, не актуальный текст исходного документа.

IOStalled — исход управления файловым шагом с неподтверждённой остановкой.
Ресурс/слот процесса остаётся заблокированным до фактического выхода и обследования;
поздний ответ не меняет завершённую Operation. Неизвестный эффект публикации
отражается отдельным RecoveryRequired, установленная замена без durable Sync —
PublishedDurabilityUncertain. IOStalled не подменяет Cancelled или Saved.

Индекс: Absent/Partial/Ready/Paused/Discarded. Absent не блокирует обычную работу;
пропущенные сведения считаются во время необходимого прохода. Фоновый индекс
уступает UI/поиску; ухудшение A/B отключает его. Устаревший индекс не используется.

Подсветка: Off/Queued/Lexing/Folding/Ready/Disabled(reason)/Stale.
При задержке/ошибке/давлении ресурсов Disabled разрешён в Browse, EditFull и
EditWindowed; в статусе причина, текст/поиск/правки доступны. Автоповтор не зациклен.

## Сохранение и восстановление

Save выбранного root: Prepared → VersionChecked → Published → Durable.
До Published возможен Cancel/Conflict/FailedBeforePublish; после публикации
фактический исход отражается точно, backup/manifest сохраняются при неопределённости.
Пишется весь root, не native буфер. Непредставимый символ выбранной кодировки
останавливает подготовку до публикации. В исходной кодировке куски пишутся
raw-диапазонами без отказа на недопустимых байтах; кодировщик восстанавливает
исходные байты по проекции. Недопустимая единица при перекодировании, а также
разорванная тройка, одиночный недопустимый байт и данные после нечётного байта
при кодировании UTF-16 дают ErrUnrepresentable до публикации.

Защита: PreparingBase → Protected → Lagging/ProtectionFailed. Go WAL Sync работает
независимо от Qt, продвигает durable root/history только после полного Commit;
отставание записи только отображается (Lagging) и ввод не ограничивает;
ProtectionFailed — только подтверждённый отказ записи.
Ни формат окна, ни отключение цвета, ни очистка индекса не удаляют recovery/history.
