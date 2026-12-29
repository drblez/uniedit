# UniEdit

Локальный редактор и просмотрщик больших текстов на Go, Qt и Scintilla.
Документ, история отмены и повтора и результаты поиска принадлежат общей модели.
Scintilla отображает полный текст либо рабочее окно. Перелистывание сохраняет
прежний кадр до готовности следующего. Размер рабочего окна не ограничивает
поиск, выделение, замену или сохранение документа.

Оформление напоминает современный 3270: встроенный IBM 3270 Regular с
кириллицей во всех элементах интерфейса, включая меню, строку состояния,
подсказки, таблицы, деревья и раскрывающиеся списки; тёмный экран, зелёный
основной текст и расширенные цветовые акценты. Диалоги выполнены панелями ISPF:
заголовок, строка сообщения, поля «Метка . . .» и строка функциональных клавиш
на русском языке ([макеты](specs/001-uniedit-editor/contracts/ispf-panels.md)).
Меню «Язык» позволяет выбрать подсветку текущей вкладки, автоматическое определение
по имени файла или обычный текст; выбор сохраняется в сеансе.
Действия JSON, JSON Lines и XML собраны в меню «Структура». Дублирующие панели
действий убраны; доступны основное меню и клавиши.
[Реализация и снимки](docs/validation/terminal-theme.md).

«Вид → Перенос строк по ширине окна» включает визуальный перенос отдельно для
каждой вкладки в редактировании и просмотре. Перенос следует ширине текстовой
области и не добавляет переводы строк в файл. В просмотре поле номеров занимает
ширину видимых номеров; при вводе строковых команд сохраняется место для префикса.
[Проверки переноса](docs/validation/word-wrap.md).

«Вид → Настройки редактора» задаёт шрифт, размер и автоматический подбор по
числу строк и столбцов. В меню «Правка» доступны дублирование и перемещение строк,
изменение отступа и регистра выделения. Шкала столбцов находится внутри вкладки.
[Настройки и команды для разработки](docs/editor-tools.md).

Поддерживаются Linux, Windows и macOS. Обязательные проверки выполняются на
текущем хосте. Нативные свойства остальных ОС отмечаются отдельно.

Меню «Скрипты» запускает локальные Lua-файлы и содержит Base64/URL-safe
кодирование и декодирование. JSON/XML-команды меню «Структура» теперь определены
Lua-модулями; потоковые парсеры и общая транзакционная история остаются API ядра.
Преобразование выделения или всего документа отменяется одним действием.
При ошибке скрипта текст остаётся прежним. [API и примеры Lua](docs/scripting/lua.md).

## Сборка и запуск

Нужны Go 1.27.3, Python 3.11+, Qt 6.12.0 Core/Gui/Widgets/Core5Compat/Qt Test,
комплект инструментов C++17, qmake и make. Core5Compat должен содержать исправление
CVE-2026-100140, проверенное по `third_party/manifest.json` и `qt-build.json`.
Версия qmake сама по себе не подтверждает исправление. Scintilla 5.6.9 и
Lexilla 5.5.5 собираются из архивов с проверкой SHA-256.

```sh
python3 scripts/build.py --output build --mode release --jobs 2 --emit-env sh
. build/env.sh
build/bin/uniedit --help
build/bin/uniedit -- файл.txt
build/bin/uniedit --read-only -- файл.txt
build/bin/uniedit --browse -- журнал.log
```

На Windows используются совместимые версии MinGW-w64, Qt и CGO. Укажите
`--emit-env powershell` и выполните `. .\build\env.ps1`. На macOS используются Qt
и Clang. Прежний Windows SDK закрепляет GCC 13.1.0. Для SDK с GCC 15.1.0 версия
задаётся в поле `windows_gcc_version` файла описания комплекта.
`UNIEDIT_QT_SDK` выбирает отдельный файл описания с теми же проверками контрольных
сумм и исправлений Qt.
Локальный [Windows-комплект под Wine](docs/validation/windows-wine.md) запускается
через `python3 scripts/wine.py`. Глобальные настройки Go не меняются.
Для macOS с установленным Qt 6.7.3 есть [проверенная последовательность сборки](docs/build-macos.md).
Для автоматической сборки и проверки на Windows настроен
[GitHub Actions](docs/validation/github-actions.md); готовые `.exe` и DLL
доступны в артефактах запуска.
Windows-установщик и SHA-256 публикуются в
[GitHub Releases](https://github.com/drblez/uniedit/releases) после проверки
установки и удаления. [Порядок сборки и выпуска](docs/validation/windows-installer.md).
В Windows выберите «Справка → Проверить обновления…». По подтверждению UniEdit
скачает установщик и запустит мастер обновления. [Обновление установленного UniEdit](docs/operations.md#обновление-на-windows).
Открытие файла через «Открыть с помощью» в Проводнике передаёт его уже работающему
UniEdit. Имена с пробелами и кириллицей сохраняются. Читаемый файл с атрибутом
«Только чтение» или без права записи по NTFS ACL открывается в режиме чтения.
[Проверки открытия из Проводника и прав доступа](docs/validation/explorer-open.md).
`--index` явно запрашивает необязательный индекс; обычное открытие его не требует.

### Редактор сообщений коммита Git

Укажите `--wait` в `core.editor`, чтобы Git дождался закрытия отдельного окна
UniEdit. Сохраните сообщение коммита и закройте окно, чтобы Git продолжил работу.

```sh
# Если uniedit доступен в PATH
git config --global core.editor "uniedit --wait --"
```

```powershell
# Git for Windows, путь установки UniEdit по умолчанию
$editor = "$env:LOCALAPPDATA/Programs/UniEdit/uniedit.exe".Replace('\', '/')
git config --global core.editor "'$editor' --wait --"
```

Замените путь на фактический, если UniEdit установлен в другом каталоге.
Подробности режима и совместимые флаги описаны в [эксплуатации](docs/operations.md#отдельный-сеанс-с-ожиданием).

## Проверки и поставка

```sh
. build/env.sh
python3 scripts/check.py --build build
python3 scripts/make-fixtures.py --output build/fixtures/acceptance --profile acceptance
python3 scripts/check-fixtures.py --input build/fixtures/acceptance
go test -a -tags integration -c -o build/bin/acceptance-qt.test ./integration/qt
python3 scripts/scenarios/resilience.py --build build --binary build/bin/acceptance-qt.test
python3 scripts/scenarios/performance.py --build build --fixtures build/fixtures/acceptance --binary build/bin/acceptance-qt.test
python3 scripts/scenarios/offline_security.py --build build --binary build/bin/acceptance-qt.test
python3 scripts/package.py --build build --output build/packages/uniedit
build/packages/uniedit/uniedit --check-runtime
```

Проверка работы без сети в Linux использует seccomp и ptrace только для собственного
дерева процессов. Если среда запрещает ptrace, проверка завершается с `FAIL`.
Скрипты используют синтетические данные и новые профили. Тесты производительности
выполняются последовательно и могут занимать десятки минут.

Полная проверка сборки включает `go test`, `go vet`, Staticcheck 0.8.2, проверку
гонок, запуск рабочих процессов и тесты Qt. Отдельно выполняются фаззинг IPC, WAL
и индексов и тесты C++ в обычной сборке, с ASan и с UBSan. При запуске с `--only`
отчёт получает статус `PARTIAL`, а упаковка недоступна. Пакет содержит оба
исполняемых файла, динамические библиотеки Qt, плагины, лицензии и манифест
с контрольными суммами SHA-256.

Документация исходников использует GoDoc, Doxygen для C/C++ и строки документации Python.
`go doc -all ./internal/document` показывает контракт координат/транзакций;
`python3 -m pydoc scripts/metrics.py` — контракт измерений. Проверенные отчёты в HTML
и текстовом формате находятся в `build/reports/api`. Границы проверки указаны в P1.

Описание функций: [редактор](docs/editor.md), [эксплуатация](docs/operations.md),
[спецификация](specs/001-uniedit-editor/spec.md),
[задачи по фазам](specs/001-uniedit-editor/tasks.md).
Фактические результаты и ограничения: [P1](docs/validation/p1.md),
[P2](docs/validation/p2.md), [Linux](docs/validation/linux.md),
[Windows](docs/validation/windows.md), [macOS](docs/validation/macos.md).

## Работа с данными

UTF-8/UTF-16 LE/BE, Windows-1251/1252, KOI8-R и CP866; сохраняются BOM и
смешанные окончания строк. Ошибки декодирования и непредставимые символы
не исправляются молча. JSON/JSONL и XML форматируются одной отменяемой операцией;
дубли ключей и лексическая точность чисел сохраняются. XML не читает внешние сущности.

Сохранение выполняется по команде пользователя. После подготовки текста редактор
записывает его непосредственно в файл назначения. При ошибке во время этой записи
на диске может остаться неполный файл, а правки остаются в редакторе.
[Открытие и сохранение файлов](docs/file-operations.md),
[восстановление и откат](docs/operations.md).
