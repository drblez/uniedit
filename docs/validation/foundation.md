# Общая основа: журнал проверок

Правила среды актуализированы 2026-11-08 по конституции 3.0.0: обязательные
проверки на текущем хосте, отдельные стенды Linux/Windows/macOS не требуются.
Даты и результаты ранее выполненных прогонов ниже сохранены.

Дата: 2026-11-08. Это проверка компонентов, не готовности редактора.
Окружение и закреплённые зависимости описаны в [setup.md](setup.md).

## T010–T016

Реализованы проверяемые координаты/версии, метаданные Document, переходы режимов,
состояния/владение Operation, MemoryGovernor, bounded FIFO, безопасные события
и валидация FileSource/SourceVersion. Файловый Inspector — контракт будущего
изолированного worker, синхронный Stat из GUI не добавлен. Native текст/undo
не является частью Document.

Проверены переполнения, неизвестные агрегаты, устаревшие координаты/карты,
сохранение root/history/dirty при смене режима, старая ревизия Save,
конкурирующее завершение операции, отмена до/после публикации, освобождение
ресурсов и сохранение владельца после ошибки Close. Отдельный тест сначала
воспроизвёл panic при типизированной пустой ошибке; после исправления проходит.

Ресурсная оценка учитывает native text/styles/layout, индексы, декодирование,
history/snapshots, Go, очереди и workers. Full предпочитается при доказанном
запасе, иначе выбирается Windowed; рабочая порция уменьшается по памяти.
512 МиБ применяется к Browse, без ограничения размера Edit. Проверены
устаревшие измерения, переполнения, резервы, отмена и переполнение очереди.

Диагностика хранит ограниченное кольцо событий/метрик; произвольные ошибки,
текст, запросы и пути в JSON не попадают. Stack содержит функции и basename,
без аргументов и абсолютных путей. Ошибка sink сохраняет cause для обработки,
но не печатает его. Отправка в сеть и слушатели отсутствуют.

```sh
. ./build/env.sh
go test ./...
go vet ./...
go tool staticcheck ./...
go test -race ./...
```

Все четыре проверки прошли для T010–T016. Компоненты пока не соединены
с процессным supervisor, реальным IPC, дисковым root/history и GUI;
их проверки перечислены отдельными незавершёнными задачами.

## T017 — хранилище состояния

Добавлены платформенные каталоги, имена из ID, IOGate для обязательного
разрешения каждого файлового вызова и резервирования дескриптора, закрытые
файлы, ограниченные ReadAt/WriteAt, Sync/Close с проверкой ошибки и сведения
о фактически доступном месте. Unix использует openat/O_NOFOLLOW, 0700/0600,
проверку владельца, типа и числа ссылок. Windows использует относительные
NtCreateFile, запрет reparse points и защищённую DACL текущего пользователя
с последующей проверкой владельца/ACE. Неудачный Close не освобождает слот.

Linux: восемь тестов проходят, включая реальные права/диск, ссылки, hardlink,
FIFO, отказ permit, подмену пути и диск без 16-ГиБ квоты. История/recovery/base
никогда не допускаются к очистке кэша. Go test/vet/Staticcheck/race проходят.
Пакет собран для Windows amd64 и macOS amd64 без CGO; это только проверка
компиляции, выполнение DACL и macOS syscalls ещё не проверено на целевых ОС.
Файловые тесты используют тестовый gate; процессный BeginIO/EndIO и watchdog
остаются задачами T026–T028, не объявляются реализованными этим отчётом.

## T018–T020 — immutable stores, root и история

Добавлены append-only страницы по 512 байт с SHA-256, ограниченный LRU,
дисковое персистентное AVL-дерево ordered pieces, потоковая подготовка base/add
stores и их Seal. Текст остаётся в отдельных immutable stores; root хранит
диапазоны и известные/неизвестные агрегаты. Нет полной RAM-копии или prepass
для UTF-8/строк. Ошибка Write/Sync запрещает новые записи до обследования,
не обнуляет прежний root и не повторяет спорный вызов.

Splice создаёт O(log P+K) страниц для локальной правки/потока K pieces,
не меняя старый root. Неподтверждённая граница символа отклоняется.
История, redo-ветви, cursor и последовательность durable-записей хранятся на
диске; в памяти одна голова. Undo/redo создают новую revision, группа имеет
одну границу undo, старые roots и заброшенные redo остаются достижимыми.
Transaction публикует Document и History одной короткой секцией после Sync;
дисковых вызовов под их mutex нет.

Проверки: 400 детерминированных случайных правок против малого плоского oracle;
локальная правка дерева из 16 383 pieces с ≤512 чтений/записей страниц и кэшем
≤16 КиБ; загрузка root/history с диска; отмена во время Sync без публикации;
Write/Sync failure; abort/повторный Commit; dirty/savepoint при undo; checksum
root и base store. Тест CR/LF сначала воспроизвёл неверный точный line count;
исправлено: без достаточных сведений о границах агрегат неизвестен.

Go test/vet/Staticcheck/race прошли. Это тесты компонентов на временных файлах
Linux, не испытание worker deadlines, скорости приложения или нативного undo.
Связывание с реальным state worker, WAL/recovery и native-проекцией выполняется
в последующих задачах; очистка недостижимых protected-страниц пока не выполняется.

## T021–T024 — кодировки, чтение и экранная проекция

Потоковые strict decoder/encoder поддерживают UTF-8/BOM, UTF-16 LE/BE с BOM,
Windows-1251/1252, KOI8-R и CP866. Переносится незавершённый символ/BOM,
кодовые точки снабжены raw/UTF-8 координатами; отмена проверяется каждые 256 рун.
Неверные последовательности и непредставимые символы не заменяются U+FFFD.
Смешанные CRLF/CR/LF не нормализуются, pending CR сохраняется в checkpoint.
Проверены все разрезы малых fixtures, суррогатные пары, отмена внутри порции,
ошибка потребителя и побайтный roundtrip. Воспроизведена и исправлена возможность
объявить непрочитанный BOM подтверждённым в подменённом checkpoint.

PagedReader читает страницы ≤64 КиБ, кэш ≤8 МиБ либо отключён; ожидаемый короткий
файл даёт StaleSource. SparseIndex — ограниченный удаляемый кэш полученных при
нужном чтении опор, без обязательного полного индекса. Тест сначала обнаружил
выход Go slice capacity за бюджет; исправлена точная ёмкость и её сохранение
при переполнении служебного счётчика. Проверки чтения около отметки 63 ГиБ
используют управляемый ReadAt, не выдаются за физическое чтение 64-ГиБ файла.

View хранит глобальные логические cursor/selection/viewport отдельно от native
проекции. PageBuilder ограничивает страницу 4 МиБ и фрагмент 64 КиБ, заранее
резервирует метаданные, копирует borrowed текст; искусственный фрагмент не
считается исходной строкой. Position переводит native UTF-8 и Qt UTF-16 в raw
DocPosition выбранной ревизии, отклоняет середину символа/surrogate, stale и
synthetic. Проверены CP866/UTF-16 и выделение за границами окна. EOF и наличие
продолжения различаются. Это модель и построитель; ReadViewport worker и UI
подключаются в последующих задачах.

## T025 — контракт IPC до запуска worker

Добавлены тесты IPC 1: все обрезанные границы, CRC, major/minor, длины до чтения
тела/аллокации, неверные ID, EndIO без permit, повтор step и поздние данные.
FuzzReadFrame: 5 секунд, 2 процесса, **194 150 выполнений**, PASS.
Header ≤64 КиБ и binary payload ≤256 КиБ; JSON имеет закрытые поля/enum,
повторы полей отклоняются. В integration/io_deadline_test.go заранее описаны
управляемые зависания каждого файлового вызова (build tag integration).
Эти сценарии ещё не выполнялись: IOMonitor/supervisor создаются в T027,
фактическая приёмка относится к T028.

Go test/vet/Staticcheck/race для готовых пакетов проходят. Интеграционные
проверки под отдельным tag не включены в этот результат.

## T026 — исполняемый worker и разрешения I/O

Добавлены cmd/uniedit-worker, сервер IPC с одним файловым владельцем и WireGate.
Gate сохраняет ≤16 кредитов дескрипторов, заново привязывает сохранённый файл
к каждому requestID, выдаёт BeginIO и ждёт permit перед реальным syscall,
после него передаёт EndIO. Regexp имеет отдельные Begin/Permit/EndCompute.
Сервер принимает Cancel независимо от файлового callback; отмена завершает
worker, реальный Wait и сроки выхода контролирует будущий parent supervisor.
Прогресс ограничен 10 событиями в секунду. Ошибки не раскрывают raw cause;
panic на границах содержит безопасный stack. stdout — только кадры протокола.

IOService выполняет команды защищённых каталогов/файлов, ReadAt/WriteAt,
Size/Space/Sync/Close; сохранённые handles не превращаются в чужие requestID.
Viewport worker читает существующее хранилище; Bulk не записывает protected
объекты root/history/base/WAL, State владеет долговечными записями.
ReadViewport потоково декодирует диапазон piece и отдаёт ограниченные фрагменты
с original-line references и WindowMap; большие страницы передаются несколькими
кадрами, не одним payload сверх 256 КиБ. Диапазоны полного root выбирает контроллер.

Тест сервера на реальной Linux FS выполнил Create/Write/Sync/Read/ReadViewport/
Close с выдачей permit для каждого вызова: UTF-8/смешанные EOL побайтно равны,
длинная строка частична с More, UTF-16 не теряет суррогатную пару. Проверены
Cancel до permit (action не вызван), повторное использование открытого handle,
17-й дескриптор, устаревший контекст и отсутствие пути/текста в ошибке.
Это IPC в одном тестовом процессе; отдельный процесс/Kill/Wait/RSS и три ОС
относятся к T027–T028 и дальнейшей приёмке.

Бинарь собран через CGO_ENABLED=0, Qt в его импортах отсутствует. Go test,
vet, Staticcheck и race прошли для имеющихся компонентов. Приложение с GUI
ещё не собрано; обычный scripts/build.py обоснованно требует cmd/uniedit.

## T027–T028 — процессы, RPC и независимые сроки

Добавлены отдельный владелец Start/Wait, роль/приоритет Bulk, пул 1/2/1 с общим
счётчиком четырёх слотов, очереди ≤4 и запрет замены живого зависшего процесса.
Child запускается абсолютным путём без shell, с минимальным окружением.
Watchdog проверяется каждые ≤50 мс; default — 2 с на файловый шаг/начальный
запрос и запуск процесса до Hello, 30 с на отдельный regexp, grace 250 мс и
общий Cancel ≤1 с. Истёкший срок файлового шага или запуска не отменяет
операцию, а помечает её долгой (`IOSnapshot.Overdue`): отмену запрашивает
пользователь. Автоматически по сроку прерывается только regexp-вызов.
Публикация/долговечность — отдельные факты; неизвестный исход не становится
Cancelled. Операции с затронутым томом запрещены до реального выхода/обследования.
Поколение worker защищает сохранённые file handles и подтверждения от reuse.

Добавлены parent-side RemoteFile/PageBackend и OpenSource/метаданные обычного
файла в worker. Source/корневой контроллер не выполняют os.Open/Stat/ReadAt
сами. Linux проверяет обычный файл, nofollow всех компонентов, identity/mtime,
фактические права и тип тома; ext4 profile не выводится только из общего
ext2/3/4 magic. Windows использует NT-relative open, запрет ADS/reparse,
проверку типа, file identity и NTFS. Макет source Inspector заменён реальными
адаптерами; типы из T016 сохранены. Устройства/FIFO/ссылки не читаются.

Memory collector учитывает parent и все четыре PID. Linux читает MemAvailable,
RSS и ограничения/использование cgroup v2 с проверкой предков; Windows —
доступную physical/commit память, working sets и консервативный остаток job;
macOS использует Mach/libproc и консервативный free count. Системные метаданные
также проходят BeginIO/permit/EndIO, без чтения пользовательского текста.
Измерение с возрастом >250 мс не допускает аллокацию. Основания API:
[Linux cgroup v2](https://www.kernel.org/doc/html/latest/admin-guide/cgroup-v2.html),
[Windows process memory](https://learn.microsoft.com/en-us/windows/win32/psapi/process-memory-usage-information),
[Apple VM counters](https://github.com/apple-oss-distributions/xnu/blob/main/osfmk/mach/vm_statistics.h).

Проверены все типы зависающих вызовов, controlled clock 2 с/1 с, однократный
Wait, поздний фактический выход, отсутствие autoretry/замены, переполнение
очереди/дескрипторов, запрет устаревших поколений handles, panic владельца,
Cancel до permit, сохранение факта поздней публикации, отдельный regexp budget
и поиск быстрых строк >30 с без суммарного cutoff. Медленный потребитель сначала
воспроизвёл ложную отмену; исправлено настоящее backpressure без потери batches.
Ожидание кредита не маскирует выполняемый I/O и не отключает Cancel.

В отдельных реальных Linux-процессах выполнены запись/Sync/чтение, root/история
по RPC, undo, повторная загрузка с диска, чтение пользовательского файла через
Viewport, явный restart State и загрузка той же головы без повторения Commit.
Старый handle/inspection token отклонён по поколению. Замер обычного test parent
+ четырёх workers: RSS 43 823 104 байта, метаданные собраны за 10,8 мс;
в race-запуске parent: RSS 86 233 088 байт, 27,6 мс. Это не RSS GUI приложения.

```sh
. ./build/env.sh
CGO_ENABLED=0 go build -trimpath -o build/bin/uniedit-worker ./cmd/uniedit-worker
go test ./...
go vet ./...
go tool staticcheck ./...
go test -race ./...
UNIEDIT_TEST_WORKER="$PWD/build/bin/uniedit-worker" go test -race -tags=integration ./integration -count=1 -v
go test ./internal/worker -run='^$' -fuzz=FuzzReadFrame -fuzztime=5s -parallel=2
```

Все проверки — код 0. Повторный fuzz: 179 528 входов, PASS. Windows amd64
worker/test binary компилируется без CGO; исполнение на Windows не выполнено.
Mac collector требует нативного SDK/CGO; в этом Linux-окружении не компилировался
и не запускался. Управляемые зависания не доказывают прерываемость произвольного
драйвера. Проверяемые native OS/тома и end-to-end готовность остаются отдельными
приёмками; этот отчёт не объявляет соответствующие строки матрицы пройденными.


## T029–T030 — узкий C ABI и владение Qt

ABI 1 использует fixed-width структуры (request 80, event 88, handle 8 байт),
проверяет версии/размеры, копирует payload до возврата и доставляет запросы
queued. Очередь ограничена четырьмя кредитами, owned payload освобождается явно.
Go unsafe находится только в Qt-адаптере. Операции QWidget/App проверяют поток;
poll/payload разрешены вне GUI-потока. QPointer защищает исчезновение внешнего
QApplication, исключения преобразуются в безопасный код без what().

ABI Qt Test: обычный запуск, ASan/LSan и UBSan — каждый **9 passed, 0 failed,
0 skipped**, код 0; headless не подтверждает native input. Собственные native
исходники инструментируются вместе с тестами, Qt и vendor static archives
пока без инструментирования (полная проверка остаётся T136). Проверены stale
handles, двойное освобождение, queued header copy, credits, thread affinity и
отдельный дочерний процесс с уничтожением внешнего QApplication до callback.
Go adapter: test/vet/Staticcheck — код 0. Отчёты: build/reports/native-abi-*.json.


## T031 — Scintilla как проекция

NativeDocument привязан к DocumentID/revision/root/WindowMap generation;
перевод local→raw выполняется в Go по immutable карте. Загрузка выполняется
порциями ≤256 КиБ с проверкой UTF-8 между кадрами. Native undo отключён,
Ctrl/Cmd+A, Undo/Redo, Save и F2 уходят в общие actions, handle после dispose
не переиспользуется. Смена Full/Windowed заменяет Scintilla Document, освобождая
старый gap buffer; admission/логические позиции остаются в Go View/Governor.
До завершения проекции widget read-only. Root/история при этом не меняются.

Projection Qt Test: обычный/ASan+LSan/UBSan — каждый 7/0/0, код 0. Проверены
режимы, рваные UTF-8 порции, malformed/revision/selection, references, stale
handle и global actions. Общая native регрессия: ABI 9/0/0, harness 4/0/0,
projection 7/0/0. Headless не подтверждает аппаратный ввод и IME на целевых ОС.


## T032 — предложения ввода и общий Commit

SCN_MODIFIED копирует borrowed вставку до выхода из callback; внутри него нет
новой мутации. Кредит Begin/Data/End резервируется до keyboard mutation, style-only
события игнорируются. Paste/drop/IME commit передаются owned порциями, без полного
UTF-8 массива и без общего максимума 256 МиБ. Pending seq блокирует следующий
ввод до решения Go и новой проекции. Resolve останавливает producer без ожидания
диска. Отклонение требует восстановления из прежнего root, native undo выключен.

Go DeltaController проверяет seq/revision/generation, переводит весь диапазон
через актуальную карту (включая внутренние synthetic fragments) и использует
общую root/history Transaction. Payload строго перекодируется в исходную кодировку
через 64-КиБ буфер, без BOM внутри UTF-16 add piece и без нормализации EOL.
Ошибка кодировки/порядка/длины/Cancel запрещает Seal и Commit. Native payload
освобождается также при malformed/stale ответе. Сам контроллер не выполняет I/O
под mutex. Реальный дисковый тест вставки 257 МиБ порциями 256 КиБ прошёл.

Qt edit_events: normal/ASan+LSan/UBSan каждый 8/0/0. Native общая регрессия:
ABI 9/0/0, edits 8/0/0, harness 4/0/0, projection 7/0/0. Go document/source/view/qt:
test, race, vet, Staticcheck — код 0; Python build tests 11/11. Проверка hardware
IME/clipboard/drag/drop на текущем хосте остаётся отдельной native приёмкой;
нативные запуски других ОС не обязательны по правилам от 2026-11-08.

После подключения реального Scintilla статическая cgo-линковка выявила отсутствующий
libm; исправлен pkg-config Linux. Go cache не отслеживает внешние .a/.pc, поэтому
контрольная сборка использует go build -a. После ручной замены native archive
для go test необходимо go clean -cache либо go test -a.


## T033 — ограниченный Browse renderer

BigFileView держит ≤4 МиБ страницы с учётом capacity и метаданных, отдельный
фрагмент ≤64 КиБ, строго проверяет UTF-8 и границы строки. Paint декодирует/
раскладывает только видимые фрагменты, никогда целую 100-МиБ строку. Исходные
номера не перенумеровываются, неизвестный номер отличён от нуля, продолжения и
synthetic fragments обозначены отдельно. Старые страницы/handles отклоняются.
При новой странице освобождается прежняя capacity. Страничный переход — действие
контроллера Go, локальная scrollbar не объявляется глобальным адресом файла.

Qt big_file_view: normal/ASan+LSan/UBSan каждый **5/0/0**, код 0. Проверены
границы рабочего набора, malformed UTF-8, owned payload, original line, stale
page/handle и фактический render в QImage. Go Qt adapter test/vet/Staticcheck —
код 0. Большие source fixtures и полный пользовательский Browse остаются T039/T086.


## T034 — запуск Go/Qt и безопасные границы

cmd/uniedit закрепляет начальный OS thread первой операцией main, создаёт
QApplication/главное окно, запускает Qt loop и освобождает QWidget на том же
потоке. Poll/queued quit работают из отдельной Go-горутины без файлового I/O.
Главное окно передаёт запрос закрытия Go; подтверждённый выход использует queued
exit(0). Обычный QApplication::quit повторно вызывал close veto — это воспроизведено
lifecycle-тестом и исправлено. Runtime panic перехватывается Guard; Qt notify
перехватывает исключения/bad_alloc, заранее выделенный таймер завершает loop
с безопасным кодом. what()/аргументы panic не выводятся. Dispose во время Run
запрещён. Это lifecycle основы; пользовательские документы/действия подключаются
в US1, не объявляются готовыми наличием главного окна.

Реально собран build/bin/uniedit (go build -a -trimpath), headless --check-runtime
завершился с кодом 0 за timeout 10 с. Go vet/Staticcheck main/qt — код 0.
Worker dependency graph не содержит Qt. Полный scripts/build.py ещё ожидает
реализацию lex bridge T037; сам GUI binary уже запускается.

Общая native регрессия после lifecycle изменений — normal/ASan+LSan/UBSan,
каждая **39 passed, 0 failed, 0 skipped**: ABI 9, application 6, BigFileView 5,
edit_events 8, harness 4, projection 7. qmake test target теперь явно зависит от
внешних .a через PRE_TARGETDEPS, чтобы не запускать старый executable после
изменения bridge. ASan инструментирует собственные bridge-исходники; vendor/Qt
проверяются отдельно на T136. Эти headless прогоны не заменяют приёмку
реального ввода/IME/GPU на текущем хосте и не подтверждают поведение других ОС.


## T035 — версия подсветки и общий каталог

LexKey содержит original root/revision либо полную SourceVersion; координаты
склеенного окна в ключ не входят. Версии lexer, properties и wordlists закреплены
закрытым каталогом. JSON keys и XML attributes используют общую роль Attribute,
значения — String; ERROR/WARN/INFO/DEBUG имеют отдельные роли. Selection/search не
смешиваются с языковыми стилями. XML scripts/PHP/ASP/Mako/Django явно выключены;
имя лексера и свойства не загружаются из открытого файла.

StyleGeneration начинает Draft. Ready допустим только после полного baseline
Lex+Fold и проверки трёх дисковых артефактов через ArtifactVerifier; malformed,
непроверенный manifest и другая версия отклоняются. Disabled содержит закрытую
безопасную причину и не может перезапуститься от скролла/запоздалого ответа;
явный повтор создаёт новое поколение. В модели нет доступа к Document/dirty/history.
Артефакты представлены тремя refs, не полным массивом style/state/fold pages.

Go highlight: test/vet/Staticcheck/race — код 0. Проверены Draft/Ready/Disabled,
stale key, контекст отмены, malformed refs/length/fold, неизменяемость каталога и
полнота ролей темы. Реальные Lexilla/page equivalence и дисковые артефакты — T036–T037.
После T034 полный Go tree test/vet/Staticcheck/race — код 0, Python 24/24.


## T036 — эталон полного Scintilla против PagedLexDocument

Эталон использует настоящий полный Scintilla Document только на малых fixtures;
отдельная свежая копия закреплённого Lexilla лексера выполняет полный baseline
над PagedLexDocument. Совпадают каждый style byte, lineState, foldLevel, LineStart
и LineEnd при страницах 7/17/65536 байт: JSON escape/URL/UTF-8/partial, XML
CDATA/comment/attributes/CRLF/standalone CR/выключенные script/template, пустой файл.
Дополнительно проверены отказ BufferPointer/decorations, предыдущие значения
SetLevel/SetLineState, Unicode координаты, malformed UTF-8, stale/Cancel/ошибка
записи. Логический source 1 ТиБ потребовал только одно чтение ≤64 КиБ без индекса;
это разреженный тестовый потребитель, не физический 1-ТиБ fixture и не замер ОС.

Qt lex_equivalence: normal/ASan+LSan/UBSan каждый **14/0/0**, код 0. Собственные
paged/bridge исходники инструментированы; vendor archives пока не инструментированы
(полная проверка T136). Lex C++ implementation назван lex_bridge.cpp: одинаковые
basename bridge.cpp в ui/lex приводили к конфликту qmake bridge.o в sanitizer target;
конфликт устранён, ошибочные прогоны не считаются PASS. Go C ABI отдельно прошёл
test/vet/Staticcheck/race, включая реальные temp files и panic внутри callback.
T037 ещё ожидает завершения интеграции Bulk RPC, Sync/seal и native worker проверки.


## T037 — дисковый IDocument и Bulk baseline

PagedLexDocument хранит original UTF-8, style bytes, line starts, line states и
fold levels в одном ограниченном LRU pool. Budget ≤32 МиБ включает рабочую область,
консервативный расход nodes/allocations и заранее выделенные hash buckets. Индекс
строк строится по мере доступа и на диске, без полного массива RAM; CR/LF/CRLF
и строгий UTF-8 проверяются между страницами. BufferPointer не подменяет полный
документ страницей; неподдерживаемые decorations вызывают безопасный отказ.
Свойства/wordlists Go и C++ сравниваются до вызова, fresh lexer всегда выполняет
Lex(0,length,0)→Fold. Универсальный SaveState/частичная Ready не реализуются.

C ABI заимствует buffers только на время callback; numeric cgo.Handle удаляется
после Run, Qt в lex bridge отсутствует. Panic callback перехватывается с безопасным
стеком. WorkerErrorCode передаёт только закрытые коды, сохраняя конкретные I/O причины
(NoSpace/permissions), без исходного текста. Cache budget — рабочий pool IDocument,
не заявление о RSS всего worker/приватной heap vendor lexer: фактический процесс
учитывается общим MemoryGovernor, fallback цвета подключается в T059/T085.

Реальный Bulk RPC: только пять cache descriptors того же поколения worker;
read-only подготовленный UTF-8 source, четыре свежих output cache objects.
Входной SHA-256 проверяется до/после baseline, выходы хешируются, каждый Sync получает
permit; затем write capability запечатывается, приходит manifest. Parent повторно
проверяет artifact hashes/versions и лишь тогда принимает Ready. Другой source hash
даёт Failed/StaleSource до записи стилей. Дальнейший WriteAt запрещён в parent и
IOService без файлового syscall. Root/WAL State worker не участвует в лексере.

Полный Go tree test/vet/Staticcheck/race — код 0; Python 24/24. Все integration
с реальным CGO worker прошли с race, Native baseline ≈0,11 с. Parent race + четыре
workers: RSS 96 231 424 байта, memory measurement ≈30,9 мс; это инфраструктурный
замер, не Browse SC-003. `go list -deps` и `ldd` подтверждают отсутствие Qt в worker.
Native lex_equivalence после учёта buckets: normal/ASan+LSan/UBSan **14/0/0** каждый.
Go ABI повторно собран через test -a после изменения внешнего native archive.
Vendor sanitizer matrix остаётся отдельной проверкой T136 на текущем хосте.
Нативные Windows/macOS запуски не выполнялись и по правилам от 2026-11-08
не являются обязательными; здесь они не объявляются пройденными.

## T038 — связанный root/history и Qt, 64-МиБ профиль

`integration/qt` — отдельный integration-only harness: QApplication живёт на M0,
тест управляет C ABI из Go, реальные четыре workers обслуживают дисковые base/add,
root pages и историю. Fixture 64 МиБ состоит из ASCII, поэтому равенство raw/UTF-8
координат здесь доказано форматом fixture; общий production mapper этого не предполагает.
100 предложений клавиатурного ввода проходят strict add encoding, root Commit,
новую revision/WindowMap и native repaint. Подтверждение Commit принимает уже
изменённую provisional проекцию без повторной загрузки 64 МиБ. Native undo отключён.
Full→Windowed→Full сохраняет логические cursor/selection/viewport; глобальные
undo/redo переключают дисковые roots и обновляют native projection.

Найден и устранён квадратичный расход времени в IME query полного Scintilla:
поиск целого paragraph на каждом обновлении cursor повторно обходил десятки МиБ.
Собственный Editor ограничивает surrounding context 64 КиБ с полными UTF-8
символами и относительными UTF-16 координатами; огромный CurrentSelection не
выдаётся за полный. Неизвестные AbsolutePosition/MaximumTextLength возвращают
invalid QVariant. Семантика сверена с [Qt InputMethodQuery](https://doc.qt.io/qt-6.12/qt.html#InputMethodQuery-enum).
Регрессии проверяют 2-МиБ paragraph, большое выделение и пары surrogate.
Непрочитанные owned Begin/Data payload теперь освобождаются также при завершении
внешнего QApplication; child-process regression после нового app получает все
16 payload slots. Ошибочные промежуточные сборки/прогоны не считаются PASS.

Воспроизводимый запуск: `python3 scripts/scenarios/native_apply.py --build build
--fixtures build/fixtures/acceptance`. Отчёт `build/reports/native_apply.json`
содержит все 100 latency samples, heartbeat, сырые RSS samples дерева процессов,
SHA-256 fixture и исполняемых артефактов. Перед замером пересобирается Go test -a,
так как external static archive не входит в cache key Go. Профиль warm без
принудительного вытеснения; измеряется GUI parent вместе с четырьмя workers.
Последние фактические числа и код выхода берутся из отчёта, не из прежнего PASS.
Это E0 проверка компонентов: Save/Find/Replace, native OS input и полные
SC-002–SC-005 ещё не подтверждаются. Hardware IME/preedit проверяется отдельно.

## T039 — единый сценарий основы

`python3 scripts/scenarios/foundation.py --build build --fixtures
build/fixtures/acceptance` заново проверяет SHA-256 всего контрольного профиля,
обязательные Go tests без skips, реальные root/history/Bulk/Viewport RPC и native
Qt suites. Затем запускает связанный 64-МиБ root/history/Qt профиль T038.
Результат и факты сохраняются в `build/reports/foundation.json`; старый PASS не
используется как основание нового успеха. Наборы без обязательных tests или
полного acceptance fixture profile не дают PASS.

Пять физических fixtures (1 ГиБ log, 4 ГиБ log, 4 ГиБ LF, UTF-8 строка 100 МиБ,
CP866 строка 100 МиБ) читаются в начале, середине и перед концом. Каждый из
15 viewport requests использует page budget 64 КиБ, fragments ≤8 КиБ,
backend reads ≤64 КиБ и cache ≤128 КиБ. Проверяются контрольные байты, uint64
позиции/номера за 2 ГиБ, strict decoding и продолжения длинной исходной строки.
В CP866 длина native UTF-8 отличается от raw: карта всё равно возвращает исходные
координаты. Browse logical state не содержит полного native text buffer.
Отдельно native BigFileView проверяет bounded отображение и безопасный отказ.

Malformed/synthetic/stale карты отклоняются, logical selection переживает смену
проекции. Ошибочный source hash реального Bulk baseline не пишет styles и приводит
к терминальному Disabled с видимым статусом; успешный повтор создаёт другое
поколение, Sync/seal и повторно проверенный manifest. Native equivalence сравнивает
весь style/state/fold на штатном наборе; malformed UTF-8, cancellation, stale,
storage failure и запрос contiguous buffer не превращаются в успешный baseline.
Никакие end-to-end SC-002–SC-005 этим компонентным отчётом не закрываются.

Контрольная точка E0: `foundation.json` — PASS, 20 обязательных checks,
49 файлов fixtures / 18 597 545 499 байт проверены по полному SHA-256; 15 ограниченных
viewport pages. Release root/native профиль: p95 **33,446741 мс**, max **38,387924 мс**,
GUI heartbeat max gap **43,455144 мс**, peak суммарного RSS **316 354 560 байт**.
Native normal/ASan+LSan/UBSan — **59/0/0** каждый. При headless runner явно выбирает
Qt Compose, не подключается к системному fcitx; LSan остаётся включённым. Native
ABI regression с подтверждением реального ввода отдельно повторён под ASan.
Go tree test/vet/Staticcheck/race — код 0, Python 24/24; real worker integration
race — код 0. Связанный Go/Qt race функционально PASS; измерения под race не
используются для release performance. Только native_apply задаёт
UNIEDIT_MEASURE_NATIVE_APPLY=1 и обязательно проверяет бюджеты, 100 samples и
heartbeat. Архивы vendor/Qt в этих sanitizer runs не инструментированы (T136).
T038 и T039 отмечены выполненными; пользовательские истории начинаются с T040.
