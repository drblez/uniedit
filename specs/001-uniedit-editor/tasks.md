---
description: "Задачи реализации UniEdit на Go, Qt и Scintilla"
---

# Задачи: UniEdit

**Ветка**: `codex/001-uniedit-editor` | **Дата**: 2026-11-07 | **Конституция**: 3.1.0
**Входные документы**: [plan.md](plan.md), [spec.md](spec.md), [research.md](research.md),
[data-model.md](data-model.md), [contracts/](contracts/), [quickstart.md](quickstart.md).

Тесты обязательны по принципу VIII конституции и плану: сценарии ошибок,
контракты, конкурентность, большие объёмы и восстановление. Задачи с тестами
предшествуют связанной реализации; сначала описывается ожидаемый отказ, затем
проверяется поведение. Ошибка компиляции сама по себе не доказывает корректность теста.
Отметка задачи означает завершённую работу с результатом проверки, а не намерение.

Среда обязательных тестов — текущий хост Omarchy Linux x86_64, GCC 16.2.1,
локальная Btrfs; версии и ресурсы фиксируются в отчётах. Платформы продукта —
Linux, Windows и macOS без привязки к дистрибутиву/версии ОС/матрице архитектур.
Отдельные стенды и CI других ОС не требуются и их отсутствие не блокирует P1.
T143/T144 проверяют контракты и документируют ограничения на текущем хосте;
это не нативная приёмка Windows/macOS. Отметки ранее выполненных задач сохраняются.

## Формат и пути

Каждая задача: `- [ ] Tnnn [P?] [USn?] действие с точным путём`.
`[USn]` соответствует US-0n (для US10 — US-10). `[P]` допускает одновременную
работу только после всех названных предусловий и в разных файлах. Обычный порядок
внутри фазы последовательный, если зависимости не разрешили иначе. Указание
параллельности не разрешает конкурентно менять один файл или обходить приёмку.
Пути относительны корню репозитория, как в плане; отсутствующие исходные файлы
должны быть созданы реализацией. Текущее выполнение отмечается флагами `[X]`.
Общие native/ABI/модели вводятся в фазе 2; внутри историй новые поля и интеграция
не создают второго владельца текста/undo. Ограничения модели процитированы в задачах.


## Фаза 1. Подготовка проекта

**Цель**: Закрепить инструменты, зависимости и воспроизводимую сборку без изменения пользовательской системы.

**Независимая проверка**: Проверены версии, контрольные суммы и лицензии; средства подготовки и измерений не требуют секретов и не пишут в постоянный профиль пользователя.

- [X] T001 Инициализировать модуль git.drblez.ru/drblez/uniedit в `go.mod` и `go.sum`: Go 1.27.3, x/text 0.43.0, x/sys 0.49.0; закрепить Staticcheck 0.8.2 как инструмент, не подключать зависимости P2.
- [X] T002 [P] Настроить `.gitignore` для build/, временных fixtures и локальных отчётов; сохранить отслеживание спецификаций и существующее исключение .specify/feature.json.
- [X] T003 [P] Заполнить `third_party/manifest.json` и `third_party/NOTICES.md` проверенными архивами/хешами Scintilla 5.6.9, Lexilla 5.5.5, Qt 6.12.0 Core/Gui/Widgets/Core5Compat и официального исправления CVE-2026-100140 по research.md; записать лицензии и происхождение, не включать QScintilla.
- [X] T004 Получить и проверить закреплённые исходники в `third_party/scintilla/` и `third_party/lexilla/`, Qt kit с исправленным Core5Compat в `build/deps/qt/` либо явно выбранном внешнем SDK; сохранить происхождение/patch/hash в `third_party/qt-build.json`, не считать системный qmake доказательством исправления и не менять системную конфигурацию. Зависит от T003.
- [X] T005 Реализовать `scripts/build.py` с проверкой manifest/Qt patch, C++17, qmake6/make или MinGW-w64 13.1, static ScintillaEditBase/наших мостов и динамического Qt; поддержать --mode release, --output, --emit-env sh/powershell и native-only сборку, EXPORT_IMPORT_API пуст; не использовать WidgetGen и не менять глобальные настройки. Зависит от T001, T003, T004.
- [X] T006 Добавить проверки ошибочного kit/версии/хеша, отсутствующего исправления и корректного env.sh/env.ps1 в `scripts/tests/test_build.py`; незакреплённая зависимость или смешение MSVC/MinGW блокирует сборку. Зависит от T005.
- [X] T007 [P] Реализовать `scripts/make-fixtures.py` и `scripts/check-fixtures.py`: детерминированный acceptance profile из quickstart.md, manifest с SHA-256/позициями; 1 ГиБ = 1048576 строк по 1024 байта и 1000000 ERROR, 4 ГиБ LF, 100 МиБ ASCII/legacy строки, 64 МиБ Edit; большие файлы только вне Git. Зависит от T001.
- [X] T008 [P] Создать измеритель в `scripts/acceptance.py` и платформенные сборщики в `scripts/metrics.py`: суммарный RSS родителя+worker, p95 по ≥100 UI-пробам, холодное/повторное чтение, JSON-отчёт с окружением/fixture hashes; неподготовленная среда даёт незапущенную проверку, не PASS. Зависит от T001.
- [X] T009 Создать `native/tests/tests.pro` и `scripts/test-native.py` для Qt Test/QSignalSpy, отдельного запуска ASan/UBSan и --suite all; headless-результат не выдавать за проверку нативного ввода/GPU. Зависит от T005.

**Контрольная точка**: Проверены версии, контрольные суммы и лицензии; средства подготовки и измерений не требуют секретов и не пишут в постоянный профиль пользователя.

## Фаза 2. Общая основа и ранние проверки архитектуры

**Цель**: Создать общие контракты, безопасные файловые примитивы, процессы и native-адаптеры; эта фаза блокирует все пользовательские истории.

**Независимая проверка**: Собираются реальные компоненты без поставочных заглушек; проверены владение, координаты, отмена и ограниченные экранные страницы. Полные пользовательские приёмки выполняются в историях.

**Предусловие**: завершены все задачи подготовки (T001, T002, T003, T004, T005, T006, T007, T008, T009). До завершения фазы 2 истории не начинаются.

- [X] T010 Добавить контрактные тесты координат/версий, состояния операции и освобождения handle в `internal/document/types_test.go` и `internal/app/operation_test.go`; проверить переполнение/пустые значения, повторное завершение и stale revision.
- [X] T011 Определить ID/revision/DocPosition/DocRange и native WindowMap-координаты в `internal/document/types.go`: uint64 с проверкой переполнения, строки с 1, offsets с 0; неизвестные UTF-8/line aggregates не равны нулю, native позиция не обязательно глобальная. Зависит от T010.
- [X] T012 Реализовать метаданные Document и переходы Browse/EditFull/EditWindowed в `internal/document/document.go`: rootID/historyID, source?, dirty/saveRevision и recovery; Scintilla не является владельцем текста или undo. Document: поля «ID, rootID, historyID, revision, source?, encoding, BOM, insertionEOL, dirty, saveRevision, recoveryState»; инвариант «Текст и undo принадлежат Go на диске; Scintilla не создаёт независимого документа или истории». Зависит от T011.
- [X] T013 Реализовать конечные состояния, cancellation/deadline и безопасные ошибки Operation в `internal/app/operation.go` и `internal/app/errors.go`; одно терминальное состояние, публикация не отменяется задним числом. Operation: поля «ID, kind, expectedRevision, state, progress, cancellation, resourcePolicy, checkpoint?, error?»; инвариант «Один терминальный исход; общий объём/время большого файла не ограничены константой». Зависит от T011.
- [X] T014 Реализовать MemoryGovernor/рабочие очереди в `internal/worker/budget.go`: безопасная оценка peak по доступной памяти ОС, native text/styles/layout/history/worker/кэш/очереди, запас до аллокации; выбор Full→Windowed, адаптивные порции и backpressure; 512 МиБ — цель SC-003, не предел редактируемого файла. Зависит от T011.
- [X] T015 [P] Реализовать `internal/diagnostics/events.go`: ограниченные структурированные события/метрики операций, объёма/длительности/ошибок без текста, запросов и чувствительных путей; никаких слушателей и отправки данных. Зависит от T013.
- [X] T016 Реализовать FileSource/SourceVersion и явную валидацию локального файла в `internal/source/identity.go` и `internal/source/path.go`: identity, размер, mtime, хеши; запрет устройств и неявного обхода ссылок; наблюдение не объявлять CAS. FileSource: поля «ID, path, FileIdentity, SourceVersion, size, permissions, volumeType, baseGeneration?»; инвариант «Путь не единственный ID; обычный файл; наблюдаемая версия не является CAS». Зависит от T011.
- [X] T017 Реализовать защищённые каталоги/дисковую политику в `internal/platform/state_unix.go`, `internal/platform/state_windows.go` и `internal/platform/quota.go`: 0700/0600 или DACL, фактическое доступное место, без фиксированной 16-ГиБ квоты; root/history/recovery не удалять ради кэша. Зависит от T016.
- [X] T018 Добавить `internal/document/root_test.go` и `internal/document/history_test.go`: персистентные страницы/roots, O(log P+K) правка, неизвестные aggregates, atomic Commit/cancel, disk failure, undo/redo и отсутствие полной RAM-копии; refs истории сохраняются. Зависит от T017, T011.
- [X] T019 Реализовать `internal/document/root.go`, `internal/document/page_store.go` и `internal/document/transaction.go`: immutable base/add pages и roots, DocPosition/range, ограниченный рабочий кэш, подготовка/Commit/abort без размера-предела; full индекс не обязателен. DocumentRoot: поля «rootPageID, revision, immutable stores, ordered pieces, known/unknown byte and line aggregates, checksum»; инвариант «Персистентный корень неизменяем; правка создаёт новый root, без полной копии текста и обязательного полного индекса». Зависит от T018.
- [X] T020 Реализовать `internal/document/history.go`: одна дисковая undo/redo история roots/дельт, группы массовых операций, revision на undo, удержание всех достижимых страниц, native undo отключён; файлы/история не ограничены константой. EditHistory: поля «historyID, transactionID, beforeRoot, afterRoot, groupID, cursor, redoBranch, durableSeq»; инвариант «Одна глобальная история во всех проекциях; native undo отключён; прежние roots не теряются при смене буфера». Зависит от T019.
- [X] T021 [P] Добавить тесты всех FR-005 кодировок, invalid UTF-8/UTF-16, суррогатных пар, непредставимого символа, BOM, смешанных EOL и разреза символа/CRLF на границе блока в `internal/source/codec_test.go` и `internal/source/lines_test.go`. Зависит от T011.
- [X] T022 Реализовать строгие декодирование/кодирование и перенос EOL в `internal/source/codec.go` и `internal/source/lines.go`: UTF-8/BOM, UTF-16 LE/BE/BOM, CP1251/1252, KOI8-R, CP866; исключить молчаливую U+FFFD и нормализацию; проверки отмены ≤64 КиБ/10 мс. Зависит от T021.
- [X] T023 Реализовать bounded ReadAt/cache и необязательные sparse anchors в `internal/source/pages.go` и `internal/source/index.go`: опоры по нужному чтению, без отдельного полного prepass; O(B), неизвестные агрегаты явные; наличие индекса не условие открытия/поиска/правки. SparseAnchor: поля «sourceVersion/rootID, rawOffset, knownUTF8Offset?, completedLines?, currentLineStart, decoderCarry, pendingCR»; инвариант «Индекс необязателен; опоры создаются при нужном чтении, не требуют отдельного полного прохода». Зависит от T022, T016, T014.
- [X] T024 Определить EditorView, WindowMap и порционные запросы в `internal/view/types.go` и `internal/view/viewport.go`: DocRange/root revision, ограниченный текущий объём без максимума документа, логические cursor/selection через края окна; режим Full/Windowed внутренний. View: поля «ID, documentID/revision, Browse/Edit, Full/Windowed?, cursor, logicalSelection, viewport, filterID, themeID»; инвариант «Ctrl+A/поиск/сохранение/undo работают со всем документом; переход сохраняет курсор, выделение и прокрутку». ViewportPage: поля «revision, windowGeneration, original line references, text fragments, WindowMap, continuation flags, styles?»; инвариант «Ограничена текущая порция, не весь документ; искусственный разрыв фрагмента не является строкой файла». Зависит от T023, T012.
- [X] T025 [P] Добавить тесты/fuzz IPC major, коротких кадров, неверных длин, устаревших requestID/stepID и overflow до аллокации в `internal/worker/protocol_test.go`; header ≤64 КиБ, binary payload ≤256 КиБ. До реализации I/O supervisor описать в `integration/io_deadline_test.go` управляемые зависания/отмену/поздние ответы и лимиты из bridge-worker.md; реальную проверку после сборки выполнить в T028. Зависит от T011.
- [X] T026 Реализовать IPC 1 и диспетчер Start/ReadViewport/Progress/CommitBatch/Cancel, роли heavy/viewport/state и BeginIO/разрешение/EndIO в `internal/worker/protocol.go` и `cmd/uniedit-worker/main.go`; worker без Qt и shell, stdout только протокол, прогресс ≤10/с. Зависит от T025, T013, T024.
- [X] T027 Реализовать процесс/приоритеты/watchdog в `internal/worker/supervisor.go`, `internal/worker/io_supervisor.go` и `internal/platform/io_service.go`: роли heavy/viewport/state по bridge-worker.md, все файловые вызовы вне GUI/контроллера документа, BeginIO/разрешение/EndIO и deadline шага 2 с; ≤4 процесса, один вызов/≤16 файловых дескрипторов на процесс, очередь ≤4 и порция ≤256 КиБ. Cancel: 250 мс grace, Kill, ожидание подтверждения ≤1 с; при отсутствии выхода IOStalled, запрет обращений к ресурсу/замещающих процессов и учтённый владелец Wait, неизвестная публикация RecoveryRequired. Автоповторов I/O нет; поздний ответ не применяется. Для regexp отдельно 30 с на один вызов, без общего cutoff поиска; индекс/цвет уступают UI. Зависит от T026, T014.
- [X] T028 Проверить `integration/worker_lifecycle_test.go` и `integration/io_deadline_test.go`: управляемые часы и зависания open/stat/обхода/ReadAt/Write/Sync/Close/rename/link/ReplaceFile; сроки 2 с/Cancel ≤1 с, IOStalled без ложного подтверждения остановки, запрет замещающих процессов/повторов, лимиты файлов/очередей, поздний ответ и публикация до/после разрешения, владельцы Wait и освобождение после фактического выхода. Отдельно TimeLimit regexp, живой поиск быстрых строк >30 с без общего cutoff, responsive viewport и restart/checkpoint без дублей. Нативная непрерываемость не выдаётся за PASS. Зависит от T027.
- [X] T029 Добавить `native/tests/abi_test.cpp` для ABI 1, размеров/handle/revision, thread affinity, повторного освобождения, исключений и stale callback; никакие borrowed Go/Scintilla pointers не переживают вызов. Зависит от T009, T011.
- [X] T030 Реализовать `native/ui/bridge.h`, `native/ui/bridge.cpp` и `internal/ui/qt/abi.go`: fixed-width C ABI, освобождение payload, копирование до возврата, queued delivery; `native/ui/ui.pro` на C++17, unsafe только в адаптере. Зависит от T029, T012.
- [X] T031 Реализовать NativeDocument в `native/ui/scintilla_view.cpp` и `native/ui/scintilla_view.h`: Full предпочитается по peak памяти, затем Windowed над тем же Go root; SC_CP_UTF8, native undo отключён, глобальные Ctrl+A/undo/Save/ISPF actions перехвачены, reference/dispose и Qt thread affinity. NativeDocument: поля «handle, documentID, projectedRevision, Full/Windowed, windowGeneration, WindowMap, pendingSeq, references»; инвариант «Это проекция; native позиции переводятся через актуальный WindowMap; после dispose handle недействителен». Зависит от T030, T020.
- [X] T032 Реализовать `native/ui/edit_events.cpp` и `internal/document/delta.go`: seq/windowGeneration, копия native proposal до выхода, local→DocRange, общий root/history Commit в Go; программная проекция не создаёт новую правку, отказ восстанавливает root; порционные payload без общего 256-МиБ максимума, кредит очереди до ввода. EditDelta: поля «seq, expectedRevision, windowGeneration, localRange, DocRange, insert payloadRef, groupID, origin»; инвариант «Это предложение/подтверждённая транзакция Go; borrowed native данные копируются; от style-only нет правок». Зависит от T031, T014, T019, T020.
- [X] T033 Реализовать ограниченную отрисовку BigFileView в `native/ui/big_file_view.cpp` и `native/ui/big_file_view.h`: до 4 МиБ страницы и 64 КиБ фрагмента, отсутствие полной layout 100 МиБ строки, метки продолжения и отображение исходного номера. Зависит от T030, T024.
- [X] T034 Реализовать `cmd/uniedit/main.go` и `native/ui/application.cpp`: LockOSThread до QApplication, запуск/завершение Qt, обработка panic/исключений на границах; бинарь worker не импортирует Qt. Зависит от T031, T033, T027.
- [X] T035 Определить LexKey/StyleGeneration/Theme и общий каталог JSON/XML/ролей ERROR/WARN/INFO/DEBUG в `internal/highlight/types.go` и `internal/highlight/catalog.go`; XML script/template расширения отключены, никакой загрузки лексера из документа. LexKey: поля «root/source version, lexer/version, properties hash, wordlists hash»; инвариант «Подсветка привязана к исходному документу, не склеенному окну; полный индекс до начала не нужен». StyleGeneration: поля «LexKey, state, pages, lineStates, foldLevels, committedLength, disableReason?»; инвариант «Draft не публикуется как Ready; Disabled сообщает причину и не меняет текст, dirty или историю». Theme: поля «ID/version, language/styleID to role, role to appearance»; инвариант «Общие роли для просмотра и обоих буферов Scintilla; совпадения/выделения отдельные слои». Зависит от T011.
- [X] T036 Добавить эталонные тесты полного и страничного IDocument в `native/tests/lex_equivalence_test.cpp`: одинаковые styles/lineStates/foldLevels, разрез JSON escape/XML CDATA/CRLF, отказ BufferPointer, stale и отмена; тестовый полный буфер только на малых fixtures. Зависит от T035, T009, T023.
- [X] T037 Реализовать `native/lex/paged_document.cpp`, `native/lex/bridge.h` и `internal/lexbridge/abi.go`: IDocument над исходными страницами/дисковыми style/state/fold pages; 32 МиБ RAM суммарно; Lex(0,length,0)→Fold, не придумывать универсальный SaveState. Зависит от T036, T017, T026.
- [X] T038 В `native/tests/edit_latency_test.cpp` и `scripts/scenarios/native_apply.py` проверить только готовые примитивы root/history/projection: Full→Windowed→Full, локальные предложения ввода и глобальный root Commit/undo, cursor/selection через окна, native redraw; профиль нагрузки 64 МиБ не предел продукта. Не требовать будущие пользовательские Save/Find/Replace или полную SC-004 на E0. Зависит от T034, T032, T008.
- [X] T039 В `scripts/scenarios/foundation.py` проверить компоненты: root/история на диске, Full/Windowed/Browse, фрагменты контрольных 1/4 ГиБ/100 МиБ, malformed карты и bounded чтение; на штатном наборе равенство Lexilla, на проблемном безопасный Disabled со статусом. `build/reports/foundation.json` не объявляет end-to-end SC-002–SC-005 выполненными. Зависит от T037, T038, T007, T028.

**Контрольная точка**: Собираются реальные компоненты без поставочных заглушек; проверены владение, координаты, отмена и ограниченные экранные страницы. Полные пользовательские приёмки выполняются в историях.

## Фаза 3. US-01 — обычная работа с текстом (P1)

**Цель**: Привычный редактор Notepad++ с единым дисковым root/history и Full Scintilla до разумного расхода памяти, затем Windowed без потери состояния.

**Независимая проверка**: Обычные действия, Ctrl+A/полный Save/undo через несколько окон, Full→Windowed→Full, курсор/выделение/прокрутка/история сохранены; кодировки/EOL/recovery и ошибки безопасны. FR-001–FR-009, FR-051/053–FR-059/FR-061–FR-062/FR-065; SC-008–SC-010/SC-016 P1.

**Предусловия истории**: общая основа завершена; дополнительно T039. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T040 [P] [US1] Добавить `integration/editor_actions_test.go`: привычные Notepad++ действия, единый Go undo/redo, Ctrl+A/Save/выделение через несколько окон, Full→Windowed→Full с сохранением root/history/cursor/scroll, ReadOnly и отказ до Commit; SC-016 P1.
- [X] T041 [P] [US1] Добавить fault-injection тесты всех исходов storage.md в `integration/save_protocol_test.go`: short write, ENOSPC, Sync/Close, конфликт, ACL/ReplaceFile partial failure, no-clobber и отмена до/после публикации; оригинал/буфер доступны.
- [X] T042 [P] [US1] Добавить controlled-clock/crash тесты base+WAL/Commit/сеанса в `integration/recovery_test.go`: границы каждой транзакции, повреждённая середина/хвост, неизвестная схема и диалог, открытый >5 с.
### Реализация

- [X] T043 [US1] Реализовать codec/EOL/provenance поверх общего root tree в `internal/document/provenance.go`: raw base/add, неизменённые байты, строгая карта UTF-8↔DocPosition; не вводить второе дерево-владельца или native историю. Provenance: поля «rootID, ordered raw base/add ranges, decoded mappings, EOL data, encoding»; инвариант «Неизменённое сохраняется исходными байтами; вставка хранится в add store; нет второго полного RAM-буфера». Зависит от T040, T019.
- [X] T044 [US1] Реализовать автономную base-подготовку и immutable root snapshot в `internal/session/base.go` и `internal/document/snapshot.go`: корректный clone/reflink либо отменяемая потоковая копия с доступным Browse; снимок pin root без чтения полного native буфера, без обязательного индекса. Зависит от T043, T042, T019, T020.
- [X] T045 [US1] Подключить root/history к durability WAL в `internal/session/wal.go`: schema 1, ограниченные кадры ≤1 МиБ и один Commit больших транзакций; before/after roots и history cursor, DurableSeq только после Sync; это единственная история Go, не копия native undo. RecoveryGeneration: поля «schema, documentID, base/add stores, root manifest, history WAL, committedSeq, CRC»; инвариант «База автономна; replay только полного Commit; восстановление не перезаписывает пользовательский файл». Зависит от T044.
- [X] T046 [US1] Реализовать replay/compaction в `internal/session/replay.go` и `internal/session/compact.go`: подтверждённые roots/history и CRC, новый manifest до удаления недостижимого; все roots активной undo/redo истории удерживаются, восстановление отдельно от пользовательского файла. Зависит от T045.
- [X] T047 [US1] Реализовать `internal/session/manifest.go`: schema 1, root/history references, логические позиции и предпочтения буфера, потоковая ресурсная проверка без продуктового лимита размера; unknown major не переписывать, compatible fields сохранять, ошибку элемента локализовать. Session: поля «schema, generation, documents, logical positions, buffer preferences, recovery references»; инвариант «Неизвестная схема не переписывается; повреждение одного элемента не уничтожает другие». Зависит от T046.
- [X] T048 [US1] Реализовать независимый от Qt WAL flusher в `internal/session/protection.go`: Sync 1 с, backpressure при 4 с отставания, до 5 с явная ProtectionFailed; native очередь не теряет событие, ошибка не уничтожает буфер. Зависит от T045.
- [X] T049 [US1] Реализовать потоковую сериализацию всего DocumentRoot в `internal/document/serialize.go`: raw неизменённое и encoded вставки, BOM/mixed EOL, непредставимый символ и stale root до публикации; никогда не сохранять только загруженное окно. Зависит от T043, T041.
- [X] T050 [P] [US1] Реализовать Unix/macOS temp+Sync+rename+directory Sync и no-clobber link нового файла в `internal/platform/save_unix.go`; добавить Btrfs в `internal/source/identity.go` и распознавание в `internal/platform/volume_linux.go`, покрыть `internal/platform/volume_linux_test.go` и реальную безопасную запись/Sync/no-clobber на Btrfs текущего хоста. Сохранить поддержанные права/метаданные; неподдержанный том/ссылка даёт Save As; никаких truncate/fallback. Зависит от T041, T049.
- [X] T051 [P] [US1] Реализовать ReplaceFileW/backup, DACL и no-replace move нового файла в `internal/platform/save_windows.go`; без IGNORE_ACL_ERRORS и слепого retry, разобрать частичные исходы и сохранить участников операции. Зависит от T041, T049.
- [X] T052 [US1] Реализовать state machine сохранения и save manifest в `internal/app/save.go`: Prepared→VersionChecked→Published→Durable, конфликт по наблюдаемой версии/хешу, backup до подтверждения, cancelled-before-publish и durability-uncertain различаются; нет ложного CAS. Зависит от T050, T051, T047.
- [X] T053 [US1] Реализовать Qt оболочку и вкладки в `native/ui/main_window.cpp` и `native/ui/main_window.h`: меню, toolbar, номера, текущая строка, статус encoding/EOL/mode/revision/dirty; закрытие отдельной вкладки не закрывает остальные. Зависит от T040.
- [X] T054 [US1] Реализовать локальные QFileDialog/drag-drop и аргументы `--read-only`, `--`, --help/--version в `native/ui/file_dialog.cpp` и `internal/app/open.go`; одинаковый FileIdentity активирует вкладку, ошибочный аргумент код 2, ошибка GUI 1, штатное закрытие 0. Зависит от T053, T044.
- [X] T055 [US1] Реализовать `internal/app/actions.go` и `native/ui/actions.cpp`: обычные Notepad++ действия, Ctrl+A/копирование/правки/Save/undo/redo для всего root; native undo отключён, всё проходит общей историей/версиями, ReadOnly/кредит очереди/нехватка ресурса до Commit. Зависит от T054, T052, T048.
- [X] T056 [US1] Реализовать `internal/app/mode.go`: Full Scintilla до безопасной оценки памяти, затем Windowed без размера-переключателя; учесть peak и гистерезис, сохранить root/history/cursor/selection/scroll; в недостатке ресурса не терять правки и не очищать undo. Зависит от T055.
- [X] T057 [US1] Реализовать Find Next текущего root в `internal/search/local.go` и `internal/app/find_local.go`: потоковый весь документ независимо от окна/индекса, буферные правки видны, глобальные позиции точны, без скрытого wrap-loop. Зависит от T055.
- [X] T058 [US1] Реализовать `internal/app/replace.go`: потоковая подготовка root/дискового результата на revision R, проверка до единственного Commit и одной группы Go history; Cancel до Commit ничего не меняет, no autosave, native окно не ограничивает область. Зависит от T057.
- [X] T059 [US1] Подключить тему/container styling к `native/ui/editor_styling.cpp`: общие Lexilla-стили исходного root, безопасные порции Full/Windowed; slow/error/resource pressure выключает цвет с причиной в статусе без потери правок/истории, автоповтор не зациклен. Зависит от T053.
- [X] T060 [US1] Реализовать close/shutdown/drain в `internal/app/shutdown.go`: сохранить/отбросить/отменить, WAL+session, остановка всех ролей worker, срок 5 с после диалогов; GUI не ждёт блокирующий Wait/Close. При IOStalled/неустановленной публикации сохранить данные обследования и показать аварийный исход без ложного подтверждения остановки; отказ закрытия возвращает работоспособный документ. Зависит от T047, T048, T052, T055.
### Проверки

- [X] T061 [US1] В `scripts/scenarios/editor.py` и `docs/editor.md` подтвердить US-01/SC-016 P1: кодировки/EOL, полный Save, общий root undo, Full→Windowed→Full, файл больше ОЗУ, привычные клавиши/курсор/выделение, recovery ≤5 с/диалог/IME; контрольные объёмы не считать пределами. Зависит от T056, T058, T059, T060.

**Контрольная точка**: Обычные действия, Ctrl+A/полный Save/undo через несколько окон, Full→Windowed→Full, курсор/выделение/прокрутка/история сохранены; кодировки/EOL/recovery и ошибки безопасны. FR-001–FR-009, FR-051/053–FR-059/FR-061–FR-062/FR-065; SC-008–SC-010/SC-016 P1.

## Фаза 4. US-02 — полный поиск и наборы результатов (P1)

**Цель**: Найти все совпадения в документе/вкладках/каталоге с точными переходами, сохранением наборов и ограниченной памятью.

**Независимая проверка**: Контрольные ERROR в трёх логах, dirty-буфер против диска, регистр/слова/regexp, ≥3 набора, отмена, миллион результатов, 100 точных переходов и экспорт без пропусков. FR-010–FR-021; SC-004–SC-006. Пункты FR-022 перенесены в явный блок P2.

**Предусловия истории**: общая основа завершена; дополнительно T039, T061. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T062 [P] [US2] Добавить `internal/search/matcher_test.go`: literal/Unicode/якоря/нулевые совпадения/captures, нет искусственного максимума числа совпадений; профиль контрпримера R-05, resource admission, TimeLimit/повышение бюджета и подтверждённый префикс.
- [X] T063 [P] [US2] Добавить контрактные тесты дискового набора, immutable payload, CommitBatch/CRC/ENOSPC, stale и полного экспорта в `integration/result_store_test.go`; миллион строк не превращается в RAM-массив. В `integration/export_resume_test.go` проверить протокол ExportCheckpoint из storage.md: Write/Sync/manifest/публикация, сбой/повтор/Cancel, длинная строка и выбор с пропусками, удержание payload после закрытия панели/перезапуска, подменённый temp/поколение и no-clobber; продолженный вывод побайтно равен непрерывному, без дублей.
### Реализация

- [X] T064 [US2] Реализовать SearchRequest/план области в `internal/search/request.go`: current/opened берёт revision snapshot, каталог берёт диск, рекурсивные ссылки не обходятся, ошибки доступа/декодирования дают перечень пропусков. SearchRequest: поля «ID, pattern, literal/regexp, caseMode, wholeWord, scope, root/source versions, regexpCallBudget»; инвариант «Нет предела файла/числа результатов; бюджет одного regexp вызова настраивается и не ограничивает весь поиск». Зависит от T062.
- [X] T065 [US2] Реализовать `internal/search/matcher.go` и `internal/search/regexp.go`: потоковый literal, Go regexp с честной оценкой O(P·n·r), без 8-КиБ/4096/65536 продуктовых cutoff. Материализующий API только при безопасной ресурсной оценке текста/диапазонов/captures; недостаток ресурса явный Incomplete, не успешное усечение. Зависит от T064.
- [X] T066 [US2] Реализовать `internal/search/line_buffer.go`: строки без продуктового максимума, потоковый literal, дисковая подготовка/decode и ресурсная оценка конкретного regexp вызова; не держать полный raw+UTF-8+[]rune, нехватка ресурса regexp не закрывает документ. Зависит от T065.
- [X] T067 [US2] Определить ResultSet/ResultRow/MatchRange и раздельные полноту/актуальность в `internal/result/types.go`; все поля data-model.md, одна запись строки с несколькими совпадениями, нулевые диапазоны продвигаются по кодовой точке. ResultSet: поля «ID, request, versions, completeness, actuality, rows, matches, skippedFiles, storeGeneration»; инвариант «Минимум три набора, без максимума числа строк/совпадений; Incomplete не является Completed». ResultRow: поля «source/root version, sourceLine, DocRange, payloadRef, matchRangesRef»; инвариант «Одна запись на исходную строку со всеми совпадениями; текст доступен после изменения источника». MatchRange: поля «document revision, DocRange, known raw/UTF8 mapping, rune position»; инвариант «Одна версия; нулевое совпадение regexp продвигается по кодовой точке; нет скрытого усечения». Зависит от T063.
- [X] T068 [US2] Реализовать append-only store/payload/page index и проверенный CommitBatch в `internal/result/store.go` и `internal/result/pages.go`: кэш 8 МиБ, порции ≤256 строк/256 КиБ metadata, текст длинной строки на диске, квота/ошибка→Incomplete. Зависит от T067.
- [X] T069 [US2] Реализовать checkpoint/resume в `internal/search/checkpoint.go`: hash запроса/кодировки и обработанного префикса, полная строка+durable batch, проверка O(processed bytes) с прогрессом, изменившийся источник→StaleSource. Checkpoint: поля «queryHash, root/source version, confirmed range, prefix SHA, committed store offset, decoder state»; инвариант «Только подтверждённая строка/порция; при настоящем restart проверяется версия, не после каждой порции живой операции». Зависит от T068, T066.
- [X] T070 [US2] Подключить `internal/search/job.go` и `internal/app/search.go`: вся область без готового индекса и без общего срока поиска, исходные номера считаются в том же проходе; 30 с на один regexp-вызов по настройке, Cancel/TimeLimit ≤1 с, restart только после настоящего сбоя/проверенной границы. Зависит от T069. Проверено: `docs/validation/search-scope.md`.
- [X] T071 [US2] Реализовать виртуальную QAbstractItemModel результата и dock снизу в `native/ui/results_model.cpp` и `native/ui/results_panel.cpp`: группировка по файлам, metadata/фрагменты/подсветка, переключение ≥3 наборов и повтор в новый ID. Зависит от T070. Проверено: `docs/validation/results-panel.md`.
- [X] T072 [US2] Реализовать Find Next/All Current/All Opened/Find in Files и настройки в `native/ui/search_dialog.cpp`; область и источник буфер/диск видны, неподдерживаемый regexp отклонён до старта; обновить `internal/app/find_local.go` для общего matcher. Зависит от T071. Проверено: `docs/validation/search-dialog.md`.
- [X] T073 [US2] Реализовать точный double-click/Enter и stale check в `internal/app/result_navigation.go`; раскрыть скрытое совпадение, выбрать конкретный диапазон, при несовпадении предложить rerun, не перейти молча к другому тексту. Зависит от T072. Проверено: `docs/validation/result-navigation.md`, `docs/validation/result-export.md`, `docs/validation/regexp-replace.md`.
- [X] T074 [US2] Реализовать `internal/result/export.go`, `internal/result/export_checkpoint.go` и `internal/app/export_recovery.go`: весь/выбранный набор без максимума, порядок/пометка неполноты, clipboard по фактическим ресурсам с предложением экспорта. ExportCheckpoint schema 1 по storage.md фиксирует поколение/границу/выбор/формат, temp identity, подтверждённый byte offset/SHA и row/payload cursor; pin metadata/payload, Sync temp перед manifest через 1 МиБ либо 1 с работы. При Cancel/сбое сохранить точку, при restart проверить версию/префикс с прогрессом, удалить только свой неподтверждённый хвост и продолжить без дублей; UI предлагает продолжить/отбросить, поздний I/O не очищается до выхода владельца. Публикация no-clobber с обследованием неопределённого исхода; освобождение pin после успеха/явного отказа. Зависит от T068, T063.
- [X] T075 [US2] Реализовать `internal/app/replace_regexp.go`: $1/${name}/$$, неизвестные группы ошибочны, captures учтены в ресурсной оценке; вся область root на той же revision, один Commit/Go undo, неподтверждённый результат не применяется. Зависит от T065, T072.
### Проверки

- [X] T076 [US2] Провести US-02/SC-004–SC-006 в `scripts/scenarios/search.py` и `scripts/scenarios/export_resume.py`: 1 ГиБ ≤30 с, ровно 1000000 строк, ≥3 набора, 100 переходов, экспорт/отмена/пропуски, весь child RSS и отсутствие ложного Completed. Прервать полный и выбранный экспорт после каждой границы checkpoint/публикации, закрыть панель/перезапустить, продолжить дважды; сверить bytes/номера/порядок/пометку неполноты с непрерывным экспортом, без дублей. Проверить длинную строку, изменённый исходник/подменённый temp, отказ от продолжения и освобождение pin. Зависит от T073, T074, T075. Проверено: `docs/validation/search-acceptance.md`, `build/reports/search.json`, `build/reports/export-resume.json`.

**Контрольная точка**: Контрольные ERROR в трёх логах, dirty-буфер против диска, регистр/слова/regexp, ≥3 набора, отмена, миллион результатов, 100 точных переходов и экспорт без пропусков. FR-010–FR-021; SC-004–SC-006. Пункты FR-022 перенесены в явный блок P2.

## Фаза 5. US-03 — большие журналы и Follow/Tail (P1)

**Цель**: Довести Browse до полноценной навигации по гигабайтным файлам с отзывчивостью, ограниченной памятью и наблюдением хвоста.

**Независимая проверка**: Browse 1/4 ГиБ и строка 100 МиБ как fixtures, не максимум; follow/глобальные позиции, работа без индекса, A/B индексирования и fallback цвета со статусом во всех режимах. FR-023–FR-031/FR-063–FR-064; SC-002–SC-005/013–015.

**Предусловия истории**: общая основа завершена; дополнительно T039, T061, T076. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T077 [P] [US3] Добавить `internal/view/viewport_test.go`: карты root/piece↔native/Qt, Full/Windowed и исходные строки без готового полного индекса, горизонтальные фрагменты/выделение через окна; fixtures 64 МиБ/1/4 ГиБ/100 МиБ не являются максимумами.
- [X] T078 [P] [US3] Добавить тесты Follow Append/Truncated/Replaced/Missing/ReadFailed и неполных UTF-8/UTF-16/CR в `internal/source/follow_test.go` с управляемым временем/ошибками.
### Реализация

- [X] T079 [US3] Реализовать `internal/source/index_job.go` и `internal/source/index_policy.go`: индекс не предусловие, опоры из нужного чтения, фоновое построение уступает UI/поиску; нет отдельного полного prepass; A/B SC-014, при регрессии >5% фон отключается/приостанавливается. Зависит от T077.
- [X] T080 [US3] Реализовать `internal/view/navigation.go` и `native/ui/browse_navigation.cpp`: глобальные DocPosition/selection/Home/End/GoTo и нормализованный scrollbar, все буферы сохраняют привычный смысл; отсутствие полного индекса не блокирует прочие действия. Зависит от T079.
- [X] T081 [US3] Реализовать горизонтальную загрузку фрагмента вокруг позиции/совпадения в `internal/view/horizontal.go`; короткий ReadViewport приоритетнее поиска, строка 100 МиБ не раскладывается целиком и поиск не обрезается. Зависит от T080.
- [X] T082 [US3] Реализовать наблюдение дескриптора и объекта по пути в `internal/source/follow.go`; перенос незавершённых данных, generation на truncate/replace, разные события missing/error, явное выключение и отдельная автопрокрутка. Зависит от T078.
- [X] T083 [US3] Подключить `internal/app/browse.go` и `native/ui/browse_toolbar.cpp`: Browse доступен при подготовке Edit, обычные действия без ожидания индекса; ресурсные/режимные состояния понятны, окно/цвет не создают ограничения общего размера. Зависит от T081, T082.
- [X] T084 [US3] Реализовать `internal/view/copy.go`: логическое выделение через окна/фрагменты, копирование всего допустимого диапазона без фиксированных 16 МиБ; фактическое ограничение clipboard объяснить и предложить потоковый экспорт без усечения. Зависит от T080.
- [X] T085 [US3] Реализовать `internal/highlight/browse.go` и `native/ui/browse_styling.cpp`: общий стиль исходного root, при slow/error/resource pressure выключать цвет с причиной в статусе в Browse так же, как в Full/Windowed; никакого блокирования текста/поиска/фильтров и auto-loop. Зависит от T083.
### Проверки

- [X] T086 [US3] В `scripts/scenarios/browse.py`, `scripts/scenarios/indexing.py` и `scripts/scenarios/color_fallback.py` проверить SC-002/003/005/013/014/015: Browse 1/4 ГиБ ≤512 МиБ, ≥5 A/B пар индекс/no-index, медиана регрессии ≤5% либо фон отключён; fallback цвета в трёх режимах, текст/правки доступны, сообщение статуса, no retry loop. Зависит от T085, T084.

**Контрольная точка**: Browse 1/4 ГиБ и строка 100 МиБ как fixtures, не максимум; follow/глобальные позиции, работа без индекса, A/B индексирования и fallback цвета со статусом во всех режимах. FR-023–FR-031/FR-063–FR-064; SC-002–SC-005/013–015.

## Фаза 6. US-06 — фильтры и виртуальные представления (P1)

**Цель**: Недеструктивно показывать подмножество исходных строк, контекст и исключения; GUI-операции готовят общие действия для US-04.

**Независимая проверка**: Через GUI: ERROR→контекст 3→второй фильтр→исключение→полный сброс; исходные номера и переходы сохранены, пустой вид не пустой документ, контрольные суммы/dirty/undo не меняются. FR-035–FR-039; SC-005/007.

**Предусловия истории**: общая основа завершена; дополнительно T039, T061, T076, T086. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T087 [P] [US6] Добавить property-тесты All/None/Bitmap/rank/select и worst-case чередования 4 млрд строк в `internal/view/visibility_test.go`; дисковый объём/кэш ограничены, номера uint64, границы контекста не переполняются.
- [X] T088 [P] [US6] Добавить недеструктивные сценарии пустого вида, пересечения контекста, скрытого совпадения, копирования и отказа редактировать скрытый диапазон в `integration/filter_view_test.go`; проверить хеш/dirty/native буфер.
### Реализация

- [X] T089 [US6] Реализовать `internal/view/filter.go`: пересечение ONLY на полном root, любой допустимый неотрицательный CONTEXT без фиксированного 10000, контекст затем исключения; состояние/версия явны, ресурсы ограничивают рабочую порцию, не область документа. FilterChain: поля «ID, revision, predicates[], contextN, manualExcluded, state, visibilityGeneration»; инвариант «ONLY пересекает опорные условия; контекст затем, исключения последними; размер контекста не имеет продуктового максимума». Зависит от T087.
- [X] T090 [US6] Реализовать страничный visibility store/rank-select в `internal/view/visibility.go` и `internal/view/rank.go`: страница 65536 строк, bitmap 8 КиБ, кэш 8 МиБ, flags для all/none; не держать массив на весь файл. VisibilityPage: поля «generation, firstSourceLine, count, All/None/Bitmap, visibleCount, prefixVisibleCount»; инвариант «Битовые страницы на диске; кэш ограничен; rank/select возвращает исходную строку, а не индекс экрана». Зависит от T089.
- [X] T091 [US6] Реализовать bounded filter job/context/manual exclusions в `internal/view/filter_job.go`: отмена, прогресс, дисковая квота и контрольные границы той же версии; повтор не размножает эффекты. Зависит от T090.
- [X] T092 [US6] Подключить bounded проекции (Scintilla Windowed для NativeDocument, BigFileView для Browse) через `internal/app/filter.go`: исходные line IDs, сохранённый native буфер, полное восстановление RESET, stale rebuild на правке; диапазон со скрытым не меняется молча. Зависит от T091, T088.
- [X] T093 [US6] Реализовать GUI-действия ONLY/context/exclude/reset в `native/ui/filter_panel.cpp`: контекст не дублируется, empty view объяснён, один reset возвращает полный документ; общие action IDs для командной строки. Зависит от T092.
- [X] T094 [US6] Реализовать `internal/view/selection.go`: видимое выделение/копирование и скрытые совпадения через DocRange; правка всего однозначного диапазона через общий root/history независимо от native окна, скрытое не включается молча. Зависит от T092.
### Проверки

- [X] T095 [US6] В `scripts/scenarios/filters.py` проверить исходный сценарий US-06 на малом файле и 1/4 ГиБ, пустой/краевой/чередующийся вид, память ≤512 МиБ, cancel ≤1 с и неизменность bytes/dirty/undo. Зависит от T093, T094.

**Контрольная точка**: Через GUI: ERROR→контекст 3→второй фильтр→исключение→полный сброс; исходные номера и переходы сохранены, пустой вид не пустой документ, контрольные суммы/dirty/undo не меняются. FR-035–FR-039; SC-005/007.

## Фаза 7. US-04 — командная строка ISPF (P1)

**Цель**: Дать необязательное Command ===> с историей/дополнением и всеми основными командами поверх общих действий.

**Независимая проверка**: Только клавиатурой FIND, CHANGE/ALL, LOCATE, EXCLUDE, RESET EXCLUDED, COLS, ONLY и CONTEXT; равенство GUI, один undo для изменения, ошибка/ReadOnly не даёт частичного эффекта. FR-032–FR-034/FR-037.

**Предусловия истории**: общая основа завершена; дополнительно T039, T061, T076, T086, T095. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T096 [P] [US4] Добавить table/fuzz тесты `internal/command/parser_test.go`: регистр/кавычки/escape/лишние аргументы, uint overflow, отрицательный CONTEXT, ресурсный отказ подготовки без продуктового ограничения длины команды/контекста; никакого shell.
- [X] T097 [P] [US4] Добавить контрактные тесты GUI↔команда, scope включая скрытые строки, ошибочного набора и ReadOnly в `integration/command_actions_test.go`; файл/вид/история не меняются при отклонении.
### Реализация

- [X] T098 [US4] Реализовать лексер/парсер и типизированные команды в `internal/command/parser.go` и `internal/command/types.go`; только допустимые формы P1 и безопасная позиция ошибки аргумента. Зависит от T096.
- [X] T099 [US4] Подключить FIND/CHANGE/LOCATE/COLS и фильтры к общим app actions в `internal/app/command.go`; полная область CHANGE ALL видна, LOCATE с 1/за концом ошибка, zero/overflow отклоняется до выполнения. Зависит от T098, T097.
- [X] T100 [US4] Реализовать историю сеанса, дополнение и включение/скрытие в `internal/command/history.go` и `native/ui/command_bar.cpp`; Enter/стрелки/Tab и платформенный shortcut, запросы не сохраняются в лог/между сеансами. Зависит от T099.
### Проверки

- [X] T101 [US4] В `scripts/scenarios/commands.py` выполнить полный сценарий US-04, включая regex-режим только явного общего диалога, quoted аргументы, сброс всех фильтров и отмену массовой замены одной группой. Зависит от T100.

**Контрольная точка**: Только клавиатурой FIND, CHANGE/ALL, LOCATE, EXCLUDE, RESET EXCLUDED, COLS, ONLY и CONTEXT; равенство GUI, один undo для изменения, ошибка/ReadOnly не даёт частичного эффекта. FR-032–FR-034/FR-037.

## Фаза 8. US-07 — JSON и JSON Lines (P1)

**Цель**: Проверять, форматировать, сворачивать и искать ключи/значения без потери порядка, дублей и числовой точности.

**Независимая проверка**: Корректный/ошибочный JSON и JSONL с ошибкой записи: точная позиция, отменяемый формат без автосохранения, одна запись JSONL на строку, ключи/значения и подсветка согласованы. FR-044–FR-046/FR-049; SC-009/012.

**Предусловия истории**: общая основа завершена; дополнительно T039, T061. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T102 [P] [US7] Добавить `internal/structured/json_test.go`: дубли/порядок/точность чисел/escapes/JSONL, включая две пустые строки перед ошибочной записью: исходная строка 3, не запись 1; без фиксированных 64/256 МиБ входа/выхода. Большие результаты готовятся на диске, ресурсная оценка и отмена до общего Commit.
- [X] T103 [P] [US7] Добавить `native/tests/json_styles_test.cpp`: штатное равенство стилей/Fold/lineState Full/Windowed/Browse и контекст через окна; патологический slow/huge токен допускает Disabled с причиной, не блокирует текст/правки/поиск и не теряет историю.
### Реализация

- [X] T104 [US7] Реализовать лексическую JSON-проверку и исходные позиции в `internal/structured/json_validate.go`; не преобразовывать в map/float и не маскировать дубли как потерянные поля. Зависит от T102.
- [X] T105 [US7] Реализовать `internal/structured/json_format.go` и `internal/structured/jsonl.go`: потоковые lexemes, порядок/дубли/точность, одна запись JSONL на строку; размер входа/результата без продуктового максимума, дисковая подготовка и cancel до Commit. Зависит от T104.
- [X] T106 [US7] Реализовать различение ключей/значений и исходные ranges в `internal/structured/json_query.go`; поиск текущей revision, folds не изменяют текст и не требуют дерева P2. Зависит от T104.
- [X] T107 [US7] Подключить `internal/app/json.go` и `native/ui/json_actions.cpp`: root job/validate/format/query, одна группа общей Go истории; revision/ресурс до Commit, полный документ независимо от окна, ошибки/позиции точны, цвет можно отключить со статусом. Зависит от T105, T106, T103.
### Проверки

- [X] T108 [US7] В `scripts/scenarios/json.py` проверить US-07/SC-012, format→undo побайтно, ошибки/границы/лимиты, JSONL с пустыми строками и исходным номером ошибки 3, доступность текста при неготовой подсветке и равенство стилей двух режимов. Зависит от T107.

**Контрольная точка**: Корректный/ошибочный JSON и JSONL с ошибкой записи: точная позиция, отменяемый формат без автосохранения, одна запись JSONL на строку, ключи/значения и подсветка согласованы. FR-044–FR-046/FR-049; SC-009/012.

## Фаза 9. US-08 — XML (P1)

**Цель**: Структурно проверять XML с namespace и безопасно форматировать; внешние сущности не читают файлы/сеть.

**Независимая проверка**: Namespace/mixed/xml:space/CDATA/PI/comments: безопасный результат либо объяснённый отказ без изменения текста; ошибки имеют исходную позицию, fold/search доступны. FR-047–FR-049; SC-009/011/012.

**Предусловия истории**: общая основа завершена; дополнительно T039, T061. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T109 [P] [US8] Добавить namespace, undeclared prefix, mixed content/xml:space, DTD/XXE, большие токены, отмену и лимиты в `internal/structured/xml_test.go`; проверять сохранение CharData/CDATA/PI/comments и отсутствие внешнего доступа.
- [X] T110 [P] [US8] Добавить `native/tests/xml_styles_test.cpp`: равенство штатных стилей Full/Windowed/Browse, многолинейный контекст через страницы и отключение цвета при slow/error/memory pressure; состояние видно в статусе, XML данные не усечены.
### Реализация

- [X] T111 [US8] Реализовать XML structural/namespace validator в `internal/structured/xml_validate.go`; encoding/xml плюс явный стек namespace, DTD/external entities отклоняются, глубина/размер и исходные позиции проверяются. Зависит от T109.
- [X] T112 [US8] Реализовать консервативный formatter в `internal/structured/xml_format.go`: исходные значимые диапазоны/префиксы сохранены, менять только допустимые разделители разметки/вне корня; неоднозначный pretty-indent отклонить с причиной. Зависит от T111.
- [X] T113 [US8] Реализовать поиск XML текста/атрибутов и привязку fold/ошибок к текущей revision в `internal/structured/xml_query.go`; XSD и XPath не добавлять в P1. Зависит от T111.
- [X] T114 [US8] Подключить `internal/app/xml.go` и `native/ui/xml_actions.cpp`: root jobs, безопасный формат/отказ, одна группа Go истории, no autosave; нет размера файла для запрета редактирования, цвет отключается независимо от XML validation. Зависит от T112, T113, T110.
### Проверки

- [X] T115 [US8] В `scripts/scenarios/xml.py` подтвердить US-08/SC-011/012: semantic preservation/безопасный отказ, format+undo, namespace/XXE, равенство подсветки и отзывчивый worker; отметить всю P1-функциональность готовой только после общих финальных проверок. Зависит от T114.

**Контрольная точка**: Namespace/mixed/xml:space/CDATA/PI/comments: безопасный результат либо объяснённый отказ без изменения текста; ошибки имеют исходную позицию, fold/search доступны. FR-047–FR-049; SC-009/011/012.

## Фаза 10. US-05 — строковые команды (P2)

**Цель**: Выполнять массовые операции над исходными строками и диапазонами через поле слева от номера строки.

**Независимая проверка**: Каждая I/D/R/DD/CC/MM/A/B/X/XX работает на контрольном тексте; конфликтующий/непарный набор ничего не меняет, изменение отменяется одной группой, X/XX работают при чтении. FR-040–FR-043.

**Предусловия истории**: общая основа завершена; дополнительно T101, T095. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T116 [P] [US5] Добавить table/property тесты counts/парных меток/целей/пересечений/скрытых строк и all-or-nothing в `internal/command/line_plan_test.go`; цель внутри переноса, непарная граница и выход за исходный конец отклоняют весь набор. Проверить переполнение вычисляемых длин и нехватку ресурсов до Commit без изменения root/history; допустимый результат больше контрольного fixture не отклоняется по фиксированному максимуму.
- [X] T117 [P] [US5] Добавить native и интеграционные сценарии undo/read-only/gutter/обычного курсора в `native/tests/line_commands_test.cpp` и `integration/line_commands_test.go`; display-only не создаёт edit delta.
### Реализация

- [X] T118 [US5] Реализовать line parser/planner в `internal/command/line_plan.go`: положительные counts, включительные исходные диапазоны, единая предварительная валидация, проверяемая арифметика длины/координат без переполнения и оценка фактически доступной памяти/диска до Commit. Фиксированного максимума итогового документа нет; ресурсный отказ сохраняет root/history. Зависит от T116.
- [X] T119 [US5] Реализовать ввод меток/Enter и исходное сопоставление в `native/ui/line_command_gutter.cpp`; поле Scintilla/BigFileView работает через общий action dispatcher, не локальные номера экрана. Зависит от T118, T117.
- [X] T120 [US5] Реализовать `internal/app/line_commands.go`: I/D/R/DD/CC/MM/A/B на глобальных DocRanges, X/XX — видимость; один подготовленный root Commit и группа Go history, весь набор проверяется до изменения, область не ограничена рабочим окном. Зависит от T119.
### Проверки

- [X] T121 [US5] В `scripts/scenarios/line_commands.py` проверить формы US-05 и SC-016 P2: диапазоны через несколько окон, Full→Windowed→Full, тот же результат/курсор/история и весь сохранённый файл; ошибки/ReadOnly/скрытое не дают частичного изменения. Зависит от T120.

**Контрольная точка**: Каждая I/D/R/DD/CC/MM/A/B/X/XX работает на контрольном тексте; конфликтующий/непарный набор ничего не меняет, изменение отменяется одной группой, X/XX работают при чтении. FR-040–FR-043.

## Фаза 11. US-09 — профили и расширенные панели (P2)

**Цель**: Настроить Classic/ISPF Enhanced и клавиши, добавить P2-средства исследования результатов без изменения документов.

**Независимая проверка**: Переключить профиль с dirty-текстом/фильтром/набором, переназначить конфликтующее сочетание, перезапустить; документы/undo неизменны. Дополнительно сценарий US-02 P2: соседи/фильтр готовой выдачи без повторного поиска. FR-052 и FR-022.

**Предусловия истории**: общая основа завершена; дополнительно T061, T076, T121. Внутренние зависимости указаны в задачах.

FR-022 относится к расширению сценария US-02, но выполняется здесь как общая настройка панели P2, чтобы не включать её в обязательный объём P1. Проверка US-02 P2 сохранена в задачах этой фазы.

### Проверки

- [X] T122 [P] [US9] Добавить тесты сохранения/переключения профиля и конфликтов shortcut ОС в `internal/app/profile_test.go` и `native/tests/profiles_test.cpp`; document/revision/undo/filter/results не меняются.
- [X] T123 [P] [US9] Добавить контракты P2-соседей/фильтра готового набора в `internal/result/derived_test.go`: исходный набор неизменён, номер/версия сохранены, источник не пересканируется; устаревшие соседи не приписываются старой версии.
### Реализация

- [X] T124 [US9] Реализовать Profile, classic/enhanced UI и настройки shortcut в `internal/app/profile.go` и `internal/session/profile.go`; schema 1, конфликты объяснить до применения и сохранить рабочую конфигурацию. Profile (P2): поля «name, panels, shortcuts, conflict policy»; инвариант «Профиль не владеет текстом; переключение сохраняет состояние документа/истории». Зависит от T122.
- [X] T125 [US9] Подключить меню/панели/клавиши к профилям в `native/ui/profile_settings.cpp`; показ командной строки/строкового поля и dock-параметры не меняют функциональные контракты. Зависит от T124.
- [X] T126 [US9] Реализовать P2 derived result views/context в `internal/result/derived.go`: исходный store/read-only relation, видимый фильтр выдачи, соседи только проверенной версии либо явный stale/недоступность; FR-022, не новый поиск. Зависит от T123.
- [X] T127 [US9] Подключить переключатели соседей/фильтра и derived-набор к `native/ui/result_options.cpp`; отдельное обозначение выдачи, копирование сохраняет исходные номера и состояние неполноты. Зависит от T126, T125.
### Проверки

- [X] T128 [US9] В `scripts/scenarios/profiles.py` подтвердить US-09 и P2-сценарий US-02: profile switch/restore, conflicts, неизменность документа/исходного набора и отсутствие source rescan для фильтра выдачи. Зависит от T127.

**Контрольная точка**: Переключить профиль с dirty-текстом/фильтром/набором, переназначить конфликтующее сочетание, перезапустить; документы/undo неизменны. Дополнительно сценарий US-02 P2: соседи/фильтр готовой выдачи без повторного поиска. FR-052 и FR-022.

## Фаза 12. US-10 — деревья, пути и XPath (P2)

**Цель**: Исследовать текущую структуру JSON/XML, синхронизировать дерево/текст и выполнять безопасный XPath.

**Независимая проверка**: Узлы/пути совпадают с исходными диапазонами текущей revision, дубли JSON однозначны; XPath с namespace даёт контрольную выборку, неверный/устаревший результат не меняет документ. FR-050.

**Предусловия истории**: общая основа завершена; дополнительно T108, T115. Внутренние зависимости указаны в задачах.

### Проверки

- [X] T129 [P] [US10] Добавить дубли JSON, namespace XML, исходные spans, stale и отмену дерева в `internal/structured/tree_test.go`; parent/child/ordinal и UTF-8/raw ranges проверять до навигации.
- [X] T130 [P] [US10] Добавить контрактные XPath 1.0 запросы/namespace/ошибки/лимиты и запрет внешних/пользовательских функций в `internal/structured/xpath_test.go`; проверить ожидаемые узлы и отсутствие доступа к файлам/сети.
### Реализация

- [X] T131 [US10] Реализовать `internal/structured/tree.go`: ленивая/дисковая StructureNode модель над root, исходные диапазоны/дубли/URI, без фиксированного размера входа; ресурсная оценка, отмена и независимость открытия/правок от готового дерева. StructureNode (P2): поля «kind, parent/children, ordinal, name/namespace, DocRange, revision»; инвариант «Дубли JSON сохраняют ordinal; namespace URI отдельно от prefix; дерево постранично и связано с текущим root». Зависит от T129.
- [X] T132 [US10] Реализовать однозначный путь JSON с индексом дубликата и XML expanded-name/ordinal путь в `internal/structured/path.go`; tree↔text сопоставление только той же revision. Зависит от T131.
- [X] T133 [US10] Добавить antchfx/xpath 1.3.9 в `go.mod`/`go.sum` и NodeNavigator в `internal/structured/xpath.go`; CompileWithNS с ошибкой, allowlist XPath 1.0, без MustCompile/user extensions и внешних функций, выполнение в ограниченном worker. Зависит от T131, T130.
- [X] T134 [US10] Реализовать ленивую Qt-модель дерева/выбор результата/копирование пути в `native/ui/structure_model.cpp` и `internal/app/structure.go`; не создавать весь DOM в Qt и не применять stale узел. Зависит от T132, T133.
### Проверки

- [X] T135 [US10] В `scripts/scenarios/structure.py` проверить US-10: двусторонняя навигация, дубли/namespace, XPath accuracy, cancel/resource limits и отсутствие изменений bytes/dirty/history. Зависит от T134.

**Контрольная точка**: Узлы/пути совпадают с исходными диапазонами текущей revision, дубли JSON однозначны; XPath с namespace даёт контрольную выборку, неверный/устаревший результат не меняет документ. FR-050.

## Фаза 13. Общие проверки, документация и поставка

**Цель**: Подтвердить критерии готовности всего выбранного объёма на текущем хосте и безопасный откат; подготовить P1 без обязательного выполнения P2 и без отдельных стендов других ОС.

**Независимая проверка**: Все применимые FR/SC подтверждены отчётами на текущем хосте; тесты/документация/совместимость/производительность/восстановление проверены, нет поставочных заглушек. Незапущенное не выдаётся за успех.

- [X] T136 В `scripts/check.py` объединить build/env, go test ./..., go vet ./..., Staticcheck 0.8.2, go test -race ./..., fuzz malformed IPC/WAL/индексов и Qt Test/ASan/UBSan; сохранить `build/reports/quality.json`, не подменять C++ проверку Go race. Зависит от T061, T076, T086, T095, T101, T108, T115.
- [X] T137 [P] Расширить `scripts/scenarios/resilience.py` на все границы save/WAL/cache/worker/style manifest, ENOSPC/short writes/Sync/Close, crash во время native apply/rollback, recovery ≤5 с и неизвестные схемы. Проверить I/O deadlines/IOStalled/запрет новых обращений, лимиты всех процессов/дескрипторов и отсутствие ложной отмены; зависший процесс/неподтверждённый исход — FAIL профиля. Проверить экспорт после сбоя/повтора checkpoint/публикации на Btrfs текущего хоста и контрактные исходы NTFS/ext4/APFS; сохранить фактические исходы без потери подтверждённых данных. Зависит от T061, T076, T086, T095, T101, T108, T115.
- [X] T138 [P] В `scripts/scenarios/performance.py` и `scripts/profile-regexp.py` подтвердить SC-002–SC-006/013–016: R-05 O(P·n·r) и budget одного вызова, нет общего cutoff/лимита результатов; paired A/B индексов, отключение цвета во всех режимах, Full/Windowed UX parity, Browse RSS ≤512 МиБ; зафиксировать все пробы/конфигурации/численные результаты. Зависит от T061, T076, T086, T095, T101, T108, T115.
- [X] T139 [P] Реализовать `scripts/scenarios/offline_security.py` и `integration/privacy_test.go`: сеть выключена/системные обращения наблюдаемы, нет XXE/shell/dynamic plugins, защита state/tmp/backup, журналы/метрики без текста/поисковых строк/секретов; содержимое тестовых fixtures синтетическое. Зависит от T061, T076, T086, T095, T101, T108, T115.
- [X] T140 [P] Описать протокол и записать результаты SC-001 в `docs/validation/usability.md`: ≥4 из 5 пользователей Notepad++ выполняют пять основных действий за ≤10 минут без освоения ISPF; анонимные результаты, отсутствие участников отмечается незапущенной проверкой. Зависит от T061, T076, T086, T095, T101, T108, T115.
  Согласовано 2026-11-09: участников нет, проверка **NOT_RUN**; протокол и причина записаны в `docs/validation/usability.md`, SC-001 не подтверждён. Протокол и согласованный статус оформлены; выполнение T140 не подтверждает SC-001.
- [X] T141 Реализовать `scripts/package.py`, `packaging/windows/package.ps1`, `packaging/linux/package.sh` и `packaging/macos/package.sh`: оба бинаря, динамический Qt/plugins, Core5Compat patch, Scintilla/Lexilla/лицензии, контроль хешей и состава; подпись только настроенными ключами без секретов в Git. Зависит от T136.
  Linux: `package.json` PASS, 441 файл, manifest SHA-256; шесть standalone CLI/Qt запусков без SDK-окружения PASS (`package-standalone.json`). Подпись NOT_CONFIGURED. Нативная упаковка Windows/macOS NOT_RUN; контракты и границы — T143/T144.
- [X] T142 [P] Пройти native/установочные сценарии Linux на текущем хосте в доступном оконном окружении и автономный запуск; записать `docs/validation/linux.md`: Qt диалоги/clipboard/drag-drop/IME, пути/права/Btrfs, resource limits и отсутствие оставшихся worker/дескрипторов; указать фактические версии и отчёты без требования другого дистрибутива или второго display backend. Зависит от T141, T137, T138, T139.
- [X] T143 [P] На текущем хосте проверить контракты Windows и описать `docs/validation/windows.md`: единый Qt/CGO MinGW kit, упаковка, ACL/ReplaceFile/sharing, modal dialog WAL, клавиши/IME/права/Unicode paths; приложить результаты доступных контрактных тестов и явно указать неподтверждённые нативные свойства. Нативный запуск Windows не обязателен, его отсутствие не блокирует P1; документирование не означает PASS запуска. Зависит от T141, T137, T138, T139.
- [X] T144 [P] На текущем хосте проверить контракты macOS и описать `docs/validation/macos.md`: main thread, bundle/Qt frameworks, меню/диалоги/IME/clipboard, Sync/права/Unicode paths и offline поведение; приложить результаты доступных контрактных тестов и явно указать неподтверждённые нативные свойства. Отдельный хост macOS и матрица архитектур не обязательны и не блокируют P1; документирование не означает PASS запуска. Зависит от T141, T137, T138, T139.
- [X] T145 Обновить `README.md`, `docs/operations.md` и `specs/001-uniedit-editor/quickstart.md` фактическими командами сборки/запуска, лимитами, ошибками, диагностикой, очисткой кэша, сохранением recovery и безопасным откатом; примеры проверены, комментарии/документация на русском. Зависит от T141, T137, T138, T139.
- [X] T146 Составить `docs/validation/p1.md`: все P1 FR-001–FR-065 по границам spec, SC-001–SC-016 только в части P1, конституция 3.1.0, full/windowed/индекс/color fallback, реальные отчёты и откат; profile/строковые подпункты P2 не требуются. Зависит от T142, T143, T144, T145, T140.
- [X] T147 В `docs/validation/p2.md` подтвердить общую регрессию и P2 подпункты SC-007/016: профили, глобальные строковые команды, дерево/XPath и режимы/окна без потери истории; отсутствие отчёта не является PASS, маршрут P1 не требует этой задачи. Зависит от T146, T121, T128, T135.

**Контрольная точка**: Все применимые FR/SC подтверждены отчётами на текущем хосте; тесты/документация/совместимость/производительность/восстановление проверены, нет поставочных заглушек. Незапущенное не выдаётся за успех.

## Фаза 14. Оформление IBM 3270 / greenscreen

- [X] T148 Встроить официальный IBM 3270 Regular с русским алфавитом, лицензией и provenance/SHA-256; ресурс не требует установки шрифта и сети. Включить его в проверку состава исходников и лицензии пакета.
- [X] T149 Применить единые 3270 шрифт/палитру к Qt оболочке, Full/Windowed Scintilla, Browse, панелям, выделению и диалогам; обеспечить читаемую кириллицу, прямоугольные поля, блочный курсор и сохранение semantic ролей подсветки. Удалить дублирующие панели действий и декоративную полосу, сохранив основное меню/сочетания/командное поле. Зависит от T148.
- [X] T150 Проверить реальный рендер кириллицы/моноширинность, одинаковое оформление режимов, сохранение текста/навигации/истории существующей регрессией; сохранить screenshots и результаты в docs/validation/terminal-theme.md. Зависит от T149.
- [X] T151 Собрать оба бинаря и новый пакет, выполнить обязательный quality gate и оконную проверку текущего хоста; обновить инструкции/сводки с фактическими результатами оформления. Зависит от T150.

## Фаза 15. Открытие любых файлов

**Цель**: Открывать любой файл, включая двоичный: управляющие символы показывать мнемониками, недопустимые байты — блоками xHH, неизменённые байты сохранять побайтно, без замены на U+FFFD.

**Независимая проверка**: Двоичные файлы и файлы с недопустимыми последовательностями UTF-8, Windows-1251 и UTF-16 открываются и без правок сохраняются с тем же SHA-256; правка не меняет нетронутые байты, перезапись UTF-16 восстанавливает исходные байты; копирование диапазона с недопустимыми байтами отклоняется; поиск по каталогу обрабатывает двоичные файлы, экспорт пишет байты проекции. FR-002, FR-005, FR-007, FR-008, FR-012, FR-013, FR-019, FR-021.

- [X] T152 Реализовать UTF-8-проекцию без потерь по research.md R-04 в `internal/source/codec.go` и новом `internal/source/projection.go`: DecodedRune.Invalid/Unit, Len/AppendUTF8; Decoder выдаёт недопустимые единицы UTF-8/UTF-16/legacy вместо отказа, UTF8Offset растёт на длину проекции, RestoreDecoder допускает нечётный offset UTF-16 только без переноса после конечного байта; NextUnit/UnitBoundary с обратным шагом ≤3 байта; Encoder восстанавливает исходные байты, разорванная тройка, данные после нечётного байта и незавершённая тройка при final дают ErrUnrepresentable. Перевести CheckPieceBoundary в `internal/source/boundary.go` на границы единиц, ReadRootUTF8 в `internal/source/utf8_stream.go` и проекции `internal/source/root_reader.go`, `internal/source/root_utf8_reader.go`, `internal/source/root_mapping.go`, `internal/source/file_utf8_reader.go`, `internal/source/file_utf8_mapping.go`, `internal/source/follow.go` на Len/AppendUTF8; `internal/source/serialize.go` — raw-путь без отказа, недопустимая единица при перекодировании даёт ErrUnrepresentable. Тесты: TestDecoderProjectsInvalidUnits с побайтной нарезкой и Checkpoint/RestoreDecoder, FuzzDecoderProjection, TestEncoderRestoresProjection, новый `internal/source/projection_test.go` (100 КиБ байтов продолжения, тройки на границах порций) и обновлённые тесты границ, корневых проекций, follow и сериализации; `go test ./internal/source/... -count=1`, `go vet ./internal/source/...`.
- [X] T153 Перевести `internal/view` и `internal/search` на проекцию: `internal/view/viewport.go` без utf8.Valid, raw-ширина через NextUnit, Position внутри единицы даёт ErrInvalidEncoding; `internal/view/reader.go` и `internal/view/root_reader.go` — Len/AppendUTF8; `internal/view/copy.go` — MeasureCopy потоковым UTF8Validator с отказом на недопустимых байтах; `internal/view/navigation.go` — выравнивание через UnitBoundary, шаг через младший суррогат только после старшего, нечётный байт UTF-16 и конец как границы; `internal/view/selection.go` — перенос ≤2 байтов между порциями. В `internal/search/coordinates.go` заменить RuneBytes на UnitAt с привязкой regexp-границ наружу; `internal/search/utf8_file_lines.go` — без строгого быстрого пути, разрез по UnitBoundary без зацикливания на серии байтов продолжения; `internal/search/local.go`, `internal/search/line_buffer.go`, `internal/search/regexp.go` и `internal/search/matcher.go` без проверок utf8.Valid; буквальный образец, включая U+FFFD, не совпадает с недопустимой единицей. Тесты viewport/copy/навигации/selection и local/utf8_file_lines/coordinates/line_buffer, включая серию байтов продолжения с t.Deadline; `go test ./internal/view/... ./internal/search/... -count=1`. Зависит от T152.
- [X] T154 Передать байты проекции в результаты: `internal/result/preview.go` и `internal/result/export.go` режут по UnitBoundary(UTF-8) без utf8.Valid, text-v1 и file-text-v1 пишут payload без изменений; `internal/ui/qt/results.go` — без utf8.Valid(row.Text), границы диапазонов через UnitBoundary; `internal/app/export_recovery.go` — UTF8Validator в проходе измерения, ErrInvalidEncoding до ClipboardBegin без перехода к экспорту. Тесты: новый `internal/result/export_bytes_test.go` (точные байты для строк ff, e2 82, ed a0 80; строка >64 КиБ режется на границах единиц, конкатенация равна входу), новый `internal/result/preview_test.go`, страница результатов с недопустимыми байтами в `internal/ui/qt`; `go test ./internal/result/... ./internal/ui/qt/... -count=1`. Зависит от T152.
- [X] T155 Подключить проекцию в `internal/app` и `internal/ui/qt/abi.go`: удалить отказ UTF-32 в `internal/app/open_page.go` (FF FE 00 00 — UTF-16 LE с BOM, 00 00 FE FF — UTF-8) и отказ неполного конца в `internal/app/browse.go`; сообщения ErrBOM, ErrInvalidEncoding, ErrUnrepresentable, правки внутри единицы и нечётного байта UTF-16 в `internal/app/desktop.go`; в `internal/app/desktop_editor.go` привязка позиций при capture, отказ правки внутри единицы, pageLocal через NextUnit и Resolve(1) на границе кусков UTF-8; selectBrowse с привязкой в `internal/app/browse_navigation.go`, seamInside в `internal/app/actions_view.go`, правило нечётного байта UTF-16 до PrepareTransaction в `internal/app/actions.go`, Len в `internal/app/line_index.go`, разрез по UnitBoundary в `internal/app/replace.go` и `internal/app/replace_regexp.go`; убрать utf8.Valid в `internal/ui/qt/abi.go`. Структурные JSON/XML-операции остаются строгими. Тесты: оба префикса UTF-32, capture и правка внутри тройки, нечётный байт UTF-16, граница кусков E2|82 AC, ReplaceAll восстанавливает байты UTF-8/CP1251/UTF-16, ограниченная память pending, тексты сообщений, PrepareEdit с неполным концом; `go test ./internal/app/... -count=1`. Зависит от T153, T154.
- [X] T156 [P] Добавить `native/ui/byte_display.h` и `native/ui/byte_display.cpp` с регистрацией в `native/ui/ui.pro`: displayBytes и unitStart с классификацией по правилам Go, мнемоники C0/C1 по таблицам Scintilla со ссылкой на источник, блоки xHH и карта «байт → индекс UTF-16». Подключить модуль к `native/ui/big_file_view.cpp`, `native/ui/results_model.cpp` и делегату `native/ui/results_panel.cpp`; удалить проверки UTF-8 и feedUTF8 из `native/ui/scintilla_view.cpp`; в Editor::dropEvent отклонять внутреннее перетаскивание с недопустимыми байтами. Тесты: новый `native/tests/byte_display_test.cpp`, `native/tests/projection_test.cpp` (приём eda080, f09f, 9880, ff; представления NUL, ESC, xE2 вида Blob; SET_SELECTION между недопустимыми байтами), `native/tests/big_file_view_test.cpp`, `native/tests/results_test.cpp`, `native/tests/edit_events_test.cpp`. Зависит от T152.
- [X] T157 [P] Перевести подсветку на проекцию в `native/lex/paged_document.cpp` и `native/lex/paged_document.h`: без проверки UTF-8 в scan и finishIndex, GetCharacterAndWidth по UTF8Classify Scintilla с 0xDC80 + байт и шириной 1 для недопустимого байта, GetRelativePosition как Document::NextPosition(-1). В `native/tests/lex_equivalence_test.cpp` заменить отказ публикации стилей эквивалентностью с эталонной Scintilla на eda080, f09f, ff, efbfbe и JSON-строке с тройкой UTF-16. Зависит от T152.
- [X] T158 Добавить `integration/binary_files_test.go` с тегом integration: первый экран двоичных файлов; сохранение без правок с равным SHA-256 для двоичного UTF-8, Windows-1251 с байтом 0x98 при явной кодировке, UTF-16LE нечётной длины с одиночными суррогатами, одного байта FF и пустого файла; правки без изменения нетронутых байтов; восстановление байтов при перезаписи UTF-16; восстановление WAL двоичного документа. Обновить `integration/recovery_base_test.go`, `integration/search_scope_test.go` (двоичный файл в каталоге обрабатывается, пропусков нет) и `integration/search_scope_failures_test.go` (новый TestSearchScopeSearchesFilesWithInvalidBytes). Выполнить реальный прогон с uniedit-worker; отчёты `docs/validation/` обновлять только фактическими результатами прогона. Зависит от T155, T156, T157.

**Контрольная точка**: Двоичные файлы и файлы с недопустимыми последовательностями UTF-8, Windows-1251 и UTF-16 открываются и без правок сохраняются с тем же SHA-256; правка не меняет нетронутые байты, перезапись UTF-16 восстанавливает исходные байты; копирование диапазона с недопустимыми байтами отклоняется; поиск по каталогу обрабатывает двоичные файлы, экспорт пишет байты проекции. FR-002, FR-005, FR-007, FR-008, FR-012, FR-013, FR-019, FR-021.

## Фаза 16. Панели ISPF

**Цель**: Привести интерфейс к единому стилю 3270/ISPF по spec.md «Уточнение от 2026-11-10: панели ISPF»: шрифт IBM 3270 во всех элементах, собственные панели ISPF по утверждённым макетам вместо QFileDialog, QMessageBox и QInputDialog, одно меню «Структура» с подменю по форматам.

**Независимая проверка**: На платформе windows QApplication::font(className) для QMenu, QMenuBar, QMessageBox, QTipLabel, QStatusBar, QMdiSubWindowTitleBar, QDockWidgetTitle и QAbstractItemView и шрифты всех виджетов равны IBM 3270; приложение не создаёт QFileDialog, QMessageBox и QInputDialog; надписи, порядок полей и строки функциональных клавиш панелей совпадают с макетами; коды результатов, ABI, протокол Go, идентификаторы действий и сочетания не меняются; недопустимый путь отклоняется в панели без события OpenPath. FR-001, FR-002, FR-051, FR-052.

- [x] T159 [P] Исправить шрифт и роли оформления в `native/ui/terminal_theme.cpp` и `native/ui/terminal_theme.h`: QApplication::setFont вызывается после setStyleSheet с комментарием о причине — первый setStyleSheet устанавливает QStyleSheetStyle и заново заполняет хеш шрифтов по классам из темы платформы (на Windows — QMenu, QMenuBar, QMessageBox, QTipLabel, QStatusBar, QMdiSubWindowTitleBar, QDockWidgetTitle, QAbstractItemView), а QApplication::font(widget) берёт шрифт ближайшего класса-предка; смена темы ОС хеш не перестраивает. Явные setFont линейки, Browse и Scintilla сохраняются; синтетический полужирный IBM 3270 у имени источника не меняется (Р12). Цвета stylesheet формируются из констант `terminal::` вместо дублирующих шестнадцатеричных значений. Добавить роли по динамическому свойству ispf: QLabel title (cyan), prompt (зелёный), text (белый), emphasis, error (красный), warning (жёлтый), info (синий); QLineEdit entry — cyan с подчёркиванием border-bottom цветом Dim #4a9b58 (цвет Border #245c32 даёт контраст 2,5:1, ниже 3:1); QPushButton choice и key — плоские, :focus и :hover в инверсии. IBM 3270 получают меню и подменю, сообщения статуса, подсказки, ячейки строковых команд, заголовок и таблица дока «Результаты поиска» вместе с делегатом «Совпадения» и шириной столбца «Строка», заголовок и дерево дока «Структура», раскрытые списки QComboBox. Тест в `native/tests` проверяет QApplication::font(className) для всех классов списка и шрифты виджетов; с QT_QPA_PLATFORM=offscreen и QT_QPA_PLATFORMTHEME=generic хеш пуст, поэтому дефект воспроизводится только на платформе windows.
- [x] T160 [P] Собрать меню «Структура» в `native/ui/main_window.cpp`, `native/ui/main_window.h`, `native/ui/json_actions.cpp` и `native/ui/xml_actions.cpp` по spec.md (Р3): верхний уровень Файл | Правка | Поиск | Фильтр | Вид | Структура | Просмотр; подменю JSON, JSON Lines и XML; после разделителя — «Узел в позиции курсора» и «Раскрыть всё и сбросить фильтры». Идентификаторы действий, доступность и сочетания не меняются; каждое действие встречается в меню один раз, включая UNFOLD_ALL, который сейчас общий QAction в меню JSON и XML. Тест в `native/tests/main_window_test.cpp`: порядок меню верхнего уровня, состав подменю, однократность каждого идентификатора действия.
- [x] T161 Добавить каркас `native/ui/ispf_panel.h` и `native/ui/ispf_panel.cpp` с регистрацией в `native/ui/ui.pro`: IspfPanel : QDialog с setTitle (строка 1 и windowTitle), setCounter (правый край строки 1), message(text, role) для строки 2 (error, warning, info или пустое сообщение), body() — QGridLayout, field() — поле «Метка . . .» с buddy и accessibleName без точек, key() — клавиша строки функциональных клавиш. Enter выполняет действие клавиши Enter, кроме фокуса в QPlainTextEdit (перенос строки) и QKeySequenceEdit; Ctrl+Enter выполняет действие всегда; F-клавиши — QShortcut с контекстом окна панели; F4 раскрывает список QComboBox в фокусе (Р6); Esc вызывает reject(). Минимальная ширина — 80 колонок по QFontMetrics('M'); тело помещается в QScrollArea при нехватке высоты (масштаб 150 % на 1366×768). Флажки отображаются по Р7. Панели открываются open()/show() с Qt::WindowModal, без exec(); поля `Command ===>` в панелях нет (Р1); пункты выбора choice-N каркас не создаёт. Тест каркаса в `native/tests`: заголовок окна, роли строки 2, Enter/Ctrl+Enter/Esc/F-клавиши, исключения Enter, переключение флажка щелчком, пробелом и вводом «/», ширина 80 колонок. Зависит от T159.
- [x] T162 Добавить файловую панель `native/ui/file_panel.h` и `native/ui/file_panel.cpp` с регистрацией в `native/ui/ui.pro`: FilePanel : IspfPanel с режимами Open, Save и Directory, selected() возвращает абсолютные локальные пути после accept. QFileSystemModel с setReadOnly(true) и setResolveSymlinks(false), фоновый QFileInfoGatherer без блокировки GUI; локальная FileListModel : QIdentityProxyModel: столбцы «Имя», «Размер», «Изменён», «<КАТАЛОГ>» для каталогов, размер с разделением разрядов, дата yyyy-MM-dd HH:mm, без значков, столбец Type скрыт. Поля «Каталог», «Имя файла» (objectName file-name; в режиме Open — несколько имён в кавычках), «Маска» (несколько масок через «;») и флажок скрытых файлов; Backspace и «..» — переход вверх, «..» от корня диска — список дисков, «~» — домашний каталог, Alt+← и Alt+→ — история каталогов (Р11); сортировка щелчком по заголовку, поиск по первым буквам; последний каталог сеанса хранится в статической переменной `native/ui/file_panel.cpp` и используется только в GUI-потоке. Результат проверяется FileDialog::local() до accept(): UNC, URI и `\\?\` отклоняются в строке 2 сообщением «Сетевые пути не поддерживаются: …», QFileSystemModel не получает корень на UNC; прочие сообщения — «Каталог не найден: …», «Нет доступа к каталогу: …», «Файл не найден: …», «Выберите файл или введите имя», «Укажите имя файла», «Не удалось создать каталог: …». Save: имя предзаполняется из payload Go, подтверждения перезаписи нет (конфликт решает Go), F6 создаёт каталог с именем из поля «Имя файла» и переходит в него, результат — один путь (Р4). Directory: в списке только каталоги, Enter входит в каталог, F6 выбирает выделенный каталог, без выделения — каталог из поля. В `native/ui/file_dialog.h` и `native/ui/file_dialog.cpp` заменить QFileDialog на QPointer<FilePanel> и тело open(); FileDialog::open/enqueue/acknowledge/cancel/local/ready, UE_EVENT_OPEN_PATH, ABI, Go и `internal/ui/qt` не меняются; недопустимый путь не порождает событие OpenPath со status=UE_INVALID (contracts/bridge-worker.md). Тесты в `native/tests/file_dialog_test.cpp`: три режима, маски, переходы вверх, история, список дисков, отказ UNC без события OpenPath, создание каталога, несколько имён в кавычках. Зависит от T161.
- [x] T163 [P] Перевести диалоги `native/ui/dialogs.cpp` и `native/ui/profile_settings.cpp` на панели по макетам 2 и 9–16: вид 1 — FilePanel Save, complete(1, path) как прежде; виды 2, 3, 4, 9 и 10 — панель выбора с полем «Выбор ===>» (choice-field) и пунктами choice-N, которые создаёт локальная функция `native/ui/dialogs.cpp` (щелчок или номер); коды результата прежние, Enter без номера — отмена (0, для вида 10 — «Позже»), неверный номер — красное сообщение в строке 2 без события (Р2); текст Go — QPlainTextEdit только для чтения, PlainText, WrapAtWordBoundaryOrAnywhere; надпись «Сохранить отдельную копию» в виде 4 не меняется (Р9). Вид 5 — «Выбор кодировки»: 8 пунктов, предзаполнено 1, результат — номер (indexOf + 1). Вид 6 — «Ввод значения»: поле input-value, предзаполнено «1», проверку выполняет Go. Виды 7 и 8 не меняются (Р5). Вид 11 — «Профиль и клавиши»: profile-name (QComboBox), 14 полей profile-key-N (QKeySequenceEdit) в порядке configurable[], флажки profile-commands, profile-lines и profile-results; смена профиля переключает флажки; в результат входят только изменённые поля, формат JSON не меняется; на экране «снизу», «слева», «справа», в данных — bottom, left, right. Сохраняются objectName окон uniedit-choice-dialog, uniedit-input-dialog и uniedit-save-dialog. Тесты в `native/tests/profiles_test.cpp` и native-тестах панелей: коды всех видов, пустой Enter, неверный номер, F12, только изменённые поля профиля. Зависит от T162.
- [x] T164 [P] Перевести SearchDialog на IspfPanel в `native/ui/search_dialog.h`, `native/ui/search_dialog.cpp`, `native/ui/filter_panel.cpp`, `native/ui/json_actions.cpp`, `native/ui/xml_actions.cpp`, `native/ui/structure_model.cpp` и `native/ui/search_transfer.cpp` по макетам 4–8: QFormLayout и английская кнопка Cancel удаляются; выбор каталога — FilePanel Directory (F6=Выбор); в шаблоне Enter переносит строку, Ctrl+Enter выполняет действие, F5 — «Найти далее в текущем» (search-next), F4 раскрывает список (Р6). В режиме 2 поля «Каталог», «Кодировка» и «Вложенные» скрыты. Сообщения строки 2: «Введите текст для поиска.» и «Укажите каталог поиска.» — красные; «Поиск ожидает освобождения очереди. Повторите действие.», «Недостаточно подтверждённой памяти для поискового запроса.» и «Недостаточно ресурса для параметров поиска.» — жёлтые; в режиме 10 (XPath) строка 2 содержит синюю справку. Подпись «Текущий документ — буфер» в режиме 9 и флажок регистра в XPath не меняются (Р8). Сохраняются objectName search-pattern, search-replacement, search-scope, search-directory, search-regexp, search-all, search-next и тексты флажков со словами «регистр» и «целиком». Тесты в `native/tests/search_dialog_test.cpp` и `native/tests/structure_test.cpp`: заголовки и строки клавиш всех режимов, Enter и Ctrl+Enter в шаблоне, F5, скрытые поля режима 2, роли сообщений строки 2. Зависит от T160, T162.
- [X] T165 Обновить пробу `integration/qt/probe.cpp`: в ue_probe_answer_dialog файловая панель отвечает вводом пути в file-name и Enter, панель выбора — щелчком choice-N или F12, панель ввода — через input-value или choice-field; проверка темы распространяется на все виджеты и QApplication::font(className); сигнатуры C, `probe.go` и обработка видов 7 и 8 не меняются. Собрать native, выполнить native-тесты и пробу на платформе windows; после фактического прогона обновить `docs/validation/terminal-theme.md`, `README.md`, `docs/editor.md` и `docs/operations.md` только фактическими результатами. Зависит от T159, T160, T161, T162, T163, T164.

**Контрольная точка**: На платформе windows все элементы интерфейса выводятся шрифтом IBM 3270; QFileDialog, QMessageBox и QInputDialog не создаются; панели совпадают с утверждёнными макетами; меню «Структура» содержит подменю JSON, JSON Lines и XML, каждое действие встречается один раз; коды результатов, ABI, протокол Go, идентификаторы действий и сочетания не меняются; недопустимый путь отклоняется в панели без события OpenPath. FR-001, FR-002, FR-051, FR-052.


## Фаза 17. Запуск Linux с темой Qt gtk3

- [X] T166 Подтвердить отказ UE_INVALID из журнала и native-пробы; добавить тест F3/Ctrl+G в native/tests/profiles_test.cpp и подтвердить FAIL на gtk3 до исправления.
- [X] T167 Явно задать F3 для UE_ACTION_FIND_NEXT в native/ui/main_window.cpp, сохранив Ctrl+G перехода к строке, Windows и проверку пользовательских конфликтов; при нативном запуске Qt-тестов сохранять платформенную тему, добавить проверку initialize без файлов. Зависит от T166.
- [X] T168 Проверить profiles/main_window/actions и реальный Linux/gtk3 startup, generic/offscreen, Go test/vet/Staticcheck; пересобрать оба бинаря и записать факты/ограничения в docs/validation/linux-startup.md. Зависит от T167.

## Фаза 18. Отдельная проверка памяти замены под race

- [X] T169 По указанию владельца увеличить бюджет TestReplaceAllPendingIsBounded для race до 128 МиБ при измеренных ~92 МиБ, сохранив 64 МиБ обычной сборки и проверку исходных байтов; подтвердить выбор build tags, целевые тесты и полный go test -race ./..., записать результаты отдельно от исправления GTK3 в docs/validation/race-budget.md. Полный прогон с -count=1 — PASS, гонок нет.

## Фаза 19. Перенос строк по ширине вкладки

- [X] T170 Зафиксировать per-tab перенос и минимальное поле номеров; добавить воспроизводящие native тесты отсутствующего режима/ширины поля.
- [X] T171 Уменьшить gutter Browse по видимым исходным номерам/маркерам с учётом строковых команд и смены страницы. Зависит от T170.
- [X] T172 Добавить действие меню и per-tab флаг, SC_WRAP_CHAR Full/Windowed, перенос флага при replace/фильтрации и точный Capture/Scroll visual subline. Зависит от T170.
- [X] T173 Добавить bounded readonly Scintilla-проекцию Browse для переноса, roles/выделение/поле номеров и неизменные byte offsets. Зависит от T171, T172.
- [X] T174 Проверить визуальную навигацию и переход через границы bounded страниц в Windowed/Browse, источник номеров в строковых командах. Зависит от T173.
- [X] T175 Проверить независимо две вкладки, resize, Full/Windowed/Browse, фильтр/RESET, длинную строку и Unicode; подтвердить Save/Undo/Copy без добавления LF. Зависит от T174.
- [X] T176 Собрать оба бинаря, выполнить Go/native/UI проверки и повторить оконные сценарии на GTK3; обновить документацию/сводку с фактическими ограничениями. Зависит от T175. Результаты: docs/validation/word-wrap.md; прежний общий race FAIL устранён в T169, см. docs/validation/race-budget.md.

## Фаза 20. Живые логи и внешние изменения — US-01/US-03

- [X] T177 Разобрать пользовательский журнал: 100 SourceStale при чтении собственного лога; сверить основной сценарий спеки и зафиксировать регрессии.
- [X] T178 Исправить Browse при append, старт Follow после append и непрерывное чтение; собственный журнал открывать живым, сохранить обработку rotation/truncate и независимую автопрокрутку.
- [X] T179 Обнаруживать внешние изменения Edit до Save; показать Save As/Reload/Cancel, защитить исходник и dirty буфер, не повторять одно предупреждение на каждом тике.
- [X] T180 Проверить регрессии живого лога, потока, переноса, ротации и действий диалога с сохранением данных и обычных сценариев. Включены поиск/переход по живому журналу, burst 1 МиБ, ручная пауза auto-scroll и стабильный viewport.
- [X] T181 Выполнить Go/native/GTK3 проверки, собрать оба бинаря и записать фактические результаты и ограничения. docs/validation/live-files.md; Go/race 17 пакетов, native 227, GTK3 20 сценариев, race TestLive 9 — PASS.

## Фаза 21. Windows Save с владельцем-группой — US-01

- [X] T182 Устранить запрет Save по несовпадению owner SID с пользователем; учитывать исходного владельца в metadata fence, проверять возможность его переноса до записи backup и сохранять owner/DACL после ReplaceFileW.
- [X] T183 Подтвердить нативными Windows-тестами сохранение owner, inherited/protected DACL и ADS, конфликт внешней смены owner и исходы отказа назначения owner до/после публикации.
- [X] T184 Выполнить полный Windows CI (сборка, runtime, Go/race/vet), проверки текущего хоста и Staticcheck, записать фактические результаты и ограничения.

## Фаза 22. Windows installer и GitHub Releases

- [X] T185 Добавить версионирование из VERSION, Windows GUI subsystem и Inno Setup installer с pinned compiler, обоими exe/runtime, ярлыками, удалением и gate нативного Windows CI. Python 36 PASS; компиляция Inno 6.7.4 проверена в Wine.
- [X] T186 Подтвердить на Windows runner установку в путь с пробелами/кириллицей, точность файлов, установленный runtime/версию/worker IPC и удаление с сохранением личного файла.
- [X] T187 Настроить tag release с проверкой точного SHA успешного CI, SHA-256 assets и draft→publish; опубликовать согласованный предварительный выпуск v0.1.0-preview.1.

## Фаза 23. Отзывчивый ввод с опытом Notepad++

Пользователь обнаружил задержку и скачки строки в установленной Windows preview.1.
Зелёные проверки компонентов не подтверждают готовность пользовательского ввода.

- [X] T188 [US1] Воспроизвести клавиатурный и IME ввод на полном Qt→Go→State пути; измерить задержку, пересоздание документа и потерю символов при непрерывном наборе. Linux baseline: клавиатура mean 171 мс, IME mean 294 мс, перепроекция; burst сохранил 1/16 символов.
- [X] T189 [US1] Устранить подтверждённые причины задержки/перепроекции, сохранить кириллицу, порядок ввода, Backspace, Undo и безопасность истории; отмечать только проверенные результаты. Linux Qt→Go→State и race: keyboard/IME 100/100, burst, Windowed, очередь действий, Save/Backspace/Undo и восстановление после закрытия с Save As — PASS; native Wayland p95 ≤4,875 мс. Windows installer gate подтверждён в T190.
- [X] T190 [US1] Добавить обязательную Windows GUI проверку набора в CI и проверить исправленную сборку; записать фактические метрики и ограничения проверки. Windows CI `43196690209`, commit `836e4e6`: GUI keyboard/IME/WM_CHAR 100/100, p95 ≤2,294 мс; установленный exe — 200 символов через VK_PACKET/RU, Ctrl+A/C, Right, Backspace, Undo, Save и exit PASS. Физическая клавиатура/IME ОС — NOT_RUN; отчёт `docs/validation/typing.md`.

## Фаза 24. Стабильная геометрия ввода и сохранение всех настроек

- [X] T191 [US1] Воспроизвести смещение текста при наборе: колонка строковых команд конфликтовала с ACK ввода (54→18→54 пикселя). Устранить конфликт; Linux 100/125/150% — смещение 0.
- [X] T192 [US1] Проверить геометрию и фактический raster при наборе на Windows, стили windows11/Fusion и масштабы 100/125/150%; записать ограничения. Все 6 профилей PASS в Windows CI `43286246474`; физическая машина владельца отдельно не проверена. Итоговый Windows CI `43291817049` — PASS; preview.3 опубликован после проверок.
- [X] T193 [US9] Проверить сохранение ВСЕХ пользовательских настроек после повторного запуска; составить полный перечень полей/режимов/панелей и исправить сбросы. Перечень — `docs/validation/settings.md`; native 47 PASS, Qt→Go→UPR1→restart PASS.
- [X] T194 [US1] Проверить закрытые вкладки, независимый перенос, активную вкладку, порядок, курсор, выделение и прокрутку; исправить найденные потери состояния. Матрица перезапуска, включая ReadOnly/UTF-16 и накопленные legacy aliases/dirty WAL — PASS.
- [X] T195 [US9] Проверить каждую надпись клавиши в диалогах реальным нажатием с фокусом в полях и списках; исправить несовпадения и добавить регрессии. Native 47 PASS: все доступные поля 11 режимов, F3/F12/Esc, F7/F8, Backspace, подписи ролей ввода.
- [X] T196 Выполнить необходимые Go/race/native/Qt/Windows проверки, обновить отчёты фактическими результатами и собрать исправление. Полный quality gate — PASS (17 шагов); native none/ASan/UBSan — по 280 PASS, Wayland dialogs — 47 PASS; Windows CI `43291817049` и установленный exe (200 символов VK_PACKET/RU, clipboard/Backspace/Undo/Save/exit) — PASS. Версия `0.1.0-preview.3`, commit `f37db60`.

## Фаза 25. Lua и Base64

- [X] T197 Описать контракты Lua/API, атомарность, ресурсы, совместимость и приёмку в spec.md/plan.md.
- [X] T198 Реализовать ограниченный Lua runtime, вызовы editor API и обязательное закрытие coroutine в internal/scripting/.
- [X] T199 Перенести определение JSON/JSONL/XML/tree/XPath-команд в Lua; удалить отдельный Go dispatcher, сохранить прежние ID и поведение.
- [X] T200 Реализовать потоковые Base64/URL-safe Encode/Decode на Lua с проверкой ошибок и границ порций.
- [X] T201 Связать чтение выделения/документа и запись draft с PreparedEdit, одной Undo-группой, отменой и ReadOnly в internal/app/script_actions.go.
- [X] T202 Добавить меню «Скрипты», Base64 и выбор локального Lua-файла с правильными подсказками/памятью native UI.
- [X] T203 Добавить руководство Lua/API, примеры, проверку/поставку зависимости и лицензии.
- [X] T204 Покрыть runtime/Base64/atomicity модульными, ресурсными и race-тестами.
- [X] T205 Проверить настоящие меню, выделение, Undo/Redo и JSON/XML через Lua в Qt и Wayland.
- [X] T206 Выполнить сборку и обязательные проверки на текущем хосте, записать результаты и ограничения.

## Фаза 26. Открытие из Проводника и права чтения

- [X] T207 Уточнить FR-001/FR-003 и план исправления открытия Windows, передачи повторного запуска и чтения без права записи.
- [X] T208 Реализовать ограниченную передачу файлов Windows уже запущенному экземпляру без второго владельца сеанса.
- [X] T209 Проверить атрибут ReadOnly, DACL и обход доступного файла через каталог без права просмотра списка; исправить избыточные права открытия.
- [X] T210 Добавить проверки холодного запуска и повторного открытия реального exe из Windows Shell и регрессии Qt/CLI.
- [X] T211 Выполнить Go/race/vet/Staticcheck и Windows CI/installer проверки, записать результаты и собрать исправление.

## Зависимости и порядок выполнения

Фаза 1 → фаза 2 → истории. Приведённые зависимости отражают реальные общие
сервисы; «независимая проверка» означает отдельный приёмочный сценарий после
предусловий, а не дублирование инфраструктуры в каждой истории.
Внутри одного приоритета US-06 предшествует US-04, чтобы ONLY/CONTEXT не были заглушками.
US-07 и US-08 после US-01 могут разрабатываться независимо от полного поиска/фильтров,
если закреплён общий ABI и нет пересечения редактируемых файлов.

```mermaid
flowchart TD
    Setup[Фаза 1: подготовка] --> Base[Фаза 2: основа]
    Base --> US1[US-01: редактор]
    US1 --> US2[US-02: полный поиск]
    US2 --> US3[US-03: большие журналы]
    US3 --> US6[US-06: фильтры]
    US6 --> US4[US-04: команды]
    US1 --> US7[US-07: JSON]
    US1 --> US8[US-08: XML]
    US4 --> P1[Общие проверки и приёмка P1]
    US7 --> P1
    US8 --> P1
    US4 --> US5[US-05: строковые команды P2]
    US5 --> US9[US-09: профили и панели P2]
    US7 --> US10[US-10: дерево и XPath P2]
    US8 --> US10
    P1 --> P2[Регрессия и приёмка P2]
    US9 --> P2
    US10 --> P2
```

| История | Предусловия сверх основы | Задач | Независимый критерий |
|---------|-------------------------|-------|----------------------|
| US1 | T039 | 22 | Обычные действия, Ctrl+A/полный Save/undo через несколько окон, Full→Windowed→Full, курсор/выделение/прокрутка/история сохранены; кодировки/EOL/recovery и ошибки безопасны. FR-001–FR-009, FR-051/053–FR-059/FR-061–FR-062/FR-065; SC-008–SC-010/SC-016 P1. |
| US2 | T039, T061 | 15 | Контрольные ERROR в трёх логах, dirty-буфер против диска, регистр/слова/regexp, ≥3 набора, отмена, миллион результатов, 100 точных переходов и экспорт без пропусков. FR-010–FR-021; SC-004–SC-006. Пункты FR-022 перенесены в явный блок P2. |
| US3 | T039, T061, T076 | 10 | Browse 1/4 ГиБ и строка 100 МиБ как fixtures, не максимум; follow/глобальные позиции, работа без индекса, A/B индексирования и fallback цвета со статусом во всех режимах. FR-023–FR-031/FR-063–FR-064; SC-002–SC-005/013–015. |
| US6 | T039, T061, T076, T086 | 9 | Через GUI: ERROR→контекст 3→второй фильтр→исключение→полный сброс; исходные номера и переходы сохранены, пустой вид не пустой документ, контрольные суммы/dirty/undo не меняются. FR-035–FR-039; SC-005/007. |
| US4 | T039, T061, T076, T086, T095 | 6 | Только клавиатурой FIND, CHANGE/ALL, LOCATE, EXCLUDE, RESET EXCLUDED, COLS, ONLY и CONTEXT; равенство GUI, один undo для изменения, ошибка/ReadOnly не даёт частичного эффекта. FR-032–FR-034/FR-037. |
| US7 | T039, T061 | 7 | Корректный/ошибочный JSON и JSONL с ошибкой записи: точная позиция, отменяемый формат без автосохранения, одна запись JSONL на строку, ключи/значения и подсветка согласованы. FR-044–FR-046/FR-049; SC-009/012. |
| US8 | T039, T061 | 7 | Namespace/mixed/xml:space/CDATA/PI/comments: безопасный результат либо объяснённый отказ без изменения текста; ошибки имеют исходную позицию, fold/search доступны. FR-047–FR-049; SC-009/011/012. |
| US5 | T101, T095 | 6 | Каждая I/D/R/DD/CC/MM/A/B/X/XX работает на контрольном тексте; конфликтующий/непарный набор ничего не меняет, изменение отменяется одной группой, X/XX работают при чтении. FR-040–FR-043. |
| US9 | T061, T076, T121 | 7 | Переключить профиль с dirty-текстом/фильтром/набором, переназначить конфликтующее сочетание, перезапустить; документы/undo неизменны. Дополнительно сценарий US-02 P2: соседи/фильтр готовой выдачи без повторного поиска. FR-052 и FR-022. |
| US10 | T108, T115 | 7 | Узлы/пути совпадают с исходными диапазонами текущей revision, дубли JSON однозначны; XPath с namespace даёт контрольную выборку, неверный/устаревший результат не меняет документ. FR-050. |

### Примеры параллельной работы

Каждая пара ниже работает в разных файлах после названной основы; это примеры для исполнителя, не запуск агентов этой командой.

| Область | Что можно выполнять одновременно | Предусловия |
|---------|----------------------------------|-------------|
| Подготовка | T002, T003 | Все зависимости задач, включая T001 |
| Основа | T015, T021 | Все зависимости задач, включая T013 |
| US1 | T041, T042 | Все зависимости задач, включая T039 |
| US2 | T062, T063 | Все зависимости задач, включая T061 |
| US3 | T077, T078 | Все зависимости задач, включая T076 |
| US6 | T087, T088 | Все зависимости задач, включая T086 |
| US4 | T096, T097 | Все зависимости задач, включая T095 |
| US7 | T102, T103 | Все зависимости задач, включая T061 |
| US8 | T109, T110 | Все зависимости задач, включая T061 |
| US5 | T116, T117 | Все зависимости задач, включая T101 |
| US9 | T122, T123 | Все зависимости задач, включая T121 |
| US10 | T129, T130 | Все зависимости задач, включая T115 |
| Сохранение | T050, T051 | Все зависимости задач, включая T049 |
| Платформы | T142, T143 | Все зависимости задач, включая T141 |

## Стратегия реализации

1. Завершить подготовку и основу; ранние риск-проверки T038, T039
   блокируют развитие соответствующего пути при неудаче. Проверочные компоненты
   становятся промышленными частями, а временные заглушки не поставляются.
2. Первое проверяемое приращение — US-01 (T061). Оно не называется
   полным MVP: спецификация требует все семь историй P1.
3. Маршрут MVP: US-01 → US-02 → US-03 → US-06 → US-04, плюс US-07 и US-08;
   затем общие задачи T136–T146. Фазы P2 10–12
   в этом маршруте пропускаются как будущая очередь, а не отмечаются выполненными.
4. После P1 либо независимо на согласованной базе выполнять P2: US-05, US-09
   (включая расширение выдачи FR-022) и US-10, затем T147.
   Ни одна функция P2 не нужна для подтверждения уже определённого P1.
5. На каждом шаге проверять ошибки, лимиты и эксплуатацию, сохранять фактические
   результаты. Недоступная ОС/оборудование/ключ подписи не превращается в успех:
   соответствующая проверка и поставка остаются незавершёнными.

## Покрытие требований

| Требования | История/область | Проверка и интеграция |
|------------|-----------------|-----------------------|
| FR-001–FR-009 | US1 | T061 |
| FR-001, FR-003 (Windows Shell / права) | US1 | T207–T211 |
| FR-010–FR-021 | US2 | T076 |
| FR-022 | US9 | T128 |
| FR-023–FR-030 | US3 | T086 |
| FR-031 | US2/US3/US6 | T069, T074, T076, T091, T137 |
| FR-032–FR-034 | US4 | T101 |
| FR-035–FR-039 | US6 | T095 |
| FR-040–FR-043 | US5 | T121 |
| FR-044–FR-046 | US7 | T108 |
| FR-047–FR-048 | US8 | T115 |
| FR-049 | US7/US8 | T108, T115 |
| FR-050 | US10 | T135 |
| FR-051 | US1 | T053, T061 |
| FR-052 | US9 | T128 |
| FR-053–FR-059 | US1 | T061, T137, T139 |
| FR-060 | Общие | T142, T143, T144 |
| FR-061 | US1 | T060, T137 |
| FR-062 | Общие | T015, T139 |
| FR-063 | US3 | T079, T086 |
| FR-064 | US1/US3/US7/US8 | T059, T085, T086 |
| FR-065 | US1/US5 | T061, T121 |
| FR-066 | Общие | T185, T186, T187 |
| FR-067–FR-071 | Lua/Base64 | T197–T206 |

| Критерий | Доказательство |
|----------|----------------|
| SC-001 | T140 |
| SC-002 | T086 |
| SC-003 | T086, T138 |
| SC-004 | T076 |
| SC-005 | T038, T086, T138 |
| SC-006 | T076 |
| SC-007 | T095, T061 |
| SC-008 | T061, T137 |
| SC-009 | T041, T108, T115, T137 |
| SC-010 | T142, T143, T144 |
| SC-011 | T139 |
| SC-012 | T108, T115 |
| SC-013 | T086 |
| SC-014 | T079, T086, T138 |
| SC-015 | T059, T086, T138 |
| SC-016 | T061 |
| SC-007 (P2) | T128 |
| SC-016 (P2) | T121 |

## Итог генерации

- Всего задач: **211**.
- Возможности параллельной работы: **43** задачи с `[P]`; зависимости остаются обязательными.
- Покрытие: **71/71 FR**, **16/16 SC**, **10/10 историй**, **26/26 сущностей модели**, включая ExportCheckpoint (T063/T074/T076).
- По отметкам задач: **211 выполнено**, **0 открыто**; Windows Shell/ReadOnly фазы 26 — `docs/validation/explorer-open.md`; Lua/Base64 и проверки фазы 25 — `docs/validation/lua.md`, текущая проверка ввода — `docs/validation/typing.md`. Реализация и отчёты P1/P2 по задачам T001–T151 завершены, задачи T152–T158 фазы 15 (отчёт `docs/validation/binary-files.md`), T159–T165 фазы 16 и T166–T181 фаз 17–20 выполнены; SC-001 — **NOT_RUN** по решению владельца, полная пользовательская приёмка не выполнена. Предварительный выпуск `v0.1.0-preview.5` с исправлением Windows Shell/ReadOnly опубликован после полного quality gate и Windows GUI/installed-input/installed-open gate; отчёт `docs/validation/explorer-open.md`. Фактические проверки базовых сценариев живых файлов — `docs/validation/live-files.md`. Итоговые матрицы: `docs/validation/p1.md`, `docs/validation/p2.md`; платформенные границы: `linux.md`, `windows.md`, `macos.md` в том же каталоге.
- Дальнейшие отдельные действия: исследование SC-001 при появлении участников и подпись установщика. Нативные Windows CI, GUI typing и install/uninstall подтверждены; полная пользовательская GUI/IME и нативная macOS приёмка остаются NOT_RUN.
